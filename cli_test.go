package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// contains reports each of the wanted texts that is missing from out.
func (h *harness) contains(out string, want ...string) {
	h.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			h.Errorf("%q is missing from:\n%s", w, out)
		}
	}
}

// fails runs a command that must fail with a message containing want.
func (h *harness) fails(want string, args ...string) {
	h.Helper()
	if out, err := h.do(args...); err == nil || !strings.Contains(err.Error(), want) {
		h.Errorf("%q: got error %v, want %q\n%s", args, err, want, out)
	}
}

func TestStoreDefaultsToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for env, want := range map[string]string{"": filepath.Join(home, ".launchjob"), "/elsewhere": "/elsewhere"} {
		t.Setenv("LAUNCHJOB_HOME", env)
		if s, err := openStore(); err != nil || s.root != want {
			t.Errorf("LAUNCHJOB_HOME=%q: got %+v, %v; want %s", env, s, err, want)
		}
	}
}

func TestWantsJSONIgnoresTheCommand(t *testing.T) {
	for line, want := range map[string]bool{
		"list --json": true, "list -json": true, "list": false,
		"add j -- cmd --json": false, "add j --json -- cmd": true, "-- --json": false,
	} {
		if got := wantsJSON(strings.Fields(line)); got != want {
			t.Errorf("%s: got %v", line, got)
		}
	}
}

func TestRunReturnsTheExitCode(t *testing.T) {
	h := newHarness(t)
	for script, want := range map[string]int{"exit 0": 0, "exit 1": 1, "exit 255": 255, "kill -TERM $$": 128 + 15, "kill -KILL $$": 128 + 9} {
		h.must("add", "j", "--every", "1h", "--", "sh", "-c", script)
		_, err := h.do("run", "j")
		got := 0
		var code exitError
		if errors.As(err, &code) {
			got = int(code)
		} else if err != nil {
			t.Fatal(err)
		}
		if r := h.latest("j"); got != want || *r.ExitCode != want {
			t.Errorf("%s: exit %d, recorded %d, want %d", script, got, *r.ExitCode, want)
		}
	}
}

func TestStatusText(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	h.must("add", "j", "--every", "90s", "--timeout", "90s", "--notify", "never", "--", "sh", "-c", "exit 3")
	h.contains(h.must("status", "j"), "state:    active\n", "schedule: every 1m30s\n", "next:     -\n", "intervals that pass during sleep",
		`"-c" "exit 3"]`, "timeout:  1m30s\n", "notify:   never\n", "no runs yet; `launchjob run j`")
	_, _ = h.do("run", "j")
	out := h.must("status", "j")
	if strings.Contains(out, "env:") {
		t.Errorf("env shown, although none was given:\n%s", out)
	}
	h.contains(out, "RUN ")
	if !regexp.MustCompile(`failed \d{4}-\d\d-\d\d \d\d:\d\d \(exit 3\)`).MatchString(out) {
		t.Errorf("the result is missing from:\n%s", out)
	}
	if strings.Contains(out, "no runs yet") {
		t.Errorf("no runs yet, although it ran:\n%s", out)
	}

	h.must("add", "once", "--at", "+2h", "--timeout", "0", "--", "true")
	h.contains(h.must("status", "once"), "timeout:  none\n", "runs at the next wake or login")
	h.must("run", "once")
	if out := h.must("status", "once"); strings.Contains(out, "(exit") {
		t.Errorf("exit code shown for a success:\n%s", out)
	}
	h.must("pause", "once")
	if out := h.must("status", "once"); strings.Contains(out, "note:") || !strings.Contains(out, "next:     -\n") {
		t.Errorf("paused:\n%s", out)
	}

	h.must("add", "agent", "--cron", "0 9 * * *", "--claude", "look")
	out = h.must("status", "agent")
	h.contains(out, "claude:   look\n", "tools:    read-only\n", "mode:     dontAsk\n", "limits:   50 turns\n", " 09:00 ", "skipped")
	h.must("add", "agent", "--cron", "0 9 * * *", "--claude", "look", "--allow-tools", "Read,Edit", "--max-turns", "1", "--max-budget-usd", "1.5")
	h.contains(h.must("status", "agent"), "tools:    Read, Edit\n", "limits:   1 turns, $1.5\n")
	h.must("add", "agent", "--cron", "0 9 * * *", "--claude", "look", "--unrestricted")
	h.contains(h.must("status", "agent"), "tools:    from settings files\n")
	h.must("add", "agent", "--cron", "0 9 * * *", "--claude", "look", "--unrestricted", "--allow-tools", "Read,Edit")
	h.contains(h.must("status", "agent"), "tools:    from settings files, Read, Edit\n")
	h.must("update", "agent", "--permission-mode", "auto")
	h.contains(h.must("status", "agent"), "mode:     auto\n")
	h.contains(h.must("status", "agent", "--json"), `"permission_mode": "auto"`)
	if out := h.must("status", "agent"); strings.Contains(out, "denied:") || strings.Contains(out, "mcp:") {
		t.Errorf("options shown that were not given:\n%s", out)
	}
	h.must("update", "agent", "--deny-tools", "Edit,Bash(git push *)", "--no-mcp")
	h.contains(h.must("status", "agent"), "denied:   Edit, Bash(git push *)\n", "mcp:      off\n")
	h.contains(h.must("status", "agent", "--json"), `"deny_tools": [`, `"Bash(git push *)"`, `"no_mcp": true`)
	h.must("update", "agent", "--deny-tools", "", "--no-mcp=false")
	if out := h.must("status", "agent", "--json"); strings.Contains(out, "deny_tools") || strings.Contains(out, "no_mcp") {
		t.Errorf("the options were not removed:\n%s", out)
	}
}

