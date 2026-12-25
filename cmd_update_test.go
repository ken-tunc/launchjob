package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Updating a job gives the same job as adding it with the new options in place of the
// old ones.
func TestUpdateIsAddWithTheOtherOptionsKept(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	t.Setenv(configDirEnv, "/config")
	dirs := []string{t.TempDir(), t.TempDir()}
	options := map[string][]string{
		"--every": {"1h", "2h"}, "--timeout": {"0", "5m"}, "--cwd": dirs, "--env": {"K=1", "K=2"}, "--notify": {"never", "always"},
	}
	claudeOptions := map[string][]string{
		"--claude": {"look", "check"}, "--allow-tools": {"Read", "Edit,Bash(git log *)"}, "--unrestricted": nil,
		"--deny-tools": {"Bash(git push *)", "Edit,Bash(git commit *)"}, "--no-mcp": nil,
		"--max-turns": {"1", "9"}, "--max-budget-usd": {"0.5", "2"}, "--model": {"opus", "haiku"},
	}
	rapid.Check(t, func(t *rapid.T) {
		claude := rapid.Bool().Draw(t, "claude")
		var before, changes, after []string
		draw := func(flag string, values []string, required bool) {
			had := required || rapid.Bool().Draw(t, "had "+flag)
			change := rapid.Bool().Draw(t, "change "+flag)
			word := func(value int) []string {
				if values == nil {
					return []string{flag}
				}
				return []string{flag, values[value]}
			}
			if had {
				before = append(before, word(0)...)
			}
			if change {
				changes = append(changes, word(1)...)
				after = append(after, word(1)...)
			} else if had {
				after = append(after, word(0)...)
			}
		}
		draw("--cwd", options["--cwd"], true)
		draw("--every", options["--every"], true)
		for _, flag := range []string{"--timeout", "--env", "--notify"} {
			draw(flag, options[flag], false)
		}
		if claude {
			draw("--claude", claudeOptions["--claude"], true)
			modes := rapid.Permutation([]string{modeAuto, modeDontAsk}).Draw(t, "modes")
			draw("--permission-mode", modes, false)
			auto := slices.Contains(before, modeAuto) || slices.Contains(changes, modeAuto)
			draw("--allow-tools", claudeOptions["--allow-tools"], auto)
			for _, flag := range []string{"--deny-tools", "--unrestricted", "--no-mcp", "--max-turns", "--max-budget-usd", "--model"} {
				draw(flag, claudeOptions[flag], false)
			}
		} else {
			before, after = append(before, "--", "echo", "old"), append(after, "--", "echo", "old")
			if rapid.Bool().Draw(t, "change command") {
				changes, after = append(changes, "--", "echo", "new"), slices.Concat(after[:len(after)-1], []string{"new"})
			}
		}
		old := addJob(t, h, append([]string{"j"}, before...)...)
		if len(changes) > 0 {
			if out, err := h.do(append([]string{"update", "j"}, changes...)...); err != nil {
				t.Fatalf("update %q: %v\n%s", changes, err, out)
			}
		}
		got, err := h.app.store.loadJob("j")
		if err != nil {
			t.Fatal(err)
		}
		if !got.CreatedAt.Equal(old.CreatedAt) {
			t.Fatalf("created at %s, want %s", got.CreatedAt, old.CreatedAt)
		}
		plist := h.launchd.loaded["j"]
		want := addJob(t, h, append([]string{"j"}, after...)...)
		want.CreatedAt = got.CreatedAt
		if !reflect.DeepEqual(got, want) || plist != h.launchd.loaded["j"] {
			t.Fatalf("%q, then %q:\n got %+v %+v\nwant %+v %+v", before, changes, got, got.Claude, want, want.Claude)
		}
	})
}

func TestUpdateKeepsTheSavedPath(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	old, err := h.app.store.loadJob("j")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin")
	h.must("update", "j", "--every", "2h")
	if job, err := h.app.store.loadJob("j"); err != nil || job.Env["PATH"] != old.Env["PATH"] {
		t.Errorf("PATH %q, %v", job.Env["PATH"], err)
	}
}

func TestUpdateWithAPromptFindsClaudeAgain(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	h.must("add", "j", "--every", "1h", "--claude", "look")
	old, err := h.app.store.loadJob("j")
	if err != nil {
		t.Fatal(err)
	}
	fakeClaude(t, "true")
	h.must("update", "j", "--claude", "check")
	if job, err := h.app.store.loadJob("j"); err != nil || job.Claude.Path == old.Claude.Path {
		t.Errorf("still uses the old program: %+v, %v", job.Claude, err)
	}
}

