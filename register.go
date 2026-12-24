package main

import (
	"errors"
	"fmt"
	"os"
)

// lockAndLoad waits for its turn to change an existing job. The job is read only then:
// the command before this one may have changed or deleted it.
func (a *App) lockAndLoad(name string) (job *Job, unlock func(), err error) {
	if unlock, err = a.store.lockJob(name); err != nil {
		return nil, nil, err
	}
	if job, err = a.store.loadJob(name); err != nil {
		unlock()
		return nil, nil, err
	}
	return job, unlock, nil
}

// register stores the job and loads it. If launchd refuses a replacement, the
// previous job is put back. The caller holds the job's lock.
func (a *App) register(job *Job) error {
	if err := a.checkNotSelf(job.Name); err != nil {
		return err
	}
	// Unload first: an old runner must not write to the new job's files. Try twice,
	// because a job that unloads only after the first wait would stay unregistered.
	if err := a.launchd.Unload(job.Name); err != nil && a.launchd.Unload(job.Name) != nil {
		return err
	}
	// Read the previous job only now. A one-shot job may have completed while it
	// was unloading, and putting back an older copy would run it twice.
	previous, _ := a.store.loadJob(job.Name)
	if err := a.activate(job); err != nil {
		if previous == nil {
			return errors.Join(err, os.RemoveAll(a.store.jobDir(job.Name)))
		}
		if previous.State == stateActive {
			return errors.Join(err, a.activate(previous))
		}
		return errors.Join(err, a.store.saveJob(previous))
	}
	return a.show(job)
}

// checkNotSelf refuses to change the job this process belongs to. launchd would
// kill the process along with the job, leaving the change half done. A process
// that outlived its run, such as a tmux server, still has the variables but is
// not part of the job any more.
func (a *App) checkNotSelf(name string) error {
	if os.Getenv(jobEnvName) == name && a.store.runnerAlive(name, os.Getenv(runEnvName)) {
		return fmt.Errorf("job %q cannot change itself while it is running", name)
	}
	return nil
}

// activate saves and loads a job that is not loaded.
func (a *App) activate(job *Job) error {
	plist, err := buildPlist(job, a.executable, a.store.root, a.store.runnerLog(job.Name))
	if err != nil {
		return err
	}
	// A leftover manual request would make RunAtLoad run a one-shot job now.
	if err := os.Remove(a.store.requestFile(job.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := a.store.saveJob(job); err != nil {
		return err
	}
	return a.launchd.Load(job.Name, plist)
}
