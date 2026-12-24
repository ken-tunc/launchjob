package main

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

const testMainEnv = "LAUNCHJOB_TEST_MAIN"

// TestMain lets the test binary stand in for launchjob, to see main's exit codes.
func TestMain(m *testing.M) {
	if os.Getenv(testMainEnv) != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestMainReportsErrors(t *testing.T) {
	home, coverage := t.TempDir(), t.TempDir()
	for _, c := range []struct {
		line           string
		code           int
		stdout, stderr string // the start of each; empty means no output
	}{
		{"", 2, "", "launchjob schedules"},
		{"help", 0, "launchjob schedules", ""},
		{"--help", 0, "launchjob schedules", ""},
		{"skill", 0, "---\n", ""},
		{"skill extra", 2, "", "launchjob: skill takes 0 job name(s)"},
		{"skill extra --json", 2, `{"error":"skill takes 0 job name(s)`, ""},
		{"add --help", 0, "launchjob schedules", ""}, // skipped without launchd
		{"status missing", 1, "", "launchjob: "},
		{"status missing --json", 1, `{"error":"`, ""},
	} {
		if c.line == "add --help" && runtime.GOOS != "darwin" {
			continue
		}
		cmd := exec.Command(os.Args[0], strings.Fields(c.line)...)
		// Without GOCOVERDIR, a binary built with -cover prints a warning.
		cmd.Env = append(os.Environ(), testMainEnv+"=1", "HOME="+home, "LAUNCHJOB_HOME="+home, "GOCOVERDIR="+coverage)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil && !errors.As(err, new(*exec.ExitError)) {
			t.Fatal(err)
		}
		if got := cmd.ProcessState.ExitCode(); got != c.code {
			t.Errorf("%q: exit %d, want %d", c.line, got, c.code)
		}
		for _, s := range [][2]string{{stdout.String(), c.stdout}, {stderr.String(), c.stderr}} {
			if !strings.HasPrefix(s[0], s[1]) || s[1] == "" && s[0] != "" {
				t.Errorf("%q printed %q, want %q", c.line, s[0], s[1])
			}
		}
		if strings.Contains(c.line, "--json") && !json.Valid([]byte(stdout.String())) {
			t.Errorf("%q: not JSON: %s", c.line, stdout.String())
		}
	}
}

func TestParseReadsTheJobName(t *testing.T) {
	for _, c := range []struct {
		command, line string
		name, fails   string
		json          bool
	}{
		{command: "status", line: "j", name: "j"},
		{command: "status", line: "j --json", name: "j", json: true},
		{command: "status", line: "--json j", name: "j", json: true},
		{command: "status", line: "", fails: "takes 1 job name"},
		{command: "status", line: "j k", fails: `takes 1 job name(s), got ["j" "k"]`},
		{command: "status", line: "j --bogus", fails: "bogus"},
		{command: "list", line: "--json", json: true},
		{command: "list", line: "j", fails: "takes 0 job name"},
	} {
		a := &App{}
		name, err := a.parse(newFlags(c.command), strings.Fields(c.line))
		if c.fails != "" {
			if err == nil || !strings.Contains(err.Error(), c.fails) || !errors.As(err, new(usageError)) {
				t.Errorf("%s %s: got error %v, want %q", c.command, c.line, err, c.fails)
			}
			continue
		}
		if err != nil || name != c.name || a.json != c.json {
			t.Errorf("%s %s: got %q, json %v, %v", c.command, c.line, name, a.json, err)
		}
	}
}

func TestEveryCommandKnowsHelp(t *testing.T) {
	for _, line := range []string{"add --help", "update j -h", "status -h", "list --help"} {
		if err := (&App{}).dispatch(strings.Fields(line)); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%s: %v", line, err)
		}
	}
	// Behind "--", it belongs to the command.
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true", "--help")
}

func TestUnknownCommandIsAUsageError(t *testing.T) {
	if err := (&App{}).dispatch([]string{"bogus"}); !errors.As(err, new(usageError)) {
		t.Errorf("got %v", err)
	}
}

func TestCommandsNeedAnExistingJob(t *testing.T) {
	h := newHarness(t)
	for _, command := range []string{"run", "pause", "resume", "rm", "status", "logs", "result"} {
		h.fails("missing", command, "missing")
	}
	h.fails(`no job named "missing"`, "update", "missing", "--every", "1h")
}

// If launchd keeps the job, launchjob must keep it too: a job that still runs
// but is not listed could not be stopped.
func TestChangesKeepAJobThatStaysLoaded(t *testing.T) {
	h := newHarness(t)
	h.must("add", "j", "--every", "1h", "--", "true")
	h.app.launchd = &stuckLaunchd{h.launchd}
	for _, command := range []string{"pause", "rm"} {
		h.fails("did not unload", command, "j")
		if job, err := h.app.store.loadJob("j"); err != nil || job.State != stateActive {
			t.Errorf("after %s: %+v, %v", command, job, err)
		}
	}
}
