package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// saveRun stores a finished run with its output files.
func (h *harness) saveRun(job string, r *Run, files map[string]string) {
	h.Helper()
	if err := h.app.store.saveRun(job, r); err != nil {
		h.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(h.app.store.runDir(job, r.ID), name), []byte(text), 0o600); err != nil {
			h.Fatal(err)
		}
	}
}

func TestRunSummary(t *testing.T) {
	at := time.Date(2026, 12, 24, 9, 5, 0, 0, time.Local)
	zero, three := 0, 3
	for _, c := range []struct {
		run  *Run
		want string
	}{
		{nil, "never"},
		{&Run{Status: statusRunning, StartedAt: at}, "running 2026-12-24 09:05"},
		{&Run{Status: statusSucceeded, StartedAt: at.UTC(), ExitCode: &zero}, "succeeded 2026-12-24 09:05"},
		{&Run{Status: statusFailed, StartedAt: at, ExitCode: &three}, "failed 2026-12-24 09:05 (exit 3)"},
	} {
		if got := c.run.summary(); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

func TestFormatTime(t *testing.T) {
	at := time.Date(2026, 12, 24, 9, 5, 0, 0, time.Local).UTC()
	if got := formatTime(&at); got != "2026-12-24 09:05 Thu" {
		t.Errorf("got %q", got)
	}
	if got := formatTime(nil); got != "-" {
		t.Errorf("no time: got %q", got)
	}
}

func TestHideEnvMasksEveryGivenValue(t *testing.T) {
	key := rapid.OneOf(rapid.SampledFrom(savedEnv), rapid.StringMatching(`[A-Z_]{1,8}`))
	rapid.Check(t, func(t *rapid.T) {
		env := rapid.MapOf(key, rapid.String()).Draw(t, "env")
		before := maps.Clone(env)
		got := hideEnv(env)
		if !maps.Equal(env, before) {
			t.Fatal("the job itself was changed")
		}
		if len(got) != len(env) {
			t.Fatalf("got %q", got)
		}
		for k, v := range env {
			want := "***"
			if slices.Contains(savedEnv, k) {
				want = v
			}
			if shown, ok := got[k]; !ok || shown != want {
				t.Fatalf("%s: got %q, want %q", k, shown, want)
			}
		}
	})
}

func TestViewExplainsTheNextRun(t *testing.T) {
	h := newHarness(t)
	later := time.Now().Add(time.Hour)
	cron, every, at := Schedule{Cron: "0 9 * * *"}, Schedule{EverySeconds: 60}, Schedule{At: &later}
	for _, c := range []struct {
		state    string
		loaded   bool
		schedule Schedule
		next     bool
		note     string
	}{
		{stateActive, true, cron, true, "run once on wake"},
		{stateActive, true, at, true, "next wake or login"},
		{stateActive, true, every, false, "interval restarts at login"},
		{stateActive, false, cron, false, "`launchjob resume j` reloads it"},
		{statePaused, false, cron, false, ""},
		{stateCompleted, false, at, false, ""},
		{stateCompleted, true, at, false, ""}, // still running
	} {
		job := testJob("j")
		job.State, job.Schedule = c.state, c.schedule
		h.launchd.loaded = map[string]string{}
		if c.loaded {
			h.launchd.loaded["j"] = "plist"
		}
		v, err := h.app.view(job)
		if err != nil {
			t.Fatal(err)
		}
		if v.Loaded != c.loaded || (v.NextRun != nil) != c.next || !strings.Contains(v.Note, c.note) || (v.Note == "") != (c.note == "") {
			t.Errorf("%s, loaded %v, %s: next %v, note %q", c.state, c.loaded, v.ScheduleText, v.NextRun, v.Note)
		}
	}
}

func TestPickRun(t *testing.T) {
	h := newHarness(t)
	if _, err := h.app.pickRun("j", ""); err == nil || !strings.Contains(err.Error(), h.app.store.runnerLog("j")) {
		t.Errorf("without runs: %v", err)
	}
	const older, newer = "20261224T090000.000Z", "20261224T100000.000Z"
	h.saveRun("j", &Run{ID: older, Status: statusFailed}, nil)
	h.saveRun("j", &Run{ID: newer, Status: statusSucceeded}, nil)
	for id, want := range map[string]string{"": newer, older: older, newer: newer} {
		if r, err := h.app.pickRun("j", id); err != nil || r.ID != want {
			t.Errorf("--run %q: got %+v, %v", id, r, err)
		}
	}
}

func TestShowOutputSections(t *testing.T) {
	h := newHarness(t)
	run := &Run{ID: "r", Status: statusFailed, Error: "broke", DurationSeconds: 1.25}
	for _, c := range []struct {
		files      map[string]string
		lines      int
		want, json string
	}{
		{nil, 0, "", `"stdout": "",` + "\n" + `  "stderr": ""` + "\n"},
		{map[string]string{"stdout.log": "a\nb\n", "stderr.log": "c"}, 0, "--- stdout ---\na\nb\n--- stderr ---\nc\n", `"stdout": "a\nb\n"`},
		{map[string]string{"stdout.log": "a\nb\n", "stderr.log": "c\nd\n"}, 1, "--- stdout ---\nb\n--- stderr ---\nd\n", `"stderr": "d\n"`},
		// The raw JSON of an agent would only repeat its answer.
		{map[string]string{"stdout.log": "{}", "result.md": "answer"}, 0, "--- result ---\nanswer\n", `"result": "answer"`},
	} {
		job := testJob("j")
		if err := os.RemoveAll(h.app.store.jobDir("j")); err != nil {
			t.Fatal(err)
		}
		h.saveRun("j", run, c.files)
		var out strings.Builder
		app := *h.app
		app.out = &out
		if err := app.showOutput(job, run, c.lines); err != nil {
			t.Fatal(err)
		}
		if _, got, _ := strings.Cut(out.String(), "error: broke\n"); got != c.want {
			t.Errorf("%q: got %q, want %q", c.files, got, c.want)
		}
		out.Reset()
		app.json = true
		if err := app.showOutput(job, run, c.lines); err != nil {
			t.Fatal(err)
		}
		if !json.Valid([]byte(out.String())) {
			t.Errorf("not JSON: %s", out.String())
		}
		h.contains(out.String(), c.json, `"error": "broke"`)
	}
}
