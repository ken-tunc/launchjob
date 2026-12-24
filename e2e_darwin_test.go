package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestE2E drives the built binary against the real launchd. It registers jobs
// named e2e-* in ~/Library/LaunchAgents and removes them afterwards.
func TestE2E(t *testing.T) {
	if os.Getenv("LAUNCHJOB_E2E") == "" {
		t.Skip("set LAUNCHJOB_E2E=1 to test against the real launchd")
	}
	dir := t.TempDir()
	t.Setenv("LAUNCHJOB_HOME", filepath.Join(dir, "home"))
	// Homebrew keeps each version in its own directory and links to the current one.
	bin := filepath.Join(dir, "launchjob")
	version := func(v string) string { return filepath.Join(dir, "Cellar", v, "launchjob") }
	if err := os.Symlink(version("1"), bin); err != nil {
		t.Fatal(err)
	}
	build := []string{"build", "-o", version("1")}
	// "go test -cover" sets GOCOVERDIR to a temporary directory of its own, so
	// this has another name. launchd needs GOCOVERDIR too, or the runner logs a
	// warning.
	if coverDir := os.Getenv("LAUNCHJOB_COVERDIR"); coverDir != "" {
		t.Setenv("GOCOVERDIR", coverDir)
		build = append(build, "-covermode=atomic")
	}
	if out, err := exec.Command("go", append(build, ".")...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Jobs run in the current directory by default. If the checkout is in Documents,
	// macOS would make them wait for a permission dialog.
	t.Chdir(dir)
	do := func(args ...string) (string, int) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		out, _ := cmd.CombinedOutput()
		t.Logf("launchjob %q: exit %d\n%s", args, cmd.ProcessState.ExitCode(), out)
		return string(out), cmd.ProcessState.ExitCode()
	}
	expect := func(code int, text string, args ...string) {
		t.Helper()
		if out, got := do(args...); got != code || !strings.Contains(out, text) {
			t.Errorf("%q: exit %d, want exit %d and %q", args, got, code, text)
		}
	}
	add := func(name string, args ...string) {
		t.Helper()
		t.Cleanup(func() { _ = exec.Command(bin, "rm", name).Run() })
		if out, code := do(append([]string{"add", name}, args...)...); code != 0 {
			t.Fatalf("add failed: %s", out)
		}
	}

	add("e2e-script", "--cron", "0 9 * * 1-5", "--cwd", dir, "--env", "WHO=world", "--notify", "always",
		"--", "sh", "-c", `echo "hi $WHO from $USER"; echo "$PATH"`)
	expect(0, "hi world from "+os.Getenv("USER"), "run", "e2e-script")
	// The previous runner may still be sending its notification.
	expect(0, "hi world", "run", "e2e-script")
	expect(0, os.Getenv("PATH"), "logs", "e2e-script")
	expect(0, `"loaded": true`, "list", "--json")
	if log, err := os.ReadFile(filepath.Join(dir, "home", "jobs", "e2e-script", "runner.log")); err != nil || len(log) > 0 {
		t.Errorf("runner log: %v\n%s", err, log)
	}
	expect(0, "paused", "pause", "e2e-script")
	expect(1, "not loaded", "run", "e2e-script")
	expect(0, "active", "resume", "e2e-script")
	expect(0, "hi world", "run", "e2e-script")

	// Jobs survive an upgrade that deletes the version they were added with.
	if err := os.Rename(filepath.Dir(version("1")), filepath.Dir(version("2"))); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(bin), os.Symlink(version("2"), bin)); err != nil {
		t.Fatal(err)
	}
	expect(0, "hi world", "run", "e2e-script")

	// Updating keeps what is not named, and a job can resume another one.
	expect(0, "cron 30 6 * * *", "update", "e2e-script", "--cron", "30 6 * * *")
	expect(0, "hi world", "run", "e2e-script")
	expect(0, "paused", "pause", "e2e-script")
	expect(0, "paused", "update", "e2e-script", "--timeout", "5m")
	add("e2e-resume", "--at", "+1h", "--notify", "never", "--", bin, "resume", "e2e-script")
	expect(0, "active", "run", "e2e-resume")
	expect(0, "hi world", "run", "e2e-script")

	// Replacing a running job stops it and records why.
	add("e2e-replace", "--every", "1h", "--notify", "never", "--", "sleep", "300")
	expect(0, "running", "run", "e2e-replace", "--no-wait")
	add("e2e-replace", "--every", "1h", "--notify", "never", "--", "sh", "-c", "exit 7")
	expect(0, "interrupted", "status", "e2e-replace")
	expect(7, "exit 7", "run", "e2e-replace")

	// A command that is killed while launchd stops the job leaves an unload behind. It
	// must not take the job away after `resume` has said that the job is active.
	add("e2e-cut", "--every", "1h", "--notify", "never", "--", "sh", "-c", `trap "" TERM; while :; do sleep 1; done`)
	expect(0, "running", "run", "e2e-cut", "--no-wait")
	pause := exec.Command(bin, "pause", "e2e-cut")
	if err := pause.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // the runner gives the job killGrace to exit
	if err := pause.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := pause.Wait(); err == nil {
		t.Error("pause ended before it was killed")
	}
	expect(0, `"loaded": false`, "status", "e2e-cut", "--json")
	expect(0, "active", "resume", "e2e-cut")
	time.Sleep(killGrace + 2*time.Second) // by now the unload would have ended
	expect(0, `"loaded": true`, "status", "e2e-cut", "--json")

	// Commands that change the same job at once leave it paused and unloaded, or
	// active and loaded.
	add("e2e-both", "--every", "1h", "--notify", "never", "--", "true")
	for range 5 {
		var wg sync.WaitGroup
		for _, args := range [][]string{
			{"pause", "e2e-both"},
			{"add", "e2e-both", "--every", "1h", "--notify", "never", "--", "true"},
		} {
			wg.Go(func() {
				if out, err := exec.Command(bin, args...).CombinedOutput(); err != nil {
					t.Errorf("%q: %v\n%s", args, err, out)
				}
			})
		}
		wg.Wait()
		out, _ := do("status", "e2e-both", "--json")
		var v jobView
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatal(err)
		}
		if v.Loaded != (v.State == stateActive) {
			t.Errorf("state %s, loaded %t", v.State, v.Loaded)
		}
	}

	add("e2e-timeout", "--every", "1h", "--timeout", "1s", "--notify", "never", "--", "sleep", "300")
	expect(exitTimeout, "timed_out", "run", "e2e-timeout")

	// Both schedule kinds fire on their own.
	add("e2e-once", "--at", "+5s", "--notify", "never", "--", "echo", "fired")
	add("e2e-every", "--every", "1m", "--notify", "never", "--", "echo", "tick")
	for _, name := range []string{"e2e-once", "e2e-every"} {
		deadline := time.Now().Add(3 * time.Minute)
		for {
			out, err := exec.Command(bin, "status", name, "--json").Output()
			if err != nil {
				t.Fatal(err)
			}
			var v jobView
			if err := json.Unmarshal(out, &v); err != nil {
				t.Fatal(err)
			}
			done := v.LastRun != nil && v.LastRun.Status == statusSucceeded && v.LastRun.Trigger == triggerSchedule
			if done && (name != "e2e-once" || v.State == stateCompleted && !v.Loaded) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s did not fire: %s", name, out)
			}
			time.Sleep(time.Second)
		}
	}
	expect(0, "fired", "logs", "e2e-once")
	expect(0, "removed", "rm", "e2e-script")
	if left, _ := filepath.Glob(os.Getenv("HOME") + "/Library/LaunchAgents/com.launchjob.e2e-script*"); len(left) > 0 {
		t.Errorf("left behind: %q", left)
	}
}
