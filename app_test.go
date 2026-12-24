package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeLaunchd starts the real runner in a goroutine.
type fakeLaunchd struct {
	start   func(name string) error // replaces Start when set
	mu      sync.Mutex
	loaded  map[string]string
	loadErr error
	runner  *Runner
	wg      sync.WaitGroup
}

func (f *fakeLaunchd) Load(name string, plist []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadErr != nil {
		err := f.loadErr
		f.loadErr = nil
		return err
	}
	f.loaded[name] = string(plist)
	return nil
}

func (f *fakeLaunchd) Unload(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.loaded, name)
	return nil
}
func (f *fakeLaunchd) Retire(name string) error { return f.Unload(name) }

func (f *fakeLaunchd) Loaded(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loaded[name] != ""
}

func (f *fakeLaunchd) Start(name string) error {
	if f.start != nil {
		return f.start(name)
	}
	f.wg.Go(func() { _ = f.runner.Exec(name) })
	return nil
}

type harness struct {
	*testing.T
	app           *App
	launchd       *fakeLaunchd
	runner        *Runner
	notifications []string
}

func newHarness(t *testing.T) *harness {
	t.Setenv("HOME", t.TempDir()) // the default, in case a mutant ignores LAUNCHJOB_HOME
	t.Setenv("LAUNCHJOB_HOME", t.TempDir())
	t.Setenv(agentRunEnv, "")
	t.Setenv(jobEnvName, "")
	store, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	start := startTimeout
	startTimeout = 5 * time.Second // the fake starts jobs at once
	t.Cleanup(func() { startTimeout = start })
	h := &harness{T: t, launchd: &fakeLaunchd{loaded: map[string]string{}}}
	h.runner = &Runner{store: store, launchd: h.launchd, stop: make(chan os.Signal, 1),
		notify: func(title, body string) error {
			h.notifications = append(h.notifications, title+"\n"+body)
			return nil
		}}
	h.launchd.runner = h.runner
	h.app = &App{store: store, launchd: h.launchd, executable: "/usr/local/bin/launchjob"}
	t.Cleanup(h.launchd.wg.Wait)
	return h
}

func (h *harness) do(args ...string) (string, error) {
	h.Helper()
	var out bytes.Buffer
	app := *h.app
	app.out, app.err = &out, &out
	err := app.dispatch(args)
	h.launchd.wg.Wait()
	return out.String(), err
}

func (h *harness) must(args ...string) string {
	h.Helper()
	out, err := h.do(args...)
	if err != nil {
		h.Fatalf("%q: %v\n%s", args, err, out)
	}
	return out
}

func (h *harness) latest(name string) *Run {
	h.Helper()
	r, err := h.app.store.latestRun(name)
	if err != nil {
		h.Fatal(err)
	}
	return r
}