func TestJobMissingFromLaunchd(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	row := func(state string) {
		t.Helper()
		if out := h.must("list"); !regexp.MustCompile(`(?m)^j +` + state + ` +every`).MatchString(out) {
			t.Errorf("want state %q:\n%s", state, out)
		}
	}
	row("active")
	_ = h.launchd.Unload("j")
	row("not loaded")
	h.contains(h.must("status", "j"), "`launchjob resume j` reloads it")
	h.fails("not loaded", "run", "j")
	h.must("resume", "j")
	row("active")
	if !h.launchd.Loaded("j") {
		t.Error("resume did not load the job")
	}
	h.must("pause", "j")
	row("paused")
}

func TestResumeRefusesAPassedOneShot(t *testing.T) {
	h := newHarness(t)
	h.must("add", "once", "--at", "+2h", "--", "true")
	h.must("pause", "once")
	h.must("resume", "once") // still ahead
	h.must("pause", "once")
	job, err := h.app.store.loadJob("once")
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	job.Schedule.At = &past
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	h.fails("has passed", "resume", "once")
}

func TestLogsSelectRunsAndLines(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "sh", "-c", `echo one; echo two; echo three; echo "id $LAUNCHJOB_RUN_ID"`)
	h.fails("has not run yet", "logs", "j")
	h.must("run", "j")
	first := h.latest("j").ID
	h.must("run", "j")
	if second := h.latest("j").ID; second == first {
		t.Fatal("same run ID")
	}
	h.contains(h.must("logs", "j", "--run", first), "id "+first, "one")
	if out := h.must("logs", "j", "--lines", "2"); strings.Contains(out, "two") || !strings.Contains(out, "three") || strings.Contains(out, "error:") {
		t.Errorf("--lines 2:\n%s", out)
	}
	h.fails("no run", "logs", "j", "--run", "missing")
	for _, id := range []string{"..", ".", "../runs"} {
		h.fails("invalid run id", "logs", "j", "--run", id)
	}
	h.fails("not a --claude job", "result", "j")
}