func TestUpdateSavesTheConfigDirOnlyWhenSet(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	t.Setenv(configDirEnv, "")
	h.must("add", "j", "--every", "1h", "--claude", "look")
	for _, dir := range []string{"", "/config"} {
		t.Setenv(configDirEnv, dir)
		h.must("update", "j", "--unrestricted")
		job, err := h.app.store.loadJob("j")
		if err != nil {
			t.Fatal(err)
		}
		if got, saved := job.Env[configDirEnv]; got != dir || saved != (dir != "") {
			t.Errorf("saved %q (%t), want %q", got, saved, dir)
		}
	}
	h.must("update", "j", "--unrestricted=false")
	h.contains(h.must("status", "j"), "tools:    read-only\n")
}

func TestUpdateRetriesSlowUnload(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.app.launchd = &flakyLaunchd{fakeLaunchd: h.launchd, unloadErr: errors.New("did not unload")}
	h.must("update", "j", "--every", "2h")
	if !h.launchd.Loaded("j") {
		t.Error("not loaded")
	}
}

func TestUpdateToTheDefaultNotification(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	h.must("add", "command", "--every", "1h", "--notify", "never", "--", "true")
	h.must("add", "agent", "--every", "1h", "--notify", "never", "--claude", "look")
	for name, want := range map[string]string{"command": notifyFailure, "agent": notifyAlways} {
		h.must("update", name, "--notify", "")
		if job, err := h.app.store.loadJob(name); err != nil || job.Notify != want {
			t.Errorf("%s: %+v, %v", name, job, err)
		}
	}
}

func TestUpdateNeedsAPermanentBinary(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.app.executable = "/tmp/go-build1/b001/exe/launchjob"
	h.fails("go install", "update", "j", "--every", "2h")
	if job, err := h.app.store.loadJob("j"); err != nil || job.Schedule.EverySeconds != 3600 || !h.launchd.Loaded("j") {
		t.Errorf("the job changed: %+v, %v", job, err)
	}
}

func TestUpdateLeavesAPausedJobPaused(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--env", "K=secret", "--", "true")
	h.must("pause", "j")
	h.contains(h.must("update", "j", "--every", "2h"), "state:    paused\n", "every 2h0m0s", "env:      K (values hidden)\n")
	if h.launchd.Loaded("j") {
		t.Error("the paused job was loaded")
	}
	h.must("resume", "j")
	if job, err := h.app.store.loadJob("j"); err != nil || job.Schedule.EverySeconds != 7200 || job.Env["K"] != "secret" {
		t.Errorf("%+v, %v", job, err)
	}
}

func TestUpdateOfACompletedOneShotNeedsASchedule(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--at", "+1h", "--", "true")
	job, err := h.app.store.loadJob("j")
	if err != nil {
		t.Fatal(err)
	}
	job.State = stateCompleted
	if err := errors.Join(h.app.store.saveJob(job), h.launchd.Unload("j")); err != nil {
		t.Fatal(err)
	}
	h.fails("already run", "update", "j", "--timeout", "5m")
	if h.launchd.Loaded("j") {
		t.Error("the completed job was loaded")
	}
	h.contains(h.must("update", "j", "--at", "+2h"), "state:    active\n")
	if !h.launchd.Loaded("j") {
		t.Error("not loaded")
	}
}

// The runner may start the job until the unload has finished.
func TestUpdateDoesNotReviveAJobThatJustRan(t *testing.T) {
	for _, c := range []struct {
		change, want string
	}{{"--timeout 5m", stateCompleted}, {"--at +2h", stateActive}} {
		h := newHarness(t)
		h.must("add", "j", "--at", "+1h", "--", "true")
		h.app.launchd = &racingLaunchd{h.launchd, func() {
			job, err := h.app.store.loadJob("j")
			if err != nil {
				t.Fatal(err)
			}
			job.State = stateCompleted
			if err := h.app.store.saveJob(job); err != nil {
				t.Fatal(err)
			}
		}}
		_, err := h.do(append([]string{"update", "j"}, strings.Fields(c.change)...)...)
		if (err == nil) != (c.want == stateActive) {
			t.Errorf("%s: %v", c.change, err)
		}
		if job, err := h.app.store.loadJob("j"); err != nil || job.State != c.want || h.launchd.Loaded("j") != (c.want == stateActive) {
			t.Errorf("%s: %+v, %v, loaded %t", c.change, job, err, h.launchd.Loaded("j"))
		}
	}
}

