package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// execCommand is the hidden subcommand that launchd starts.
const execCommand = "_exec"

// requestTTL limits how long an unused manual run request stays valid.
const requestTTL = time.Minute

// killGrace is how long a job may take to exit after SIGTERM.
var killGrace = 10 * time.Second

// Runner executes one job on behalf of launchd and records the outcome.
type Runner struct {
	store   *Store
	launchd Launchd
	notify  func(title, body string) error
	stop    chan os.Signal
}

func newRunner(s *Store, l Launchd, notify func(title, body string) error) *Runner {
	r := &Runner{store: s, launchd: l, notify: notify, stop: make(chan os.Signal, 1)}
	signal.Notify(r.stop, syscall.SIGTERM, syscall.SIGINT)
	return r
}

func (r *Runner) Exec(name string) error {
	job, err := r.store.loadJob(name)
	if err != nil {
		return err
	}
	if id := r.takeRequest(name); id != "" {
		interrupted, err := r.execute(job, triggerManual, id)
		// A signal can also arrive after the command ended, such as during the
		// notification. Starting now would only use up a one-shot job.
		if interrupted || len(r.stop) > 0 || !job.Schedule.due(time.Now()) {
			return err
		}
		// launchd drops a one-shot time that passes during a manual run, so
		// handle it here, even if the manual run could not be reported.
		return errors.Join(err, r.execScheduled(job))
	}
	return r.execScheduled(job)
}

func (r *Runner) execScheduled(job *Job) error {
	switch decideScheduled(job, time.Now()) {
	case scheduledRetire:
		return r.launchd.Retire(job.Name)
	case scheduledRun:
		_, err := r.execute(job, triggerSchedule, "")
		return err
	case scheduledCompleteThenRun:
		return r.completeThenRun(job)
	}
	return nil
}

// completeThenRun runs a one-shot job.
func (r *Runner) completeThenRun(job *Job) error {
	// Record completion first: a crash must not make a one-shot job run twice.
	job.State = stateCompleted
	if err := r.store.saveJob(job); err != nil {
		return err
	}
	interrupted, err := r.execute(job, triggerSchedule, "")
	if interrupted {
		return err // launchd is already unloading the job
	}
	return errors.Join(err, r.launchd.Retire(job.Name))
}

func (r *Runner) takeRequest(name string) string {
	file := r.store.requestFile(name)
	info, err := os.Stat(file)
	if err != nil {
		return ""
	}
	id, err := os.ReadFile(file)
	os.Remove(file)
	if err != nil || time.Since(info.ModTime()) > requestTTL {
		return ""
	}
	return string(id)
}

// execute runs the job once. Only bookkeeping problems are returned as errors;
// a failing job is recorded in the run.
func (r *Runner) execute(job *Job, trigger, requestID string) (interrupted bool, err error) {
	id, lock, err := r.store.createRun(job.Name)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	run := &Run{ID: id, Trigger: trigger, RequestID: requestID, Status: statusRunning, StartedAt: time.Now()}
	argv := job.Command
	if job.Claude != nil {
		run.Claude = &ClaudeRun{SessionID: newUUID()}
		argv = append([]string{job.Claude.Path}, job.Claude.args(run.Claude.SessionID)...)
	}
	if err := r.store.saveRun(job.Name, run); err != nil {
		return false, err
	}

	r.runProcess(job, run, argv)
	answer := ""
	if run.Claude != nil {
		answer = r.finishClaude(job, run)
	}
	now := time.Now()
	run.FinishedAt = &now
	run.DurationSeconds = now.Sub(run.StartedAt).Round(time.Millisecond).Seconds()
	err = errors.Join(r.store.saveRun(job.Name, run), r.store.prune(job.Name))

	ok := run.Status == statusSucceeded
	if job.Notify == notifyAlways || job.Notify == notifyFailure && !ok {
		title, body := notification(job, run, answer)
		err = errors.Join(err, r.notify(title, body))
	}
	return run.Status == statusInterrupted, err
}