func script(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeClaude(t *testing.T, body string) {
	t.Helper()
	t.Setenv("PATH", filepath.Dir(script(t, "claude", body))+":"+os.Getenv("PATH"))
}

func TestAddRunLogs(t *testing.T) {
	h := newHarness(t)
	cwd := t.TempDir()
	h.must("add", "hello", "--every", "30m", "--cwd", cwd, "--env", "WHO=world", "--",
		"sh", "-c", `echo "hi $WHO"; pwd; echo oops >&2`)
	out := h.must("run", "hello", "--json")
	var got struct {
		Run
		Stdout, Stderr string
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Stdout, "hi world\n") || !strings.Contains(got.Stdout, filepath.Base(cwd)) ||
		got.Stderr != "oops\n" || got.Status != statusSucceeded || *got.ExitCode != 0 || got.Trigger != triggerManual {
		t.Errorf("unexpected run: %s", out)
	}
	if len(h.notifications) != 0 {
		t.Errorf("success was notified: %q", h.notifications)
	}
	if out := h.must("logs", "hello"); !strings.Contains(out, "hi world") {
		t.Errorf("logs: %s", out)
	}
	if out := h.must("list"); !strings.Contains(out, "succeeded") {
		t.Errorf("list: %s", out)
	}
}

func TestFailureKeepsExitCodeAndNotifies(t *testing.T) {
	h := newHarness(t)
	h.must("add", "bad", "--cron", "0 9 * * *", "--", "sh", "-c", "exit 3")
	_, err := h.do("run", "bad")
	var code exitError
	if !errors.As(err, &code) || code != 3 {
		t.Errorf("got %v, want exit 3", err)
	}
	if len(h.notifications) != 1 || !strings.Contains(h.notifications[0], "bad failed") {
		t.Errorf("notifications: %q", h.notifications)
	}
}

func TestCommandThatVanishedIsRecorded(t *testing.T) {
	h := newHarness(t)
	path := script(t, "job", "true")
	h.must("add", "gone", "--every", "1h", "--", path)
	os.Remove(path)
	if _, err := h.do("run", "gone"); err == nil {
		t.Error("run succeeded")
	}
	if r := h.latest("gone"); r.Status != statusFailed || r.Error == "" {
		t.Errorf("run: %+v", r)
	}
}

func TestTimeoutKillsTheWholeGroup(t *testing.T) {
	h := newHarness(t)
	old := killGrace
	killGrace = 200 * time.Millisecond
	defer func() { killGrace = old }()
	pidFile := filepath.Join(t.TempDir(), "pid")
	h.must("add", "slow", "--every", "1h", "--timeout", "1s", "--",
		"sh", "-c", `trap "" TERM; sleep 60 & echo $! > `+pidFile+`; wait; wait; sleep 60`)
	_, err := h.do("run", "slow")
	var code exitError
	if !errors.As(err, &code) || code != exitTimeout {
		t.Errorf("got %v, want exit %d", err, exitTimeout)
	}
	if r := h.latest("slow"); r.Status != statusTimedOut || !strings.Contains(r.Error, "no output") {
		t.Errorf("run: %+v", r)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := json.Unmarshal(b, &pid); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if stat, err := os.ReadFile("/proc/" + strings.TrimSpace(string(b)) + "/stat"); err == nil && strings.Contains(string(stat), ") Z ") {
			return // killed, waiting for init to reap it
		}
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("child %d is still running", pid)
}

func TestStoppedChildrenGetTimeToCleanUp(t *testing.T) {
	h := newHarness(t)
	cleaned := filepath.Join(t.TempDir(), "cleaned")
	child := script(t, "child", `trap 'sleep 0.3; echo ok > `+cleaned+`; exit' TERM; sleep 60 & wait`)
	h.must("add", "j", "--every", "1h", "--timeout", "1s", "--", "sh", "-c", child+"; true")
	if _, err := h.do("run", "j"); err == nil {
		t.Error("run succeeded")
	}
	if _, err := os.Stat(cleaned); err != nil {
		t.Errorf("the child was killed before it could clean up: %v", err)
	}
}

func TestOneShotSurvivesFailedNotification(t *testing.T) {
	h := newHarness(t)
	h.runner.notify = func(string, string) error { return errors.New("no notifications") }
	h.must("add", "once", "--at", "+2h", "--notify", "always", "--", "true")
	job, err := h.app.store.loadJob("once")
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute) // it came due during the manual run
	job.Schedule.At = &past
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(h.app.store.requestFile("once"), []byte("manual")); err != nil {
		t.Fatal(err)
	}
	if err := h.runner.Exec("once"); err == nil {
		t.Error("the notification error was lost")
	}
	if runs, _ := h.app.store.runs("once", 0); len(runs) != 2 || runs[0].Trigger != triggerSchedule || h.launchd.Loaded("once") {
		t.Errorf("runs %d, loaded %v", len(runs), h.launchd.Loaded("once"))
	}
}

func TestSignalMarksRunInterrupted(t *testing.T) {
	h := newHarness(t)
	h.must("add", "long", "--every", "1h", "--", "sleep", "60")
	h.runner.stop <- syscall.SIGTERM
	if err := h.runner.Exec("long"); err != nil {
		t.Fatal(err)
	}
	if r := h.latest("long"); r.Status != statusInterrupted || r.DurationSeconds > 5 {
		t.Errorf("run: %+v", r)
	}
}

func TestAbandonedRunIsInterrupted(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	id, lock, err := h.app.store.createRun("j")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.app.store.saveRun("j", &Run{ID: id, Status: statusRunning, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if r := h.latest("j"); r.Status != statusRunning {
		t.Errorf("locked run: %s", r.Status)
	}
	if _, err := h.do("run", "j"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("second run: %v", err)
	}
	lock.Close()
	if r := h.latest("j"); r.Status != statusInterrupted {
		t.Errorf("abandoned run: %s", r.Status)
	}
}

func TestOneShot(t *testing.T) {
	h := newHarness(t)
	h.must("add", "once", "--at", "+2h", "--", "echo", "done")
	// RunAtLoad starts the runner early, which must do nothing.
	if err := h.runner.Exec("once"); err != nil || h.latest("once") != nil {
		t.Fatalf("ran early: %v", err)
	}
	h.must("run", "once") // a manual test does not use up the schedule
	job, _ := h.app.store.loadJob("once")
	if job.State != stateActive {
		t.Fatalf("state after manual run: %s", job.State)
	}
	past := time.Now().Add(-time.Hour)
	job.Schedule.At = &past
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second start must not run it again
		if err := h.runner.Exec("once"); err != nil {
			t.Fatal(err)
		}
	}
	runs, _ := h.app.store.runs("once", 0)
	if len(runs) != 2 || runs[0].Trigger != triggerSchedule || h.launchd.Loaded("once") {
		t.Errorf("runs %d, loaded %v", len(runs), h.launchd.Loaded("once"))
	}
	if out := h.must("logs", "once"); !strings.Contains(out, "done") {
		t.Errorf("logs after completion: %s", out)
	}
	if _, err := h.do("resume", "once"); err == nil {
		t.Error("completed job was resumed")
	}
}

func TestPauseResumeRemove(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--cron", "0 9 * * *", "--", "true")
	h.must("pause", "j")
	if job, err := h.app.store.loadJob("j"); err != nil || job.State != statePaused || h.launchd.Loaded("j") {
		t.Errorf("job %+v, %v, loaded %v", job, err, h.launchd.Loaded("j"))
	}
	if _, err := h.do("run", "j"); err == nil {
		t.Error("paused job ran")
	}
	h.must("resume", "j")
	if !h.launchd.Loaded("j") {
		t.Error("not loaded after resume")
	}
	h.must("rm", "j")
	if _, err := h.do("status", "j"); err == nil || h.launchd.Loaded("j") {
		t.Error("job survived rm")
	}
	if _, err := os.Stat(h.app.store.jobDir("j")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rm left files: %v", err)
	}
}

func TestFailedReplacementRestoresPreviousJob(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "echo", "old")
	h.launchd.loadErr = errors.New("refused")
	if _, err := h.do("add", "j", "--every", "2h", "--", "echo", "new"); err == nil {
		t.Fatal("add succeeded")
	}
	job, err := h.app.store.loadJob("j")
	if err != nil || job.Command[1] != "old" || !h.launchd.Loaded("j") {
		t.Errorf("job %+v, %v", job, err)
	}
	h.launchd.loadErr = errors.New("refused")
	if _, err := h.do("add", "k", "--every", "2h", "--", "true"); err == nil {
		t.Fatal("add succeeded")
	}
	if _, err := h.app.store.loadJob("k"); err == nil {
		t.Error("failed new job was kept")
	}
}

// racingLaunchd lets the runner start just before the first unload.
type racingLaunchd struct {
	*fakeLaunchd
	before func()
}

func (r *racingLaunchd) Unload(name string) error {
	if f := r.before; f != nil {
		r.before = nil
		f()
	}
	return r.fakeLaunchd.Unload(name)
}

func TestFailedReplacementDoesNotReviveCompletedJob(t *testing.T) {
	h := newHarness(t)
	h.must("add", "once", "--at", "+2h", "--", "true")
	job, _ := h.app.store.loadJob("once")
	past := time.Now().Add(-time.Hour)
	job.Schedule.At = &past
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	h.launchd.loadErr = errors.New("refused")
	h.app.launchd = &racingLaunchd{h.launchd, func() {
		if err := h.runner.Exec("once"); err != nil {
			t.Error(err)
		}
	}}
	if _, err := h.do("add", "once", "--at", "+3h", "--", "true"); err == nil {
		t.Fatal("add succeeded")
	}
	if job, _ := h.app.store.loadJob("once"); job.State != stateCompleted || h.launchd.Loaded("once") {
		t.Errorf("state %s, loaded %v", job.State, h.launchd.Loaded("once"))
	}
}

// flakyLaunchd runs a hook in Loaded and fails the first Unload.
type flakyLaunchd struct {
	*fakeLaunchd
	onLoaded  func()
	unloadErr error
}

func (f *flakyLaunchd) Loaded(name string) bool {
	if f.onLoaded != nil {
		f.onLoaded()
	}
	return f.fakeLaunchd.Loaded(name)
}

func (f *flakyLaunchd) Unload(name string) error {
	if err := f.unloadErr; err != nil {
		f.unloadErr = nil
		return err
	}
	return f.fakeLaunchd.Unload(name)
}

func TestResumeDoesNotReviveCompletedJob(t *testing.T) {
	h := newHarness(t)
	h.must("add", "once", "--at", "+2h", "--", "true")
	job, _ := h.app.store.loadJob("once")
	past := time.Now().Add(-time.Hour)
	job.Schedule.At = &past
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	h.app.launchd = &flakyLaunchd{fakeLaunchd: h.launchd, onLoaded: func() {
		if err := h.runner.Exec("once"); err != nil {
			t.Error(err)
		}
	}}
	if _, err := h.do("resume", "once"); err == nil {
		t.Error("resume succeeded")
	}
	if job, _ := h.app.store.loadJob("once"); job.State != stateCompleted || h.launchd.Loaded("once") {
		t.Errorf("state %s, loaded %v", job.State, h.launchd.Loaded("once"))
	}
}

func TestReplacementRetriesSlowUnload(t *testing.T) {
	h := newHarness(t)
	h.must("add", "slow", "--every", "1h", "--", "true")
	h.app.launchd = &flakyLaunchd{fakeLaunchd: h.launchd, unloadErr: errors.New("did not unload")}
	h.must("add", "slow", "--every", "2h", "--", "true")
	if job, _ := h.app.store.loadJob("slow"); job.Schedule.EverySeconds != 7200 || !h.launchd.Loaded("slow") {
		t.Errorf("every %d, loaded %v", job.Schedule.EverySeconds, h.launchd.Loaded("slow"))
	}
}

func TestClaudeJob(t *testing.T) {
	h := newHarness(t)
	args := filepath.Join(t.TempDir(), "args")
	fakeClaude(t, `printf '%s\n' "$@" > `+args+`
echo '{"type":"result","subtype":"success","is_error":false,"result":"final","earlier_results":["first"],"session_id":"s-1","num_turns":3,"total_cost_usd":0.12,"permission_denials":[{"tool_name":"Edit"},{"tool_name":"Edit"}]}'
echo "$LAUNCHJOB_AGENT_RUN" >&2`)
	h.must("add", "review", "--cron", "0 9 * * 1-5", "--claude", "--look at it")
	h.must("run", "review")
	if out := h.must("result", "review"); !strings.HasPrefix(out, "first\n\nfinal\n") || !strings.Contains(out, "--resume s-1") {
		t.Errorf("result: %s", out)
	}
	r := h.latest("review")
	if r.Claude.SessionID != "s-1" || r.Claude.NumTurns != 3 || !slices.Equal(r.Claude.DeniedTools, []string{"Edit"}) {
		t.Errorf("claude: %+v", r.Claude)
	}
	if out := h.must("logs", "review"); !strings.Contains(out, "--- stderr ---\n1\n") {
		t.Errorf("agent marker missing: %s", out)
	}
	if len(h.notifications) != 1 || !strings.Contains(h.notifications[0], "final") {
		t.Errorf("notifications: %q", h.notifications)
	}
	b, _ := os.ReadFile(args)
	if !strings.HasSuffix(string(b), "--allowedTools\nRead\nGlob\nGrep\n--\n--look at it\n") {
		t.Errorf("args: %s", b)
	}
}

func TestClaudeErrorWithExitZeroFails(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, `echo '{"subtype":"success","is_error":true,"result":"Not logged in"}'`)
	h.must("add", "a", "--every", "1h", "--claude", "hi")
	if _, err := h.do("run", "a"); err == nil {
		t.Error("run succeeded")
	}
	if r := h.latest("a"); r.Status != statusFailed || !strings.Contains(r.Error, "Not logged in") {
		t.Errorf("run: %+v", r)
	}
	if _, err := h.do("result", "a"); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Errorf("result: %v", err)
	}
}

