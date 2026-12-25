package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func parseAdd(t *testing.T, args ...string) *addOptions {
	t.Helper()
	_, o, err := (&App{}).parseAdd(args)
	if err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	return o
}

func TestParseAddDefaults(t *testing.T) {
	o := parseAdd(t, "j")
	if o.cwd != "." || o.timeout != time.Hour || o.claude.MaxTurns != defaultMaxTurns || len(o.set) != 0 || len(o.env) != 0 || o.command != nil {
		t.Errorf("got %+v", o)
	}
}

// A flag given with its default value still counts as given.
func TestParseAddKnowsWhichFlagsWereGiven(t *testing.T) {
	o := parseAdd(t, "j", "--max-turns", "50", "--model", "", "--", "cmd", "--claude", "x")
	if !maps.Equal(o.set, map[string]bool{"max-turns": true, "model": true}) || !slices.Equal(o.command, []string{"cmd", "--claude", "x"}) {
		t.Errorf("set %v, command %q", o.set, o.command)
	}
}

func TestParseAddReadsEnv(t *testing.T) {
	key := rapid.SampledFrom([]string{"A", "B", "a b", "PATH"})
	rapid.Check(t, func(t *rapid.T) {
		want := map[string]string{} // the last value wins
		args := []string{"j"}
		for range rapid.IntRange(0, 6).Draw(t, "n") {
			k, v := key.Draw(t, "key"), rapid.OneOf(rapid.String(), rapid.Just("x=y")).Draw(t, "value")
			want[k] = v
			args = append(args, "--env", k+"="+v)
		}
		if _, o, err := (&App{}).parseAdd(args); err != nil || !maps.Equal(o.env, want) {
			t.Fatalf("%q: got %+v, %v", args, o, err)
		}
	})
}

func TestRepeatedDenyToolsAddUp(t *testing.T) {
	_, o, err := (&App{}).parseAdd([]string{"j", "--deny-tools", "Edit", "--deny-tools", "Bash(git push *)"})
	if err != nil || !slices.Equal(o.claude.DenyTools, []string{"Edit", "Bash(git push *)"}) {
		t.Errorf("got %+v, %v", o, err)
	}
}

func TestParseAddRejects(t *testing.T) {
	for line, want := range map[string]string{
		"":                             "takes 1 job name",
		"-- true":                      "takes 1 job name",
		"Bad":                          "invalid job name",
		"j --env novalue":              "want KEY=VALUE",
		"j --env =x":                   "want KEY=VALUE",
		"j --timeout soon":             "timeout",
		"j --deny-tools ,":             "names no tools",
		"j --deny-tools Read,Bash(git": "is not a rule",
	} {
		if _, _, err := (&App{}).parseAdd(strings.Fields(line)); err == nil || !strings.Contains(err.Error(), want) || !errors.As(err, new(usageError)) {
			t.Errorf("%q: got %v, want %q", line, err, want)
		}
	}
}

// Each mistake has its own message, so that an agent can correct the command.
func TestJobExplainsWhatIsWrong(t *testing.T) {
	fakeClaude(t, "true")
	for _, c := range []struct {
		line, want string
		usage      bool
	}{
		{"-- true", "exactly one of --cron, --every and --at", true},
		{"--every 1h --timeout -1s -- true", "--timeout must be", true},
		{"--every 1h --timeout 1500ms -- true", "--timeout must be", true},
		{"--every 1h --cwd /nonexistent -- true", "/nonexistent does not exist", false},
		{"--every 1h --cwd /bin/sh -- true", "/bin/sh does not exist", false},
		{"--every 1h", "nothing to run", true},
		{"--every 1h -- no-such-command", `cannot run "no-such-command"`, false},
		{"--every 1h --allow-tools Read -- true", "--allow-tools only applies to --claude", true},
		{"--every 1h --unrestricted -- true", "--unrestricted only applies to --claude", true},
		{"--every 1h --deny-tools Bash -- true", "--deny-tools only applies to --claude", true},
		{"--every 1h --no-mcp -- true", "--no-mcp only applies to --claude", true},
		{"--every 1h --claude hi --deny-tools=", "--deny-tools is empty", true},
		{"--every 1h --claude hi --deny-tools Bash(caf\xe9)", "not valid UTF-8", true},
		{"--every 1h --claude hi --no-mcp --allow-tools Read,mcp__github__get_issue", "give only one of them", true},
		{"--every 1h --permission-mode dontAsk -- true", "--permission-mode only applies to --claude", true},
		{"--every 1h --claude hi --permission-mode auto", "name the tools with --allow-tools", true},
		{"--every 1h --claude hi --allow-tools Read --permission-mode bypassPermissions", "must be dontAsk or auto", true},
		{"--every 1h --claude hi --permission-mode=", "must be dontAsk or auto", true},
		{"--every 1h --max-turns 50 -- true", "--max-turns only applies to --claude", true},
		{"--every 1h --max-budget-usd 1 -- true", "--max-budget-usd only applies to --claude", true},
		{"--every 1h --model opus -- true", "--model only applies to --claude", true},
		{"--every 1h --claude hi -- true", "not both", true},
		{"--every 1h --claude=", "needs a prompt", true},
		{"--every 1h --claude hi --max-turns 0", "must be positive", true},
		{"--every 1h --claude hi --max-budget-usd -1", "must be positive", true},
		{"--every 1h --claude hi --max-budget-usd 0", "must be positive", true},
		{"--every 1h --claude hi --max-budget-usd NaN", "must be positive", true},
		{"--every 1h --claude hi --max-budget-usd inf", "must be positive", true},
		{"--every 1h -- echo caf\xe9", "not valid UTF-8", true},
		{"--every 1h --env K=\xe9 -- true", `variable "K" is not valid UTF-8`, true},
		{"--every 1h --claude caf\xe9", "not valid UTF-8", true},
		{"--every 1h --claude hi --allow-tools ,", "--allow-tools is empty", true},
		{"--every 1h --notify sometimes -- true", "--notify must be", true},
	} {
		o := parseAdd(t, append([]string{"j"}, strings.Fields(c.line)...)...)
		_, err := o.job("j", time.Now())
		if err == nil || !strings.Contains(err.Error(), c.want) || errors.As(err, new(usageError)) != c.usage {
			t.Errorf("%s: got %v, want %q (usage error: %v)", c.line, err, c.want, c.usage)
		}
	}
}

