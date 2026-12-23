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
	job, err := a.parseJob(fs, args)
	if err != nil {
		return err
	}
	if job.State != stateActive || !a.launchd.Loaded(job.Name) {
		return fmt.Errorf("job %q is not loaded (state: %s); use `launchjob resume` or add it again", job.Name, job.State)
	}
	last, err := a.store.latestRun(job.Name)
	if err != nil {
		return err
	}
	if last != nil && last.Status != statusRunning {
		a.awaitRunnerExit(job.Name, last.ID)
		// A scheduled run may have started in the meantime.
		if last, err = a.store.latestRun(job.Name); err != nil {
			return err
		}
	}
	if last != nil && last.Status == statusRunning {
		return fmt.Errorf("job %q is already running (run %s)", job.Name, last.ID)
	}
	request := newUUID()
	if err := writeFile(a.store.requestFile(job.Name), []byte(request)); err != nil {
		return err
	}
	if err := a.launchd.Start(job.Name); err != nil {
		return errors.Join(err, os.Remove(a.store.requestFile(job.Name)))
	}
	r, err := a.awaitRun(job.Name, request, !*noWait)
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
				if _, err := os.Stat(a.store.requestFile(name)); err == nil && time.Since(started) > startRetry {
					started = time.Now()
					retryErr = a.launchd.Start(name)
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
