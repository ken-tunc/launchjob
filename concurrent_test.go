package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// pausingLaunchd runs a hook around one of its calls. Like the real launchd, it only
// starts loaded jobs, and an unload finishes after the runner has gone.
type pausingLaunchd struct {
	*fakeLaunchd
	at    int // which call; each has a point before and one after it
	calls int
	hook  func()
}

func (p *pausingLaunchd) point() {
	if p.calls == p.at {
		p.hook()
	}
	p.calls++
}

func (p *pausingLaunchd) Load(name string, plist []byte) error {
	p.point()
	defer p.point()
	return p.fakeLaunchd.Load(name, plist)
}

func (p *pausingLaunchd) Unload(name string) error {
	p.point()
	defer p.point()
	return p.fakeLaunchd.Unload(name)
}

func (p *pausingLaunchd) Loaded(name string) bool {
	p.point()
	defer p.point()
	return p.fakeLaunchd.Loaded(name)
}

func (p *pausingLaunchd) Start(name string) error {
	p.point()
	defer p.point()
	if !p.fakeLaunchd.Loaded(name) {
		return errors.New("not loaded")
	}
	return p.runner.Exec(name)
}

// concurrentJob is a job named j that several commands change.
type concurrentJob struct {
	t       *testing.T
	store   *Store
	launchd *fakeLaunchd
}

func newConcurrentJob(t *testing.T, state string) *concurrentJob {
	c := &concurrentJob{t, &Store{t.TempDir()}, &fakeLaunchd{loaded: map[string]string{}}}
	c.launchd.runner = &Runner{store: c.store, launchd: c.launchd, stop: make(chan os.Signal, 1)}
	setup := map[string][]string{stateActive: {"add old"}, statePaused: {"add old", "pause"}}
	for _, command := range setup[state] {
		if err := c.do(command, c.never()); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c *concurrentJob) never() *pausingLaunchd {
	return &pausingLaunchd{fakeLaunchd: c.launchd, at: -1}
}

// do runs a command as a launchjob process of its own would.
func (c *concurrentJob) do(command string, l *pausingLaunchd) error {
	args := []string{command, "j"}
	if text, ok := strings.CutPrefix(command, "add "); ok {
		args = []string{"add", "j", "--every", "1h", "--notify", "never", "--", "echo", text}
	}
	if text, ok := strings.CutPrefix(command, "update "); ok {
		args = []string{"update", "j", "--", "echo", text}
	}
	return (&App{store: c.store, launchd: l, executable: "/usr/local/bin/launchjob", out: io.Discard}).dispatch(args)
}

// interrupt lets the second command arrive at a point in the first one.
func (c *concurrentJob) interrupt(first string, at int, second string) (firstErr, secondErr error) {
	done := make(chan struct{})
	l := &pausingLaunchd{fakeLaunchd: c.launchd, at: at, hook: func() {
		go func() {
			defer close(done)
			secondErr = c.do(second, c.never())
		}()
		select {
		case <-done:
		case <-time.After(50 * time.Millisecond): // it waits for its turn
		}
	}}
	firstErr = c.do(first, l)
	<-done
	return firstErr, secondErr
}

// describe is everything that a later command, the runner or launchd could notice.
func (c *concurrentJob) describe() string {
	job := "no job"
	if j, err := c.store.loadJob("j"); err == nil {
		job = j.State + " " + j.Command[1]
	}
	runs, err := c.store.runs("j", 0)
	if err != nil {
		c.t.Error(err)
	}
	_, dirErr := os.Stat(c.store.jobDir("j"))
	_, requestErr := os.Stat(c.store.requestFile("j"))
	return fmt.Sprintf("%s, loaded %t, %d runs, files %t, request %t",
		job, c.launchd.Loaded("j"), len(runs), dirErr == nil, requestErr == nil)
}

// A command that arrives while another one is changing the same job must have the
// same effect as if it had come afterwards, wherever it arrives.
func TestConcurrentCommandsTakeTurns(t *testing.T) {
	t.Setenv(agentRunEnv, "")
	t.Setenv(jobEnvName, "")
	commands := []string{"add new", "update new", "run", "pause", "resume", "rm"}
	// A group, so that the settings above last until the parallel tests are done.
	t.Run("all", func(t *testing.T) {
		for _, state := range []string{"no job", stateActive, statePaused} {
			for _, first := range commands {
				for _, second := range commands {
					t.Run(state+"/"+first+"/"+second, func(t *testing.T) {
						t.Parallel()
						inTurn := newConcurrentJob(t, state)
						l := inTurn.never()
						firstErr := inTurn.do(first, l)
						secondErr := inTurn.do(second, inTurn.never())
						if l.calls == 0 && firstErr == nil {
							t.Fatal("the first command never asked launchd")
						}
						var wg sync.WaitGroup
						defer wg.Wait()
						for at := range l.calls {
							wg.Go(func() {
								c := newConcurrentJob(t, state)
								gotFirst, gotSecond := c.interrupt(first, at, second)
								if got, want := c.describe(), inTurn.describe(); got != want {
									t.Errorf("arriving at point %d:\n got %s\nwant %s", at, got, want)
								}
								if (gotSecond == nil) != (secondErr == nil) {
									t.Errorf("arriving at point %d: second command: got %v, want %v", at, gotSecond, secondErr)
								}
								// `run` may find that `rm` has already deleted its output.
								if first != "run" && (gotFirst == nil) != (firstErr == nil) {
									t.Errorf("arriving at point %d: first command: got %v, want %v", at, gotFirst, firstErr)
								}
							})
						}
					})
				}
			}
		}
	})
}