func TestAddExplainsAMissingClaude(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := parseAdd(t, "j", "--every", "1h", "--claude", "hi").job("j", time.Now()); err == nil || !strings.Contains(err.Error(), `cannot run "claude"`) {
		t.Errorf("got %v", err)
	}
}

func TestAddRefusesATemporaryBinary(t *testing.T) {
	h := newHarness(t)
	h.app.executable = "/tmp/go-build123/b001/exe/launchjob"
	h.fails("go install", "add", "j", "--every", "1h", "--", "true")
	if _, err := os.Stat(h.app.store.jobDir("j")); err == nil {
		t.Error("the job was saved")
	}
}

func TestJobSavesTheEnvironment(t *testing.T) {
	path := os.Getenv("PATH")
	t.Setenv("LANG", "ja_JP.UTF-8")
	t.Setenv("LC_ALL", "C")
	t.Setenv("SECRET", "not asked for")
	job, err := parseAdd(t, "j", "--every", "1h", "--env", "LC_ALL=", "--env", "K=v", "--", "true").job("j", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"PATH": path, "LANG": "ja_JP.UTF-8", "LC_ALL": "", "K": "v"}; !maps.Equal(job.Env, want) {
		t.Errorf("got %q, want %q", job.Env, want)
	}
}

func TestNotifyDefaultsDependOnTheKindOfJob(t *testing.T) {
	for _, c := range []struct {
		given  string
		claude bool
		want   string
	}{
		{"", false, notifyFailure},
		{"", true, notifyAlways},
		{notifyFailure, true, notifyFailure},
		{notifyAlways, false, notifyAlways},
		{notifyNever, false, notifyNever},
		{notifyNever, true, notifyNever},
	} {
		o := &addOptions{notify: c.given, set: map[string]bool{"claude": c.claude}}
		if got, err := o.notifyWhen(); err != nil || got != c.want {
			t.Errorf("--notify %q, claude %v: got %q, %v", c.given, c.claude, got, err)
		}
	}
}

func TestScheduleNeedsExactlyOneFlag(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.Local)
	at := now.Add(2 * time.Hour)
	rapid.Check(t, func(t *rapid.T) {
		set := map[string]bool{}
		for _, f := range []string{"cron", "every", "at"} {
			set[f] = rapid.Bool().Draw(t, f)
		}
		got, err := parseSchedule(set, "@daily", "90m", "+2h", now)
		var want Schedule
		switch {
		case set["cron"] && !set["every"] && !set["at"]:
			want.Cron = "@daily"
		case set["every"] && !set["cron"] && !set["at"]:
			want.EverySeconds = 90 * 60
		case set["at"] && !set["cron"] && !set["every"]:
			want.At = &at
		default:
			if err == nil {
				t.Fatalf("%v was accepted: %+v", set, got)
			}
			return
		}
		if err != nil || got.Cron != want.Cron || got.EverySeconds != want.EverySeconds ||
			(got.At == nil) != (want.At == nil) || got.At != nil && !got.At.Equal(at) {
			t.Fatalf("%v: got %+v, %v", set, got, err)
		}
	})
	for _, f := range []string{"cron", "every", "at"} {
		if _, err := parseSchedule(map[string]bool{f: true}, "", "", "", now); err == nil {
			t.Errorf("an empty --%s was accepted", f)
		}
	}
}

func TestResolveCommand(t *testing.T) {
	onPath := script(t, "tool", "true")
	t.Setenv("PATH", filepath.Dir(onPath))
	inCwd := script(t, "tool", "true")
	cwd := filepath.Dir(inCwd)
	if err := os.WriteFile(filepath.Join(cwd, "data"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"tool":    onPath,
		"./tool":  inCwd, // the job's directory, not this process's
		inCwd:     inCwd,
		"missing": "",
		"./data":  "", // not executable
	} {
		if got, err := resolveCommand(name, cwd); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, want)
		}
	}
}