func (r *Runner) runProcess(job *Job, run *Run, argv []string) {
	fail := func(err error) {
		run.Status, run.Error = statusFailed, err.Error()
	}
	dir := r.store.runDir(job.Name, run.ID)
	stdout, err := os.OpenFile(filepath.Join(dir, "stdout.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fail(err)
		return
	}
	defer stdout.Close()
	stderr, err := os.OpenFile(filepath.Join(dir, "stderr.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fail(err)
		return
	}
	defer stderr.Close()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = job.Cwd
	cmd.Env = jobEnv(job, run)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Its own process group, so a timeout also stops whatever it spawned.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		fail(err)
		return
	}
	group := -cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var timeout <-chan time.Time
	if job.TimeoutSeconds > 0 {
		timeout = time.After(time.Duration(job.TimeoutSeconds) * time.Second)
	}

	select {
	case err = <-done:
	case <-timeout:
		run.Status = statusTimedOut
		run.Error = fmt.Sprintf("stopped after the %s timeout", time.Duration(job.TimeoutSeconds)*time.Second)
		if isEmpty(stdout) && isEmpty(stderr) {
			// macOS blocks a background process that opens a protected file
			// until the user answers a dialog, which looks like a silent hang.
			run.Error += " with no output; macOS may be holding it for permission to read Documents, Desktop or Downloads"
		}
		err = terminate(group, done)
	case sig := <-r.stop:
		run.Status = statusInterrupted
		run.Error = fmt.Sprintf("the runner received %s (job changed, logout or shutdown)", sig)
		err = terminate(group, done)
	}
	// Like launchd, do not leave background children behind.
	_ = syscall.Kill(group, syscall.SIGKILL)

	code := cmd.ProcessState.ExitCode()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		code = 128 + int(ws.Signal())
	}
	run.ExitCode = &code
	if run.Status != statusRunning {
		return
	}
	if err != nil {
		fail(err)
		return
	}
	run.Status = statusSucceeded
}

func isEmpty(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Size() == 0
}

// terminate gives the whole group killGrace to exit. A shell often dies at once
// while the command it started is still cleaning up.
func terminate(group int, done <-chan error) error {
	deadline := time.Now().Add(killGrace)
	_ = syscall.Kill(group, syscall.SIGTERM)
	select {
	case err := <-done:
		for syscall.Kill(group, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		return err
	case <-time.After(killGrace):
		_ = syscall.Kill(group, syscall.SIGKILL)
		return <-done
	}
}

// finishClaude extracts the final answer and saves it as result.md.
func (r *Runner) finishClaude(job *Job, run *Run) string {
	dir := r.store.runDir(job.Name, run.ID)
	out, err := os.ReadFile(filepath.Join(dir, "stdout.log"))
	if err != nil {
		return ""
	}
	answer, err := parseClaudeOutput(out, run.Claude)
	if err == nil {
		err = writeFile(filepath.Join(dir, "result.md"), []byte(strings.TrimRight(answer, "\n")+"\n"))
	}
	// Keep the more specific reason when the process was already stopped or
	// died without printing a result.
	if err != nil && (run.Status == statusSucceeded || run.Status == statusFailed && len(out) > 0) {
		run.Status, run.Error = statusFailed, err.Error()
	}
	return answer
}

// jobEnv adds the registered variables to what launchd provides (HOME, USER,
// TMPDIR and so on).
func jobEnv(job *Job, run *Run) []string {
	env := os.Environ()
	for k, v := range job.Env {
		env = append(env, k+"="+v)
	}
	env = append(env, jobEnvName+"="+job.Name, runEnvName+"="+run.ID)
	if job.Claude != nil {
		env = append(env, agentRunEnv+"=1")
	}
	return env
}

func notification(job *Job, run *Run, answer string) (title, body string) {
	if run.Status == statusSucceeded {
		if answer == "" {
			answer = "Finished"
		}
		return "✅ " + job.Name, truncate(answer, 200)
	}
	return "❌ " + job.Name + " " + strings.ReplaceAll(run.Status, "_", " "),
		truncate(run.Error, 200) + "\nlaunchjob logs " + job.Name
}

func truncate(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// macNotify passes the text as arguments, so it is never parsed as AppleScript.
func macNotify(title, body string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript",
		"-e", "on run argv",
		"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run",
		"--", title, body).CombinedOutput()
	if err != nil {
		return fmt.Errorf("notification failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
