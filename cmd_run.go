package main

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// startTimeout covers launchd's 10 second throttle between starts of one job.
var startTimeout = 30 * time.Second

const startRetry = 2 * time.Second

func (a *App) run(args []string) error {
	fs := newFlags("run")
	noWait := fs.Bool("no-wait", false, "")
	name, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	if err := checkName(name); err != nil {
		return err
	}
	last, err := a.store.latestRun(name)
	if err != nil {
		return err
	}
	if last != nil && last.Status != statusRunning {
		a.awaitRunnerExit(name, last.ID)
	}
	job, request, err := a.requestRun(name)
	if err != nil {
		return err
	}
	r, err := a.awaitRun(name, request, !*noWait)
	if err != nil {
		return err
	}
	if err := a.showOutput(job, r, 0); err != nil {
		return err
	}
	switch {
	case r.Status == statusRunning || r.Status == statusSucceeded:
		return nil
	case r.Status == statusTimedOut:
		return exitError(exitTimeout)
	case r.ExitCode != nil && *r.ExitCode > 0:
		return exitError(*r.ExitCode)
	}
	return exitError(1)
}

// requestRun asks launchd to start the job, and returns the job that it started. The
// lock ends here, because the run may take long and others must be able to stop it.
func (a *App) requestRun(name string) (job *Job, request string, err error) {
	job, unlock, err := a.lockAndLoad(name)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	if job.State != stateActive || !a.launchd.Loaded(name) {
		return nil, "", fmt.Errorf("job %q is not loaded (state: %s); use `launchjob resume` or add it again", name, job.State)
	}
	last, err := a.store.latestRun(name)
	if err != nil {
		return nil, "", err
	}
	if last != nil && last.Status == statusRunning {
		return nil, "", fmt.Errorf("job %q is already running (run %s)", name, last.ID)
	}
	request = newUUID()
	if err := writeFile(a.store.requestFile(name), []byte(request)); err != nil {
		return nil, "", err
	}
	if err := a.launchd.Start(name); err != nil {
		return nil, "", errors.Join(err, os.Remove(a.store.requestFile(name)))
	}
	return job, request, nil
}

// startAgain repeats the start if the request is still waiting. Without the lock, it
// could start a job that has just replaced the requested one.
func (a *App) startAgain(name, request string) error {
	unlock, err := a.store.lockJob(name)
	if err != nil {
		return err
	}
	defer unlock()
	if waiting, err := os.ReadFile(a.store.requestFile(name)); err != nil || string(waiting) != request {
		return nil
	}
	return a.launchd.Start(name)
}

// awaitRunnerExit waits for the runner of a finished run to go away, because
// launchd does not start a job whose previous process is still alive.
func (a *App) awaitRunnerExit(name, id string) {
	deadline := time.Now().Add(startTimeout)
	for a.store.runnerAlive(name, id) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
}

func (a *App) awaitRun(name, request string, finish bool) (*Run, error) {
	started := time.Now()
	deadline := started.Add(startTimeout)
	var retryErr error
	id := ""
	for ; ; time.Sleep(100 * time.Millisecond) {
		if id == "" {
			runs, err := a.store.runs(name, 3)
			if err != nil {
				return nil, err
			}
			for _, r := range runs {
				if r.RequestID == request {
					id = r.ID
				}
			}
			if id == "" {
				if time.Now().After(deadline) {
					err := fmt.Errorf("launchd did not start %q within %s; see %s", name, startTimeout, a.store.runnerLog(name))
					return nil, errors.Join(err, retryErr)
				}
				// launchd ignores a start while the previous process is still
				// exiting, so ask again until the request is picked up. A failed
				// retry is not final: the first start may still go through.
				if time.Since(started) > startRetry {
					retryErr = a.startAgain(name, request)
					started = time.Now()
				}
				continue
			}
		}
		r, err := a.store.loadRun(name, id)
		if err != nil || !finish || r.Status != statusRunning {
			return r, err
		}
	}
}