func TestClaudeVerboseOutput(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, `echo '[{"type":"system","subtype":"init"},{"type":"result","subtype":"success","result":"final","session_id":"s-1"},{"type":"system","subtype":"late"}]'`)
	h.must("add", "a", "--every", "1h", "--claude", "hi")
	h.must("run", "a")
	if out := h.must("result", "a"); !strings.HasPrefix(out, "final\n") {
		t.Errorf("result: %s", out)
	}
}

func TestUnrestrictedKeepsConfigDir(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	t.Setenv(configDirEnv, "/current")
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{nil, ""},
		{[]string{"--unrestricted"}, "/current"},
		{[]string{"--unrestricted", "--env", configDirEnv + "=/given"}, "/given"},
	} {
		h.must(append([]string{"add", "j", "--every", "1h", "--claude", "hi"}, c.flags...)...)
		job, err := h.app.store.loadJob("j")
		if err != nil {
			t.Fatal(err)
		}
		if got := job.Env[configDirEnv]; got != c.want {
			t.Errorf("%q saved %q, want %q", c.flags, got, c.want)
		}
	}
}

func TestEnvValuesAreHidden(t *testing.T) {
	h := newHarness(t)
	out := h.must("add", "j", "--every", "1h", "--json", "--env", "TOKEN=secret", "--", "sh", "-c", `echo "$TOKEN"`)
	out += h.must("list", "--json") + h.must("status", "j", "--json")
	if strings.Contains(out, "secret") || strings.Count(out, `"TOKEN": "***"`) != 3 {
		t.Errorf("env: %s", out)
	}
	if out := h.must("run", "j"); !strings.Contains(out, "secret") {
		t.Errorf("the job did not get the value: %s", out)
	}
}

