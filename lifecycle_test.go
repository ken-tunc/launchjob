package main

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestLifecycleDecisions lists every kind of job, and lets rapid pick the times.
func TestLifecycleDecisions(t *testing.T) {
	const repeating, early, due = "repeating", "early one-shot", "due one-shot"
	for _, c := range []struct {
		state, kind                  string
		scheduled                    scheduledAction
		resumeLoaded, resumeUnloaded resumeAction
	}{
		{stateActive, repeating, scheduledRun, resumeNothing, resumeRegister},
		{stateActive, early, scheduledIgnore, resumeNothing, resumeRegister},
		// Not run yet, for example because the Mac was off: registering runs it now.
		{stateActive, due, scheduledCompleteThenRun, resumeNothing, resumeRegister},

		{statePaused, repeating, scheduledIgnore, resumeRegister, resumeRegister},
		{statePaused, early, scheduledIgnore, resumeRegister, resumeRegister},
		{statePaused, due, scheduledIgnore, resumeRefuse, resumeRefuse},

		// Whatever the clock says, for example after a time zone change.
		{stateCompleted, early, scheduledRetire, resumeRefuse, resumeRefuse},
		{stateCompleted, due, scheduledRetire, resumeRefuse, resumeRefuse},
	} {
		t.Run(c.state+" "+c.kind, func(t *testing.T) {
			old := time.Local
			defer func() { time.Local = old }()
			rapid.Check(t, func(t *rapid.T) {
				now := drawNow(t)
				time.Local = now.Location()
				job := &Job{Name: "j", State: c.state}
				// Small values are the most likely, so this also tries the exact limit.
				away := time.Duration(rapid.Int64Range(0, int64(400*24*time.Hour)).Draw(t, "away from the limit"))
				at := now.Add(atTolerance - away)
				if c.kind == early {
					at = now.Add(atTolerance + 1 + away)
				}
				if c.kind == repeating {
					job.Schedule.EverySeconds = 60
				} else {
					job.Schedule.At = &at
				}
				if got := decideScheduled(job, now); got != c.scheduled {
					t.Fatalf("on schedule: got %q, want %q", got, c.scheduled)
				}
				if got := decideResume(job, true, now); got != c.resumeLoaded {
					t.Fatalf("resume while loaded: got %q, want %q", got, c.resumeLoaded)
				}
				if got := decideResume(job, false, now); got != c.resumeUnloaded {
					t.Fatalf("resume while not loaded: got %q, want %q", got, c.resumeUnloaded)
				}
			})
		})
	}
}
