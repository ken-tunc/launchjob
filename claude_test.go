package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Jobs from before the option keep the mode that they have always had.
func TestJobsWithoutAModeUseDontAsk(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	h.must("add", "j", "--every", "1h", "--claude", "look")
	file := h.app.store.jobFile("j")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for line := range strings.Lines(string(b)) {
		if !strings.Contains(line, "permission_mode") {
			lines = append(lines, line)
		}
	}
	old := strings.Replace(strings.Join(lines, ""), `"max_turns": 50,`, `"max_turns": 50`, 1)
	if old == string(b) {
		t.Fatalf("nothing to remove:\n%s", b)
	}
	if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	h.contains(h.must("status", "j", "--json"), `"permission_mode": "dontAsk"`)
	job, err := h.app.store.loadJob("j")
	if err != nil {
		t.Fatal(err)
	}
	if args := job.Claude.args("id"); args[slices.Index(args, "--permission-mode")+1] != modeDontAsk {
		t.Errorf("got %q", args)
	}
	h.must("update", "j", "--max-turns", "5")
}

// However it is reached, by add or by updates, no job is both in auto mode and
// read-only by default.
func TestAutoAlwaysNeedsAWiderPermission(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	option := rapid.SampledFrom([]string{"--permission-mode=auto", "--permission-mode=dontAsk", "--unrestricted", "--unrestricted=false", "--allow-tools=Bash"})
	rapid.Check(t, func(t *rapid.T) {
		addJob(t, h, "j", "--every", "1h", "--claude", "look")
		auto, unrestricted, tools := false, false, false
		for _, o := range rapid.SliceOfN(option, 1, 6).Draw(t, "updates") {
			newAuto, newUnrestricted, newTools := auto, unrestricted, tools
			switch o {
			case "--permission-mode=auto":
				newAuto = true
			case "--permission-mode=dontAsk":
				newAuto = false
			case "--unrestricted":
				newUnrestricted = true
			case "--unrestricted=false":
				newUnrestricted = false
			default:
				newTools = true
			}
			_, err := h.do("update", "j", o)
			if want := !newAuto || newUnrestricted || newTools; (err == nil) != want {
				t.Fatalf("%s: got %v, want accepted: %t", o, err, want)
			}
			if err == nil {
				auto, unrestricted, tools = newAuto, newUnrestricted, newTools
			}
		}
		job, err := h.app.store.loadJob("j")
		if err != nil {
			t.Fatal(err)
		}
		if c := job.Claude; (c.PermissionMode == modeAuto) != auto || c.Unrestricted != unrestricted || (len(c.AllowTools) > 0) != tools {
			t.Fatalf("got %+v", c)
		}
	})
}

func TestAllowsEveryCommand(t *testing.T) {
	for rule, want := range map[string]bool{
		"Bash": true, "Bash()": true, "Bash(*)": true, "Bash(:*)": true, "Bash(* *)": true, "Bash( *)": true, "Monitor": true, "PowerShell(*)": true,
		"Bash(git *)": false, "Bash(* --version)": false, "Read": false, "Read(*)": false, "BashOutput": false, "mcp__x__Bash": false,
	} {
		if got := allowsEveryCommand(rule); got != want {
			t.Errorf("%s: got %t", rule, got)
		}
	}
}

// Claude Code also splits at spaces, so a rule must not hide behind another one.
func TestSpacesSeparateTools(t *testing.T) {
	c := ClaudeOptions{AllowTools: splitTools("Bash Read  Bash(git log *), Edit"), PermissionMode: modeAuto}
	if want := []string{"Bash", "Read", "Bash(git log *)", "Edit"}; !slices.Equal(c.AllowTools, want) {
		t.Errorf("split into %q", c.AllowTools)
	}
	args := c.permissionArgs()
	if got := args[slices.Index(args, "--allowedTools")+1:]; !slices.Equal(got, []string{"Read", "Bash(git log *)", "Edit"}) {
		t.Errorf("--allowedTools %q", got)
	}
}

// Without a check, Claude Code reports an error but gives an ordinary answer.
func TestUncheckedActionsAreExplained(t *testing.T) {
	for _, c := range []struct{ denial, want string }{
		{`{"tool_name":"Bash","auto_mode_unchecked":"no_check_in_session"},{"tool_name":"Edit"}`, "auto mode could not check some actions, so they were denied (stderr may say why); claude answered: done"},
		{`{"tool_name":"Bash"},{"tool_name":"Edit"}`, "claude: done"},
	} {
		var run ClaudeRun
		_, err := parseClaudeOutput([]byte(`{"subtype":"success","is_error":true,"result":"done","permission_denials":[`+c.denial+`]}`), &run)
		if err == nil || err.Error() != c.want {
			t.Errorf("got %v, want %s", err, c.want)
		}
		if !slices.Equal(run.DeniedTools, []string{"Bash", "Edit"}) {
			t.Errorf("denied %q", run.DeniedTools)
		}
	}
}
