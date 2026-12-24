package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"sync"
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

func TestAwaitStartFindsTheRunOfItsRequest(t *testing.T) {
	h := newHarness(t)
	h.saveRun("j", &Run{ID: "20261224T090000.000Z", RequestID: "mine", Status: statusSucceeded}, nil)
	h.saveRun("j", &Run{ID: "20261224T100000.000Z", RequestID: "other", Status: statusFailed}, nil)
	if r, err := h.app.awaitStart("j", "mine"); err != nil || r.RequestID != "mine" {
		t.Errorf("got %+v, %v", r, err)
	}
}

func TestAwaitStartGivesUp(t *testing.T) {
	h := newHarness(t)
	setStartTimeout(t, 50*time.Millisecond)
	_, err := h.app.awaitStart("j", "request")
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

// A second `run` must not replace the request of one that launchd has yet to start.
func TestRunsAtOnceDoNotReplaceEachOther(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "sleep", "0.3")
	started := make(chan struct{})
	announce := sync.OnceFunc(func() { close(started) })
	h.launchd.start = func(name string) error {
		h.launchd.wg.Go(func() {
			time.Sleep(100 * time.Millisecond)
			_ = h.runner.Exec(name)
		})
		announce()
		return nil
	}
	first := make(chan error, 1)
	go func() {
		first <- (&App{store: h.app.store, launchd: h.launchd, out: io.Discard}).dispatch([]string{"run", "j"})
	}()
	<-started
	second := (&App{store: h.app.store, launchd: h.launchd, out: io.Discard}).dispatch([]string{"run", "j"})
	if second == nil || !strings.Contains(second.Error(), "already running") {
		t.Errorf("second run: got %v", second)
	}
	if err := <-first; err != nil {
		t.Errorf("first run: got %v", err)
	}
}

// After giving up, the job must not run later for a command that has failed.
func TestRunDropsItsRequestWhenItGivesUp(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	setStartTimeout(t, 50*time.Millisecond)
	h.launchd.start = func(string) error { return nil }
	h.fails("did not start", "run", "j")
	if _, err := os.Stat(h.app.store.requestFile("j")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the request was left behind: %v", err)
	}
}

func TestAwaitFinishNoticesADeletedRun(t *testing.T) {
	h := newHarness(t)
	if r, err := h.app.awaitFinish("j", "20261224T090000.000Z"); err == nil {
		t.Errorf("got %+v", r)
	}
}