func TestCorruptRunIsReported(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.must("run", "j")
	if err := os.WriteFile(filepath.Join(h.app.store.runDir("j", h.latest("j").ID), "run.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"status", "logs", "run"} {
		h.fails("run.json", command, "j")
	}
}

// A run directory has no run.json while it is being created or pruned.
func TestUnfinishedRunDirectoryIsSkipped(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.must("run", "j")
	want := h.latest("j").ID
	_, lock, err := h.app.store.createRun("j")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if r := h.latest("j"); r == nil || r.ID != want {
		t.Errorf("latest run is %+v, want %s", r, want)
	}
}

func TestStaleRequestIsNotAManualRun(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	for age, want := range map[time.Duration]string{0: triggerManual, 2 * requestTTL: triggerSchedule} {
		file, then := h.app.store.requestFile("j"), time.Now().Add(-age)
		if err := errors.Join(writeFile(file, []byte("request")), os.Chtimes(file, then, then), h.runner.Exec("j")); err != nil {
			t.Fatal(err)
		}
		if r := h.latest("j"); r.Trigger != want {
			t.Errorf("a request %s old: trigger %s, want %s", age, r.Trigger, want)
		}
	}
}

// launchd is unloading the job when the runner is interrupted, so the runner
// must neither go on to the scheduled run nor unload the job itself.
func TestInterruptedOneShotStopsThere(t *testing.T) {
	for _, manual := range []bool{true, false} {
		h := newHarness(t)
		h.must("add", "once", "--at", "+2h", "--", "sleep", "60")
		job, err := h.app.store.loadJob("once")
		if err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-time.Minute)
		job.Schedule.At = &past
		if err := h.app.store.saveJob(job); err != nil {
			t.Fatal(err)
		}
		if manual {
			if err := writeFile(h.app.store.requestFile("once"), []byte("request")); err != nil {
				t.Fatal(err)
			}
		}
		h.runner.stop <- syscall.SIGTERM
		if err := h.runner.Exec("once"); err != nil {
			t.Fatal(err)
		}
		runs, err := h.app.store.runs("once", 0)
		if err != nil || len(runs) != 1 || runs[0].Status != statusInterrupted || !h.launchd.Loaded("once") {
			t.Errorf("manual %v: %d runs, %v, loaded %v", manual, len(runs), err, h.launchd.Loaded("once"))
		}
	}
}

func TestTimeoutHintsAtPermissionsOnlyWithoutOutput(t *testing.T) {
	h := newHarness(t)
	for script, hint := range map[string]bool{"": true, "echo out;": false, "echo err >&2;": false} {
		h.must("add", "j", "--every", "1h", "--timeout", "1s", "--", "sh", "-c", script+" exec sleep 60")
		_, _ = h.do("run", "j")
		r := h.latest("j")
		if !strings.HasPrefix(r.Error, "stopped after the 1s timeout") || strings.Contains(r.Error, "permission") != hint {
			t.Errorf("%q: %s", script, r.Error)
		}
	}
}

// launchd throttles starts, and kills the runner exitTimeOut seconds after SIGTERM. By then it must
// have stopped the job and recorded the outcome.
func TestTimeLimitsFitLaunchd(t *testing.T) {
	if startTimeout <= 10*time.Second {
		t.Errorf("startTimeout is %s, but launchd can wait 10s before it starts a job again", startTimeout)
	}
	if killGrace < time.Second || killGrace > (exitTimeOut-10)*time.Second {
		t.Errorf("killGrace is %s, exitTimeOut %ds", killGrace, exitTimeOut)
	}
}

func TestClaudeFailureKeepsTheBestReason(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ script, status, reason string }{
		{"exit 3", statusFailed, "exit status 3"},
		{"echo garbage; exit 3", statusFailed, "did not print a JSON result"},
		{"exit 0", statusFailed, "did not print a JSON result"},
		{`echo '{"subtype":"error_max_turns"}'; exit 1`, statusFailed, "reached --max-turns"},
		{`echo '{"subtype":"error_max_budget_usd"}'; exit 1`, statusFailed, "reached --max-budget-usd"},
		{`echo '{"subtype":"error_during_execution","errors":["a","b"]}'`, statusFailed, "claude: error_during_execution: a: b"},
		{"echo garbage; exec sleep 60", statusTimedOut, "stopped after the 1s timeout"},
	} {
		fakeClaude(t, c.script)
		h.must("add", "a", "--every", "1h", "--timeout", "1s", "--claude", "hi")
		_, err := h.do("run", "a")
		if code := exitError(0); !errors.As(err, &code) || code == 0 {
			t.Errorf("%s: run returned %v", c.script, err)
		}
		if r := h.latest("a"); r.Status != c.status || !strings.Contains(r.Error, c.reason) {
			t.Errorf("%s: %s, %q; want %s, %q", c.script, r.Status, r.Error, c.status, c.reason)
		}
		h.contains(h.must("logs", "a"), "error: "+h.latest("a").Error)
	}
}