func TestRunWaitsForPreviousRunner(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	id, lock, err := h.app.store.createRun("j")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.app.store.saveRun("j", &Run{ID: id, Status: statusSucceeded, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	const notifying = 300 * time.Millisecond
	start := time.Now()
	time.AfterFunc(notifying, func() { lock.Close() })
	h.must("run", "j")
	if r := h.latest("j"); r.ID == id || r.StartedAt.Sub(start) < notifying {
		t.Errorf("started while the previous runner was alive: %+v", r)
	}
}

func TestRunSeesRunStartedWhileWaiting(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	id, lock, err := h.app.store.createRun("j")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.app.store.saveRun("j", &Run{ID: id, Status: statusSucceeded, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	next := make(chan *os.File, 1)
	time.AfterFunc(200*time.Millisecond, func() {
		id, nextLock, err := h.app.store.createRun("j")
		if err == nil {
			err = h.app.store.saveRun("j", &Run{ID: id, Status: statusRunning, StartedAt: time.Now()})
		}
		if err != nil {
			t.Error(err)
		}
		next <- nextLock
		lock.Close()
	})
	_, err = h.do("run", "j")
	(<-next).Close()
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(h.app.store.requestFile("j")); err == nil {
		t.Error("a run request was left behind")
	}
}

func TestRunSurvivesFailedStartRetry(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	starts := 0
	h.launchd.start = func(name string) error {
		if starts++; starts > 1 {
			return errors.New("already in progress")
		}
		h.launchd.wg.Go(func() { // launchd throttles the first start
			time.Sleep(startRetry + 500*time.Millisecond)
			_ = h.runner.Exec(name)
		})
		return nil
	}
	h.must("run", "j")
	if starts < 2 {
		t.Error("the start was not retried")
	}
}

func TestPauseStopsRunningOneShot(t *testing.T) {
	h := newHarness(t)
	h.must("add", "once", "--at", "+2h", "--", "true")
	job, err := h.app.store.loadJob("once")
	if err != nil {
		t.Fatal(err)
	}
	job.State = stateCompleted // as the runner records before it starts the command
	if err := h.app.store.saveJob(job); err != nil {
		t.Fatal(err)
	}
	h.must("pause", "once")
	if h.launchd.Loaded("once") {
		t.Error("still loaded")
	}
	if _, err := h.do("pause", "once"); err == nil {
		t.Error("finished one-shot job was paused")
	}
}

func TestAddDropsLeftoverRunRequest(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	if err := writeFile(h.app.store.requestFile("j"), []byte("old")); err != nil {
		t.Fatal(err)
	}
	h.must("add", "j", "--at", "+2h", "--", "true")
	if err := h.runner.Exec("j"); err != nil || h.latest("j") != nil { // RunAtLoad
		t.Errorf("one-shot job ran early: %v", err)
	}
}

func TestClaudeArgsForAllowedTools(t *testing.T) {
	c := ClaudeOptions{Prompt: "p", MaxTurns: 5, AllowTools: splitTools("Read, Bash(git commit *),Bash(a,b),mcp__x__y")}
	args := c.args("id")
	if i := slices.Index(args, "--tools"); args[i+1] != "Read,Bash" {
		t.Errorf("--tools %s", args[i+1])
	}
	i := slices.Index(args, "--allowedTools")
	if got := args[i+1:]; !slices.Equal(got, []string{"Read", "Bash(git commit *)", "Bash(a,b)", "mcp__x__y", "--", "p"}) {
		t.Errorf("--allowedTools %q", got)
	}
	if slices.Contains(args, "--strict-mcp-config") {
		t.Error("MCP servers are disabled although an MCP tool is allowed")
	}
}

func TestScheduledAgentCannotChangeJobs(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	t.Setenv(agentRunEnv, "1")
	for _, args := range [][]string{{"add", "k", "--every", "1h", "--", "true"}, {"update", "j", "--every", "2h"}, {"run", "j"}, {"pause", "j"}, {"resume", "j"}, {"rm", "j"}} {
		if _, err := h.do(args...); err == nil {
			t.Errorf("%q was allowed", args)
		}
	}
	h.must("list")
}

func TestJobCannotChangeItself(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.must("add", "other", "--every", "1h", "--", "true")
	id, lock, err := h.app.store.createRun("j")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	t.Setenv(jobEnvName, "j")
	t.Setenv(runEnvName, id)
	for _, args := range [][]string{{"add", "j", "--every", "2h", "--", "true"}, {"update", "j", "--every", "2h"}, {"pause", "j"}, {"rm", "j"}} {
		if _, err := h.do(args...); err == nil || !strings.Contains(err.Error(), "itself") {
			t.Errorf("%q: %v", args, err)
		}
	}
	if !h.launchd.Loaded("j") {
		t.Error("the job was unloaded")
	}
	h.must("rm", "other")
	// A process that outlives the run, such as a tmux server, is not the job.
	lock.Close()
	h.must("pause", "j")
	h.must("rm", "j")
}

func TestSkill(t *testing.T) {
	want, err := os.ReadFile("skills/launchjob/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := (&App{out: &out}).skill(nil); err != nil || out.String() != string(want) {
		t.Errorf("%v\n%s", err, out.String())
	}
	out.Reset()
	var got map[string]string
	if err := (&App{out: &out}).skill([]string{"--json"}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["skill"] != string(want) {
		t.Errorf("--json: %v\n%s", err, out.String())
	}
	if err := (&App{out: &out}).skill([]string{"extra"}); err == nil {
		t.Error("an argument was accepted")
	}
}

func TestAddRejects(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	for _, line := range []string{
		"add",
		"add ../x --every 1h -- true",
		"add j -- true",
		"add j --every 1h --cron @daily -- true",
		"add j --every 10s -- true",
		"add j --every 1h",
		"add j --every 1h --claude hi -- true",
		"add j --every 1h --model opus -- true",
		"add j --every 1h --unrestricted -- true",
		"add j --every 1h --notify sometimes -- true",
		"add j --every 1h --cwd /nonexistent -- true",
		"add j --every 1h -- no-such-command",
		"add j --every 1h --claude hi --allow-tools ,",
		"add j --every 1h --claude hi --unrestricted --allow-tools ,",
		"add j --every 1h --claude hi --max-turns 0",
		"add j --every 1h --claude hi --max-budget-usd -1",
		"add j --every 1h --env novalue -- true",
		"add j --every 1h --env =x -- true",
		"add j --every 1h --env K=*** -- true",
		"add j --every 1h --timeout -1s -- true",
		"add j --every 1h --timeout 1500ms -- true",
		"bogus",
	} {
		if out, err := h.do(strings.Fields(line)...); err == nil {
			t.Errorf("%q was accepted: %s", line, out)
		}
	}
}

func TestPlistIsWellFormed(t *testing.T) {
	at := time.Date(2026, 12, 24, 7, 5, 0, 0, time.Local)
	for _, s := range []Schedule{{Cron: "0 9 * * 1-5"}, {EverySeconds: 1800}, {At: &at}} {
		b, err := buildPlist(&Job{Name: "j", Schedule: s}, "/a & b/launchjob", "/home/<me>", "/log")
		if err != nil {
			t.Fatal(err)
		}
		d := xml.NewDecoder(bytes.NewReader(b))
		for {
			if _, err := d.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%v\n%s", err, b)
			}
		}
		if strings.Contains(string(b), "RunAtLoad") != (s.At != nil) {
			t.Errorf("RunAtLoad is only for one-shot jobs:\n%s", b)
		}
	}
}

func TestPrune(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	for range keepRuns + 3 {
		if err := h.runner.Exec("j"); err != nil {
			t.Fatal(err)
		}
	}
	if ids, _ := h.app.store.runIDs("j"); len(ids) != keepRuns {
		t.Errorf("kept %d runs", len(ids))
	}
}

func TestTail(t *testing.T) {
	for _, c := range []struct {
		in    string
		lines int
		want  string
	}{{"a\nb\nc\n", 2, "b\nc\n"}, {"a\nb", 1, "b"}, {"a\n", 5, "a\n"}, {"a\nb\n", 0, "a\nb\n"}, {"", 3, ""}} {
		if got := tail(c.in, c.lines); got != c.want {
			t.Errorf("tail(%q, %d) = %q", c.in, c.lines, got)
		}
	}
}
