package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLockJob(t *testing.T) {
	old := lockTimeout
	lockTimeout = 200 * time.Millisecond
	t.Cleanup(func() { lockTimeout = old })
	s := &Store{t.TempDir()}
	lock := func(name string) func() {
		t.Helper()
		unlock, err := s.lockJob(name)
		if err != nil {
			t.Fatal(err)
		}
		return unlock
	}

	unlock := lock("a")
	lock("b")() // other jobs are not affected
	start := time.Now()
	if _, err := s.lockJob("a"); err == nil || !strings.Contains(err.Error(), `changing job "a"`) {
		t.Errorf("got %v", err)
	}
	if waited := time.Since(start); waited < lockTimeout || waited > lockTimeout+5*time.Second {
		t.Errorf("gave up after %s", waited)
	}

	// A waiting command goes on soon after the lock is free.
	lockTimeout = time.Minute
	time.AfterFunc(100*time.Millisecond, unlock)
	start = time.Now()
	lock("a")()
	if waited := time.Since(start); waited > 10*time.Second {
		t.Errorf("waited for %s", waited)
	}
	lock("a")()
}

func TestLockJobReportsErrors(t *testing.T) {
	s := &Store{t.TempDir()}
	if err := os.MkdirAll(s.lockFile("j"), 0o700); err != nil { // not a file
		t.Fatal(err)
	}
	if _, err := s.lockJob("j"); err == nil {
		t.Error("locked a directory")
	}
}
