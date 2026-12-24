package main

import "fmt"

func (a *App) pause(args []string) error {
	name, err := a.parse(newFlags("pause"), args)
	if err != nil {
		return err
	}
	if err := a.checkNotSelf(name); err != nil {
		return err
	}
	job, unlock, err := a.lockAndLoad(name)
	if err != nil {
		return err
	}
	defer unlock()
	// A one-shot job is marked completed when it starts, so while it is still
	// loaded it may be running and can be stopped. A command that was killed may have
	// deleted only the plist, so a job that does not count as loaded can still run too.
	if job.State == stateCompleted && !a.launchd.Loaded(job.Name) {
		last, err := a.store.latestRun(job.Name)
		if err != nil {
			return err
		}
		if last == nil || last.Status != statusRunning {
			return fmt.Errorf("job %q was a one-shot job and has already run", job.Name)
		}
	}
	if err := a.launchd.Unload(job.Name); err != nil {
		return err
	}
	// Reload: a one-shot job may have completed while it was unloading.
	if job, err = a.store.loadJob(job.Name); err != nil {
		return err
	}
	if job.State == stateActive {
		job.State = statePaused
		if err := a.store.saveJob(job); err != nil {
			return err
		}
	}
	return a.show(job)
}
