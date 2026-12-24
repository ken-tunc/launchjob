package main

import (
	"errors"
	"os"
	"strings"
	"sync"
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

// `list` must not fail because another command deletes a job or a run.
func TestReadingSkipsWhatIsBeingDeleted(t *testing.T) {
	s := &Store{t.TempDir()}
	if err := s.saveJob(testJob("kept")); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			id, lock, err := s.createRun("deleted")
			if err == nil {
				err = errors.Join(s.saveRun("deleted", &Run{ID: id}), s.saveJob(testJob("deleted")),
					lock.Close(), os.RemoveAll(s.jobDir("deleted")))
			}
			if err != nil {
				t.Error(err)
				return
			}
		}
	})
	defer wg.Wait()
	defer close(stop)
	for start := time.Now(); time.Since(start) < 150*time.Millisecond; {
		if jobs, err := s.jobs(); err != nil || len(jobs) == 0 {
			t.Fatalf("got %d jobs, %v", len(jobs), err)
		}
		if _, err := s.runs("deleted", 0); err != nil {
			t.Fatal(err)
		}
	}
}