func TestLogsListDeniedTools(t *testing.T) {
	h := newHarness(t)
	for denied, want := range map[string]bool{`{"tool_name":"Edit"},{"tool_name":"Write"}`: true, "": false} {
		fakeClaude(t, fmt.Sprintf(`echo '{"subtype":"success","result":"ok","permission_denials":[%s]}'`, denied))
		h.must("add", "a", "--every", "1h", "--claude", "hi")
		h.must("run", "a")
		if out := h.must("logs", "a"); strings.Contains(out, "denied tools: Edit, Write\n") != want || strings.Contains(out, "denied tools") != want {
			t.Errorf("denied %s:\n%s", denied, out)
		}
	}
}

func TestChangesReportWhatTheyDid(t *testing.T) {
	h := newHarness(t)
	h.contains(h.must("add", "j", "--every", "1h", "--", "true"), "state:    active\n")
	h.contains(h.must("pause", "j"), "state:    paused\n")
	h.contains(h.must("resume", "j"), "state:    active\n")
	h.contains(h.must("rm", "j"), "removed j")
}

func TestResumeLeavesALoadedJobAlone(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.launchd.loadErr = errors.New("loaded again, which would stop a run and restart the interval")
	h.must("resume", "j")
}

func TestAddFailsWhenTheOldJobStaysLoaded(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.app.launchd = &stuckLaunchd{h.launchd}
	h.fails("did not unload", "add", "j", "--every", "2h", "--", "true")
	if job, err := h.app.store.loadJob("j"); err != nil || job.Schedule.EverySeconds != 3600 {
		t.Errorf("job %+v, %v", job, err)
	}
}

// stuckLaunchd never unloads a job.
type stuckLaunchd struct{ *fakeLaunchd }

func (*stuckLaunchd) Unload(string) error { return errors.New("did not unload") }

func TestRunNoWaitReturnsWhileRunning(t *testing.T) {
	h := newHarness(t)
	hold := filepath.Join(t.TempDir(), "hold")
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.must("add", "j", "--every", "1h", "--timeout", "10s", "--", "sh", "-c", "while [ -e "+hold+" ]; do sleep 0.05; done")
	var out strings.Builder
	app := *h.app
	app.out = &out
	err := app.dispatch([]string{"run", "j", "--no-wait"})
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	h.launchd.wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	h.contains(out.String(), "running")
	if r := h.latest("j"); r.Status != statusSucceeded {
		t.Errorf("run: %+v", r)
	}
}

// launchd can stop the runner after the command of a manual run has ended, while the
// notification is sent. The one-shot job must stay active, to run at the next login.
func TestStopAfterManualRunKeepsTheOneShot(t *testing.T) {
	h := newHarness(t)
	h.must("add", "once", "--at", "+2h", "--notify", "always", "--", "true")
	job, err := h.app.store.loadJob("once")
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	job.Schedule.At = &past
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(h.app.store.requestFile("once"), []byte("request")); err != nil {
		t.Fatal(err)
	}
	h.runner.notify = func(string, string) error {
		select {
		case h.runner.stop <- syscall.SIGTERM:
		default:
		}
		return nil
	}
	if err := h.runner.Exec("once"); err != nil {
		t.Fatal(err)
	}
	if job, err = h.app.store.loadJob("once"); err != nil {
		t.Fatal(err)
	}
	runs, err := h.app.store.runs("once", 0)
	if err != nil || len(runs) != 1 || job.State != stateActive {
		t.Errorf("%d runs, %v, state %s", len(runs), err, job.State)
	}
}

// Run IDs sort by age, also when the clock was set back since the last run. Otherwise
// the new run would be the first one to prune, and `run` would never find it.
func TestRunAfterTheClockWasSetBack(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "echo", "hi")
	for i := range keepRuns {
		id := time.Now().Add(time.Hour + time.Duration(i)*time.Second).UTC().Format(runIDFormat)
		if err := h.app.store.saveRun("j", &Run{ID: id, Status: statusSucceeded}); err != nil {
			t.Fatal(err)
		}
	}
	h.contains(h.must("run", "j"), "hi")
	if r := h.latest("j"); r.Trigger != triggerManual {
		t.Errorf("latest run: %+v", r)
	}
}
