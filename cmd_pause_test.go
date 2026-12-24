package main

import (
	"testing"
	"time"
)

// A one-shot job can complete between the first read and the unload.
func TestPauseKeepsAJobThatJustCompleted(t *testing.T) {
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
	h.app.launchd = &racingLaunchd{h.launchd, func() {
		if err := h.runner.Exec("once"); err != nil {
			t.Error(err)
		}
	}}
	h.contains(h.must("pause", "once"), "state:    completed\n")
}

// A command that was killed can leave a one-shot job running without a plist.
func TestPauseStopsAOneShotJobAfterAnUnfinishedUnload(t *testing.T) {
	h := newHarness(t)
	h.must("add", "once", "--at", "+2h", "--", "true")
	job, err := h.app.store.loadJob("once")
	if err != nil {
		t.Fatal(err)
	}
	job.State = stateCompleted
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	id, lock, err := h.app.store.createRun("once")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	run := &Run{ID: id, Trigger: triggerSchedule, Status: statusRunning, StartedAt: time.Now()}
	if err := h.app.store.saveRun("once", run); err != nil {
		t.Fatal(err)
	}
	h.app.launchd = &unloadingLaunchd{h.launchd, lock.Close} // the unload stops the runner
	h.contains(h.must("pause", "once"), "state:    completed\n")
	h.fails("has already run", "pause", "once")
}
