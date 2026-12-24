package main

import (
	"fmt"
	"time"
)

func (a *App) resume(args []string) error {
	name, err := a.parse(newFlags("resume"), args)
	if err != nil {
		return err
	}
	job, unlock, err := a.lockAndLoad(name)
	if err != nil {
		return err
	}
	defer unlock()
	loaded := a.launchd.Loaded(job.Name)
	if !loaded {
		if err := a.checkNotSelf(job.Name); err != nil {
			return err
		}
		// launchd may still be unloading the job, because of a command that was killed.
		// Wait for the end of that, or the job would disappear after this command.
		if err := a.launchd.Unload(job.Name); err != nil {
			return err
		}
	}
	// Read the job again now: a one-shot job may have completed and unloaded in
	// between, and an older copy would run it twice.
	if job, err = a.store.loadJob(job.Name); err != nil {
		return err
	}
	switch decideResume(job, loaded, time.Now()) {
	case resumeNothing:
		return a.show(job)
	case resumeRefuse:
		return fmt.Errorf("the time of one-shot job %q has passed; add it again with a new --at", job.Name)
	}
	job.State = stateActive
	return a.register(job)
}
