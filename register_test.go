package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func testJob(name string) *Job {
	return &Job{Name: name, State: stateActive, Schedule: Schedule{EverySeconds: 3600}, Command: []string{"/bin/echo", "new"}, Cwd: "/", Notify: notifyFailure}
}

func TestFailedRegisterPutsThePreviousJobBack(t *testing.T) {
	for _, state := range []string{"", stateActive, statePaused, stateCompleted} {
		h := newHarness(t)
		if state != "" {
			previous := testJob("j")
			previous.State, previous.Command[1] = state, "old"
			if err := h.app.store.saveJob(previous); err != nil {
				t.Fatal(err)
			}
		}
		refused := errors.New("refused")
		h.launchd.loadErr = refused
		h.app.out = io.Discard
		if err := h.app.register(testJob("j")); !errors.Is(err, refused) {
			t.Errorf("previous job %q: got %v", state, err)
		}
		if h.launchd.Loaded("j") != (state == stateActive) {
			t.Errorf("previous job %q: loaded %v", state, h.launchd.Loaded("j"))
		}
		job, err := h.app.store.loadJob("j")
		if state == "" {
			if _, statErr := os.Stat(h.app.store.jobDir("j")); err == nil || !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("the new job left files: %+v, %v", job, statErr)
			}
		} else if err != nil || job.State != state || job.Command[1] != "old" {
			t.Errorf("previous job %q: got %+v, %v", state, job, err)
		}
	}
}

// Without the check, a one-shot job could run as soon as it is loaded.
func TestActivateNeedsTheOldRequestGone(t *testing.T) {
	h := newHarness(t)
	// A directory that is not empty cannot be removed like a file.
	if err := os.MkdirAll(filepath.Join(h.app.store.requestFile("j"), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := h.app.activate(testJob("j")); err == nil || h.launchd.Loaded("j") {
		t.Errorf("got %v, loaded %v", err, h.launchd.Loaded("j"))
	}
}

func TestCheckNotSelf(t *testing.T) {
	h := newHarness(t)
	id, lock, err := h.app.store.createRun("self")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, c := range []struct {
		job, run string // the variables of this process
		refused  bool
	}{
		{"", "", false},
		{"self", id, true},
		{"self", "19990101T000000.000Z", false}, // that run is over
		{"other", id, false},
	} {
		t.Setenv(jobEnvName, c.job)
		t.Setenv(runEnvName, c.run)
		if err := h.app.checkNotSelf("self"); (err != nil) != c.refused {
			t.Errorf("job %q, run %q: got %v", c.job, c.run, err)
		}
	}
}
