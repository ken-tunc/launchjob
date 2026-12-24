package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func setStartTimeout(t *testing.T, d time.Duration) {
	old := startTimeout
	startTimeout = d
	t.Cleanup(func() { startTimeout = old })
}

// A request that stays behind would turn the next scheduled run into a manual one.
func TestRunDropsItsRequestWhenTheStartFails(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.launchd.start = func(string) error { return errors.New("cannot start") }
	h.fails("cannot start", "run", "j")
	if _, err := os.Stat(h.app.store.requestFile("j")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the request was left behind: %v", err)
	}
}

func TestAwaitRunFindsTheRunOfItsRequest(t *testing.T) {
	h := newHarness(t)
	h.saveRun("j", &Run{ID: "20261224T090000.000Z", RequestID: "mine", Status: statusSucceeded}, nil)
	h.saveRun("j", &Run{ID: "20261224T100000.000Z", RequestID: "other", Status: statusFailed}, nil)
	if r, err := h.app.awaitRun("j", "mine", true); err != nil || r.RequestID != "mine" {
		t.Errorf("got %+v, %v", r, err)
	}
}

func TestAwaitRunGivesUp(t *testing.T) {
	h := newHarness(t)
	setStartTimeout(t, 50*time.Millisecond)
	_, err := h.app.awaitRun("j", "request", true)
	if err == nil || !strings.Contains(err.Error(), "did not start") || !strings.Contains(err.Error(), h.app.store.runnerLog("j")) {
		t.Errorf("got %v", err)
	}
}

func TestAwaitRunnerExitGivesUp(t *testing.T) {
	h := newHarness(t)
	setStartTimeout(t, 50*time.Millisecond)
	id, lock, err := h.app.store.createRun("j")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	done := make(chan struct{})
	go func() { h.app.awaitRunnerExit("j", id); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("still waiting for a runner that never exits")
	}
}

// A retry must not start a job that replaced the one the user wanted to run.
func TestStartAgainNeedsItsOwnRequest(t *testing.T) {
	for request, want := range map[string]int{"": 0, "other": 0, "mine": 1} {
		h := newHarness(t)
		h.must("add", "j", "--every", "1h", "--", "true")
		if request != "" {
			if err := writeFile(h.app.store.requestFile("j"), []byte(request)); err != nil {
				t.Fatal(err)
			}
		}
		starts := 0
		h.launchd.start = func(string) error { starts++; return nil }
		if err := h.app.startAgain("j", "mine"); err != nil || starts != want {
			t.Errorf("request %q: %d starts, want %d, %v", request, starts, want, err)
		}
	}
}
