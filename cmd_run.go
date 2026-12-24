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
	job, r, err := a.startRun(name)
	if err != nil {
		return err
	}
	if !*noWait {
		if r, err = a.awaitFinish(name, r.ID); err != nil {
			return err
		}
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

// startRun makes launchd start the job, and returns the job and its new run. It holds
// the lock until the run exists: another `run` would replace a request that is still
// waiting. The lock ends then, because the run may take long and others must be able to
// stop it.
func (a *App) startRun(name string) (*Job, *Run, error) {
	job, unlock, err := a.lockAndLoad(name)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	if job.State != stateActive || !a.launchd.Loaded(name) {
		return nil, nil, fmt.Errorf("job %q is not loaded (state: %s); use `launchjob resume` or add it again", name, job.State)
	}
	last, err := a.store.latestRun(name)
	if err != nil {
		return nil, nil, err
	}
	if last != nil && last.Status == statusRunning {
		return nil, nil, fmt.Errorf("job %q is already running (run %s)", name, last.ID)
	}
	request := newUUID()
	if err := writeFile(a.store.requestFile(name), []byte(request)); err != nil {
		return nil, nil, err
	}
	var r *Run
	if err = a.launchd.Start(name); err == nil {
		r, err = a.awaitStart(name, request)
	}
	if err != nil {
		// The job must not run later on behalf of a command that has failed.
		if e := os.Remove(a.store.requestFile(name)); !errors.Is(e, os.ErrNotExist) {
			err = errors.Join(err, e)
		}
		return nil, nil, err
	}
	return job, r, nil
}

// awaitRunnerExit waits for the runner of a finished run to go away, because
// launchd does not start a job whose previous process is still alive.
func (a *App) awaitRunnerExit(name, id string) {
	deadline := time.Now().Add(startTimeout)
	for a.store.runnerAlive(name, id) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
}

// awaitStart waits for the run of a request. The caller holds the job's lock.
func (a *App) awaitStart(name, request string) (*Run, error) {
	started := time.Now()
	deadline := started.Add(startTimeout)
	var retryErr error
	for ; ; time.Sleep(100 * time.Millisecond) {
		runs, err := a.store.runs(name, 3)
		if err != nil {
			return nil, err
		}
		for _, r := range runs {
			if r.RequestID == request {
				return r, nil
			}
		}
		if time.Now().After(deadline) {
			err := fmt.Errorf("launchd did not start %q within %s; see %s", name, startTimeout, a.store.runnerLog(name))
			return nil, errors.Join(err, retryErr)
		}
		// launchd ignores a start while the previous process is still exiting, so
		// ask again until the request is picked up. A failed retry is not final:
		// the first start may still go through.
		if _, err := os.Stat(a.store.requestFile(name)); err == nil && time.Since(started) > startRetry {
			started = time.Now()
			retryErr = a.launchd.Start(name)
		}
	}
}

func (a *App) awaitFinish(name, id string) (*Run, error) {
	for hinted := false; ; time.Sleep(100 * time.Millisecond) {
		r, err := a.store.loadRun(name, id)
		if err == nil && r.Hint != "" && !hinted {
			hinted = true
			fmt.Fprintf(a.err, "launchjob: run %s: %s\n", id, r.Hint)
		}
		if err != nil || r.Status != statusRunning {
			return r, err
		}
	}
}