func TestUpdateFailures(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	h.must("add", "command", "--every", "1h", "--", "true")
	h.must("add", "agent", "--every", "1h", "--claude", "look")
	h.must("add", "auto", "--every", "1h", "--claude", "look", "--unrestricted", "--permission-mode", "auto")
	h.must("add", "nomcp", "--every", "1h", "--claude", "look", "--no-mcp")
	for _, c := range []struct{ line, want string }{
		{"command", "nothing to change"},
		{"command --json", "nothing to change"},
		{"command --timeout 5m --", "nothing to run"},
		{"command --every 1h --cron @daily", "exactly one"},
		{"command --every 1s", "at least"},
		{"command --timeout 1ms", "whole seconds"},
		{"command --cwd /nonexistent", "does not exist"},
		{"command --notify sometimes", "--notify must be"},
		{"command --env K=***", "hidden value of K"},
		{"command --env K=\xff", "not valid UTF-8"},
		{"command --model opus", "only applies to --claude"},
		{"command --claude look", "use `launchjob add`"},
		{"command -- no-such-command", "cannot run"},
		{"agent -- true", "use `launchjob add`"},
		{"agent --claude=", "needs a prompt"},
		{"agent --max-turns 0", "must be positive"},
		{"agent --max-budget-usd 0", "must be positive"},
		{"agent --allow-tools ,", "--allow-tools is empty"},
		{"agent --deny-tools Bash(git", "is not a rule"},
		{"nomcp --allow-tools mcp__x__y", "give only one of them"},
		{"agent --permission-mode plan", "must be dontAsk or auto"},
		{"agent --permission-mode auto", "name the tools with --allow-tools"},
		{"auto --unrestricted=false", "name the tools with --allow-tools"},
	} {
		name := strings.Fields(c.line)[0]
		before, err := os.ReadFile(h.app.store.jobFile(name))
		if err != nil {
			t.Fatal(err)
		}
		h.fails(c.want, append([]string{"update"}, strings.Fields(c.line)...)...)
		if after, err := os.ReadFile(h.app.store.jobFile(name)); err != nil || string(after) != string(before) || !h.launchd.Loaded(name) {
			t.Errorf("%q changed the job: %s, %v", c.line, after, err)
		}
	}
	h.launchd.loadErr = errors.New("refused")
	h.fails("refused", "update", "command", "--every", "2h")
	if job, err := h.app.store.loadJob("command"); err != nil || job.Schedule.EverySeconds != 3600 || !h.launchd.Loaded("command") {
		t.Errorf("the previous job was not put back: %+v, %v", job, err)
	}
	h.app.launchd = &stuckLaunchd{h.launchd}
	h.fails("did not unload", "update", "command", "--every", "2h")
}

func TestSilentRunsGetAHint(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	for _, c := range []struct {
		age        time.Duration
		claude     *ClaudeRun
		file, text string
		want       string
	}{
		{age: 50 * time.Second},
		{age: 2 * time.Minute, want: silentHint},
		{age: 2 * time.Minute, claude: &ClaudeRun{}, want: silentClaudeHint},
		{age: 2 * time.Minute, file: "stdout.log", want: silentHint}, // the runner creates empty files
		{age: 2 * time.Minute, file: "stdout.log", text: "x"},
		{age: 2 * time.Minute, file: "stderr.log", text: "x"},
	} {
		id, lock, err := h.app.store.createRun("j")
		if err != nil {
			t.Fatal(err)
		}
		dir := h.app.store.runDir("j", id)
		if c.file != "" {
			if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.app.store.saveRun("j", &Run{ID: id, Status: statusRunning, StartedAt: time.Now().Add(-c.age), Claude: c.claude}); err != nil {
			t.Fatal(err)
		}
		r := h.latest("j")
		if r.Hint != c.want || r.DurationSeconds < c.age.Seconds() || r.DurationSeconds > c.age.Seconds()+30 {
			t.Errorf("%+v: %+v", c, r)
		}
		for _, command := range []string{"status", "logs"} {
			if out := h.must(command, "j"); strings.Contains(out, "hint:") != (c.want != "") || !strings.Contains(out, c.want) {
				t.Errorf("%+v: %s printed\n%s", c, command, out)
			}
		}
		lock.Close()
		if r := h.latest("j"); r.Hint != "" || r.Status != statusInterrupted {
			t.Errorf("after the runner died: %+v", r)
		}
	}
}

func TestRunGivesTheHintOnceWhileWaiting(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	id, lock, err := h.app.store.createRun("j")
	if err != nil {
		t.Fatal(err)
	}
	run := &Run{ID: id, Status: statusRunning, StartedAt: time.Now().Add(-time.Hour)}
	if err := h.app.store.saveRun("j", run); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(500*time.Millisecond, func() { lock.Close() })
	var remarks strings.Builder
	h.app.err = &remarks
	r, err := h.app.awaitFinish("j", id)
	if err != nil || r.Status != statusInterrupted || strings.Count(remarks.String(), silentHint) != 1 {
		t.Errorf("%+v, %v, printed %q", r, err, remarks.String())
	}
}
