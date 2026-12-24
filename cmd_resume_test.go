package main

import (
	"errors"
	"testing"
	"time"
)

// unloadingLaunchd is still unloading the job for a command that was killed.
type unloadingLaunchd struct {
	*fakeLaunchd
	unload func() error // what happens until that ends
}

func (u *unloadingLaunchd) Loaded(name string) bool {
	return u.unload == nil && u.fakeLaunchd.Loaded(name)
}

func (u *unloadingLaunchd) Unload(name string) error {
	if f := u.unload; f != nil {
		u.unload = nil
		if err := f(); err != nil {
			return err
		}
	}
	return u.fakeLaunchd.Unload(name)
}

func TestResumeEndsAnEarlierUnload(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.app.launchd = &unloadingLaunchd{h.launchd, func() error { return nil }}
	h.contains(h.must("status", "j"), "`launchjob resume j` reloads it")
	h.contains(h.must("resume", "j"), "state:    active\n")
	if !h.app.launchd.Loaded("j") {
		t.Error("not loaded after resume")
	}
}

func TestResumeFailsWhenAnEarlierUnloadDoesNotEnd(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.app.launchd = &unloadingLaunchd{h.launchd, func() error { return errors.New("did not unload") }}
	h.fails("did not unload", "resume", "j")
}

// The runner of a one-shot job can still start while launchd unloads the job.
func TestResumeDoesNotReviveAJobThatRanDuringTheUnload(t *testing.T) {
	h := newHarness(t)
	h.must("add", "once", "--at", "+2h", "--", "true")
	job, err := h.app.store.loadJob("once")
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	job.Schedule.At = &past
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	h.app.launchd = &unloadingLaunchd{h.launchd, func() error { return h.runner.Exec("once") }}
	h.fails("has passed", "resume", "once")
	if job, err = h.app.store.loadJob("once"); err != nil || job.State != stateCompleted {
		t.Errorf("job %+v, %v", job, err)
	}
}

// Waiting for the unload would stop the job, and this process with it.
func TestAJobCannotResumeItself(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	id, lock, err := h.app.store.createRun("j")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	t.Setenv(jobEnvName, "j")
	t.Setenv(runEnvName, id)
	h.app.launchd = &unloadingLaunchd{h.launchd, func() error {
		t.Error("the job was unloaded")
		return nil
	}}
	h.fails("cannot change itself", "resume", "j")
}
