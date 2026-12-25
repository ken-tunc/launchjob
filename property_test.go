package main

import (
	"bytes"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// These tests state what must hold for every input and let rapid search for a
// counterexample, which it then shrinks. spec_test.go covers how cron
// expressions are read and the job lifecycle.

// A failure prints the seed that reproduces it, so files are not needed. They
// and long shrinking would also get in the way of mutation testing.
func init() {
	for name, value := range map[string]string{"rapid.nofailfile": "true", "rapid.shrinktime": "3s"} {
		if err := flag.Set(name, value); err != nil {
			panic(err)
		}
	}
}

// plistDict reads the top-level dictionary of a plist.
func plistDict(t *rapid.T, plist []byte) map[string]any {
	d := xml.NewDecoder(bytes.NewReader(plist))
	// value reads up to the end of the element that contains it. It returns nil
	// when there is no further value.
	var value func() any
	value = func() any {
		for {
			token, err := d.Token()
			if err != nil {
				t.Fatalf("%v\n%s", err, plist)
			}
			if _, ok := token.(xml.EndElement); ok {
				return nil
			}
			start, ok := token.(xml.StartElement)
			if !ok {
				continue
			}
			switch start.Name.Local {
			case "plist":
				return value()
			case "dict":
				dict := map[string]any{}
				for k := value(); k != nil; k = value() {
					dict[k.(string)] = value()
				}
				return dict
			case "array":
				list := []any{}
				for v := value(); v != nil; v = value() {
					list = append(list, v)
				}
				return list
			}
			var text string
			if err := d.DecodeElement(&text, &start); err != nil {
				t.Fatalf("%v\n%s", err, plist)
			}
			switch start.Name.Local {
			case "true":
				return true
			case "integer":
				n, err := strconv.Atoi(text)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			return text
		}
	}
	dict, ok := value().(map[string]any)
	if !ok {
		t.Fatalf("not a dictionary:\n%s", plist)
	}
	for {
		if _, err := d.Token(); err == io.EOF {
			return dict
		} else if err != nil {
			t.Fatalf("%v\n%s", err, plist)
		}
	}
}

// firstFire walks the clock from now to the first minute that matches one of the
// StartCalendarInterval entries.
func firstFire(t *rapid.T, plist map[string]any, now time.Time) time.Time {
	entries := plist["StartCalendarInterval"].([]any)
	matches := func(at time.Time, keys ...string) bool {
		clock := map[string]int{"Month": int(at.Month()), "Day": at.Day(), "Weekday": int(at.Weekday()), "Hour": at.Hour(), "Minute": at.Minute()}
		return slices.ContainsFunc(entries, func(e any) bool {
			for _, k := range keys {
				if want, ok := e.(map[string]any)[k]; ok && want != clock[k] {
					return false
				}
			}
			return true
		})
	}
	at := now.Truncate(time.Minute).Add(time.Minute)
	for end := now.AddDate(9, 0, 0); at.Before(end); {
		_, change := at.ZoneBounds()
		if steady := change.IsZero() || change.Sub(at) > 48*time.Hour; steady && !matches(at, "Month", "Day", "Weekday") {
			y, m, d := at.Date()
			at = time.Date(y, m, d+1, 0, 0, 0, 0, at.Location())
			continue
		}
		if matches(at, "Month", "Day", "Weekday", "Hour", "Minute") {
			return at
		}
		at = at.Add(time.Minute)
	}
	t.Fatalf("never fires after %s: %v", now, entries)
	return at
}

// zones differ in when clocks change (at midnight in the last two) and by how
// much (30 minutes in Lord Howe).
var zones = []string{"UTC", "Asia/Tokyo", "America/New_York", "Europe/Berlin", "Australia/Lord_Howe", "America/Havana", "Asia/Beirut"}

func drawNow(t *rapid.T) time.Time {
	loc, err := time.LoadLocation(rapid.SampledFrom(zones).Draw(t, "zone"))
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	now := time.Unix(from+rapid.Int64Range(0, 5*365*24*3600).Draw(t, "now"), 0).In(loc)
	// Most of the trouble is around the moment clocks change.
	if _, change := now.ZoneBounds(); !change.IsZero() && rapid.Bool().Draw(t, "near a clock change") {
		return change.Add(time.Duration(rapid.IntRange(-30*3600, 3*3600).Draw(t, "from change")) * time.Second)
	}
	return now
}

func drawCron(t *rapid.T) string {
	fields := make([]string, 5)
	for i, f := range cronFields {
		value := rapid.IntRange(f.min, f.max)
		if f.name == "hour" {
			value = rapid.OneOf(value, rapid.IntRange(1, 3)) // when clocks change
		}
		fields[i] = rapid.OneOf(
			rapid.Just("*"),
			rapid.Map(value, strconv.Itoa),
			rapid.Map(rapid.SliceOfN(value, 2, 3), func(v []int) string {
				slices.Sort(v)
				return fmt.Sprintf("%d-%d,%d", v[0], v[1], v[len(v)-1])
			}),
			rapid.Map(rapid.IntRange(2, 6), func(n int) string { return fmt.Sprintf("*/%d", n) }),
		).Draw(t, f.name)
	}
	return strings.Join(fields, " ")
}

func TestNextRunIsWhenLaunchdFires(t *testing.T) {
	expr := rapid.Custom(drawCron).Filter(func(s string) bool { _, err := parseCron(s); return err == nil })
	rapid.Check(t, func(t *rapid.T) {
		s, now := Schedule{Cron: expr.Draw(t, "cron")}, drawNow(t)
		plist, err := buildPlist(&Job{Name: "j", Schedule: s}, "launchjob", "/", "/log")
		if err != nil {
			t.Fatal(err)
		}
		got := s.Next(now)
		if got == nil {
			t.Fatal("no next run")
		}
		if want := firstFire(t, plistDict(t, plist), now); !got.Equal(want) {
			t.Fatalf("got %s, want %s", got, want)
		}
	})
}

// launchd's calendar has no year, so --at must be refused when an earlier day
// would match too.
func TestAtFiresFirstAtTheRequestedTime(t *testing.T) {
	old := time.Local
	defer func() { time.Local = old }()
	rapid.Check(t, func(t *rapid.T) {
		now := drawNow(t)
		time.Local = now.Location()
		ahead := time.Duration(rapid.Int64Range(-2*24*3600, 400*24*3600).Draw(t, "ahead")) * time.Second
		wanted := now.Add(ahead)
		text := map[string]string{
			"relative": "+" + ahead.String(),
			"RFC 3339": wanted.Format(time.RFC3339),
			"UTC":      wanted.UTC().Format(time.RFC3339),
		}[rapid.SampledFrom([]string{"relative", "RFC 3339", "UTC"}).Draw(t, "form")]

		got, err := parseAt(text, now)
		if err != nil {
			if ahead > 0 && ahead < 363*24*time.Hour { // rounding up to a minute can cross the one-year limit
				t.Fatalf("%q was refused: %v", text, err)
			}
			return
		}
		if late := got.Sub(wanted); got.Second() != 0 || late < 0 || late >= time.Minute || !got.After(now) {
			t.Fatalf("%q at %s gave %s, want %s rounded up to a minute", text, now, got, wanted)
		}
		plist, err := buildPlist(&Job{Name: "j", Schedule: Schedule{At: &got}}, "launchjob", "/", "/log")
		if err != nil {
			t.Fatal(err)
		}
		// When clocks are set back, launchd cannot tell the two passes apart.
		wall := func(t time.Time) string { return t.Format("2006-01-02 15:04") }
		if first := firstFire(t, plistDict(t, plist), now); wall(first) != wall(got) {
			t.Fatalf("%q at %s fires at %s, want %s", text, now, first, got)
		}
	})
}

func TestAtReadsLocalTimes(t *testing.T) {
	old := time.Local
	defer func() { time.Local = old }()
	time.Local = time.UTC // no skipped or repeated times
	rapid.Check(t, func(t *rapid.T) {
		now := drawNow(t).UTC()
		wanted := now.Truncate(time.Minute).Add(time.Duration(rapid.IntRange(1, 24*60).Draw(t, "minutes ahead")) * time.Minute)
		for _, layout := range []string{"15:04", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
			if got, err := parseAt(wanted.Format(layout), now); err != nil || !got.Equal(wanted) {
				t.Fatalf("%q at %s gave %s, %v", wanted.Format(layout), now, got, err)
			}
		}
	})
}

func TestEveryAcceptsWholeSecondsFromOneMinute(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		d := time.Duration(rapid.Int64Range(-100, 200_000).Draw(t, "ms")) * time.Millisecond * time.Duration(rapid.SampledFrom([]int{1, 1000}).Draw(t, "unit"))
		got, err := parseEvery(d.String())
		if ok := d >= time.Minute && d%time.Second == 0; ok != (err == nil) {
			t.Fatalf("%s: %v", d, err)
		} else if ok && (time.Duration(got)*time.Second != d || Schedule{EverySeconds: got}.String() != "every "+d.String()) {
			t.Fatalf("%s became %d seconds", d, got)
		}
	})
}

// printable holds the characters that XML can carry, including those it escapes.
var printable = rapid.StringOfN(rapid.OneOf(rapid.SampledFrom([]rune(`<>&"' ]`)), rapid.RuneFrom(nil, unicode.PrintRanges...)), 1, 20, -1)

func TestPlistCarriesTheJob(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[a-z0-9][a-z0-9_-]{0,63}`).Draw(t, "name")
		if err := checkName(name); err != nil {
			t.Fatal(err)
		}
		exe, root, log := printable.Draw(t, "executable"), printable.Draw(t, "root"), printable.Draw(t, "log")
		every := rapid.IntRange(60, 1_000_000).Draw(t, "every")
		plist, err := buildPlist(&Job{Name: name, Schedule: Schedule{EverySeconds: every}}, exe, root, log)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"Label":                labelPrefix + name,
			"ProgramArguments":     []any{exe, execCommand, name},
			"EnvironmentVariables": map[string]any{"LAUNCHJOB_HOME": root},
			"StandardOutPath":      log,
			"StandardErrorPath":    log,
			"ExitTimeOut":          exitTimeOut,
			"StartInterval":        every,
		}
		if got := plistDict(t, plist); !reflect.DeepEqual(got, want) {
			t.Fatalf("got  %v\nwant %v", got, want)
		}
	})
}

// addJob registers a job through the CLI and returns it as stored.
func addJob(t *rapid.T, h *harness, args ...string) *Job {
	if out, err := h.do(append([]string{"add"}, args...)...); err != nil {
		t.Fatalf("add %q: %v\n%s", args, err, out)
	}
	job, err := h.app.store.loadJob("j")
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func TestAddKeepsTheCommandAsGiven(t *testing.T) {
	h := newHarness(t)
	// Arguments that look like launchjob's own flags belong to the command.
	arg := rapid.OneOf(rapid.String(), rapid.SampledFrom([]string{"--", "--json", "--every", "-h", "--claude", ""}))
	rapid.Check(t, func(t *rapid.T) {
		args := rapid.SliceOf(arg).Draw(t, "args")
		job := addJob(t, h, append([]string{"j", "--every", "1h", "--", "true"}, args...)...)
		if got := job.Command[1:]; !slices.Equal(got, args) || !filepath.IsAbs(job.Command[0]) {
			t.Fatalf("got %q, want %q", job.Command, args)
		}
	})
}

// job.json must give the runner exactly what add accepted, or add must refuse it.
func TestAcceptedJobsSurviveSaving(t *testing.T) {
	fakeClaude(t, "true")
	store := &Store{t.TempDir()}
	rapid.Check(t, func(t *rapid.T) {
		// Usually valid, and otherwise with a byte that no UTF-8 text contains.
		text := rapid.Custom(func(t *rapid.T) string {
			s := rapid.String().Draw(t, "text")
			if rapid.IntRange(0, 9).Draw(t, "broken") == 9 {
				s += "\xff"
			}
			return s
		})
		texts := []string{text.Draw(t, "env")}
		args := []string{"j", "--every", "1h", "--env", "K=" + texts[0]}
		if rapid.Bool().Draw(t, "claude") {
			prompt, model, tool := text.Draw(t, "prompt"), text.Draw(t, "model"), rapid.SampledFrom([]string{"Read", "Bash(echo \xff)"}).Draw(t, "tool")
			texts = append(texts, prompt, model, tool)
			args = append(args, "--claude", "x"+prompt, "--model="+model, "--allow-tools", tool) // a separate "--" would end the flags
		} else {
			command := rapid.SliceOfN(text, 0, 3).Draw(t, "arguments")
			texts = append(texts, command...)
			args = append(append(args, "--", "true"), command...)
		}
		valid := !slices.ContainsFunc(texts, func(s string) bool { return !utf8.ValidString(s) })
		name, o, err := (&App{}).parseAdd(args)
		if err != nil {
			t.Fatal(err)
		}
		job, err := o.job(name, time.Now().Round(0)) // JSON has no monotonic clock
		if (err == nil) != valid {
			t.Fatalf("valid text: %t, got %v", valid, err)
		}
		if err != nil {
			return
		}
		if err := store.saveJob(job); err != nil {
			t.Fatal(err)
		}
		saved, err := store.loadJob(name)
		if err != nil {
			t.Fatal(err)
		}
		if !saved.CreatedAt.Equal(job.CreatedAt) {
			t.Fatalf("created at %s, want %s", saved.CreatedAt, job.CreatedAt)
		}
		saved.CreatedAt = job.CreatedAt // the time zone may be written differently
		if !reflect.DeepEqual(saved, job) {
			t.Fatalf("got %+v\nwant %+v", saved, job)
		}
	})
}

func TestAddReadsFlagsInAnyOrder(t *testing.T) {
	h := newHarness(t)
	fakeClaude(t, "true")
	cwd := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		every := rapid.IntRange(60, 1_000_000).Draw(t, "every")
		timeout := rapid.IntRange(0, 100_000).Draw(t, "timeout")
		turns := rapid.IntRange(1, 1000).Draw(t, "turns")
		budget := float64(rapid.IntRange(1, 10_000).Draw(t, "cents")) / 100
		unrestricted := rapid.Bool().Draw(t, "unrestricted")
		noMCP := rapid.Bool().Draw(t, "no MCP")
		mode := rapid.SampledFrom([]string{modeDontAsk, modeAuto}).Draw(t, "mode")
		value, prompt := rapid.String().Draw(t, "env"), "-p"+printable.Draw(t, "prompt")
		want := Job{Name: "j", State: stateActive, Schedule: Schedule{EverySeconds: every}, Cwd: cwd,
			TimeoutSeconds: timeout, Notify: notifyFailure,
			Claude: &ClaudeOptions{Prompt: prompt, AllowTools: []string{"Read"}, DenyTools: []string{"Edit", "Bash(a, b)"}, Unrestricted: unrestricted, NoMCP: noMCP, PermissionMode: mode, MaxTurns: turns, MaxBudgetUSD: budget, Model: "opus"}}
		words := rapid.Permutation([][]string{
			{"j"},
			{"--every", fmt.Sprintf("%ds", every)},
			{"--timeout", fmt.Sprintf("%ds", timeout)},
			{"--cwd", cwd},
			{"--env", "K=" + value},
			{"--notify", notifyFailure},
			{"--claude", prompt},
			{"--allow-tools", "Read"},
			{"--deny-tools", "Edit,Bash(a, b)"},
			{fmt.Sprintf("--unrestricted=%v", unrestricted)},
			{fmt.Sprintf("--no-mcp=%v", noMCP)},
			{"--permission-mode", mode},
			{"--max-turns", strconv.Itoa(turns)},
			{"--max-budget-usd", fmt.Sprint(budget)},
			{"--model=opus"},
		}).Draw(t, "words")

		got := addJob(t, h, slices.Concat(words...)...)
		if got.Env["K"] != value {
			t.Fatalf("env %q, want %q", got.Env["K"], value)
		}
		want.Env, want.CreatedAt, want.Claude.Path = got.Env, got.CreatedAt, got.Claude.Path
		if !reflect.DeepEqual(*got, want) {
			t.Fatalf("got  %+v %+v\nwant %+v %+v", got, got.Claude, want, want.Claude)
		}
	})
}

// An agent gets the tools it was allowed and nothing else, whatever the prompt.
// An unrestricted one also gets what the settings files allow. Deny rules always
// reach Claude Code unchanged.
func TestClaudeArgsGrantOnlyWhatWasAllowed(t *testing.T) {
	names := []string{"Read", "Edit", "Bash", "WebFetch", "mcp__github__get_issue"}
	rule := rapid.Custom(func(t *rapid.T) string {
		tool := rapid.SampledFrom(names).Draw(t, "tool")
		return tool + rapid.SampledFrom([]string{"", "(git commit *)", "(a, b)", "(f(x), y)", "(*)", "(:*)"}).Draw(t, "rule")
	})
	flag := func(args []string, name string) (string, bool) {
		i := slices.Index(args, name)
		if i < 0 {
			return "", false
		}
		return args[i+1], true
	}
	rapid.Check(t, func(t *rapid.T) {
		rules := rapid.SliceOf(rule).Draw(t, "rules")
		separator := rapid.SampledFrom([]string{",", ", ", " ,, ", " "}).Draw(t, "separator")
		c := ClaudeOptions{AllowTools: splitTools(strings.Join(rules, separator)), Prompt: rapid.String().Draw(t, "prompt"),
			MaxTurns: rapid.IntRange(1, 1000).Draw(t, "turns"), MaxBudgetUSD: float64(rapid.IntRange(0, 500).Draw(t, "cents")) / 100,
			Model: rapid.SampledFrom([]string{"", "opus"}).Draw(t, "model"), Unrestricted: rapid.Bool().Draw(t, "unrestricted"),
			PermissionMode: rapid.SampledFrom([]string{modeDontAsk, modeAuto}).Draw(t, "mode"), NoMCP: rapid.Bool().Draw(t, "no MCP")}
		denied := rapid.SliceOf(rule.Filter(func(r string) bool {
			// Claude Code would split the first, and ignore patterns such as "(a, b)" for MCP tools.
			return !strings.Contains(r, "(f(x), y)") && (!isMCP(r) || !strings.Contains(r, "(") || strings.HasSuffix(r, "(*)"))
		})).Draw(t, "denied")
		var err error
		if c.DenyTools, err = parseDenyTools(strings.Join(denied, separator)); err != nil {
			t.Fatal(err)
		}
		if err := c.check(); err != nil {
			// Options that contradict each other never reach Claude Code.
			mcp := slices.ContainsFunc(rules, func(r string) bool { return strings.HasPrefix(r, "mcp__") })
			if !(c.NoMCP && mcp) && !(c.PermissionMode == modeAuto && !c.Unrestricted && len(rules) == 0) {
				t.Fatalf("%+v: %v", c, err)
			}
			return
		}
		if !slices.Equal(c.AllowTools, rules) {
			t.Fatalf("split into %q", c.AllowTools)
		}
		all := c.args("id")
		end := len(all) - 2
		if all[end] != "--" || all[end+1] != c.Prompt {
			t.Fatalf("the prompt is not last: %q", all)
		}
		args := all[:end]
		var allowed []string
		if i := slices.Index(args, "--allowedTools"); i >= 0 {
			allowed = args[i+1:]
		}
		var gotDenied []string
		if i := slices.Index(args, "--disallowedTools"); i >= 0 {
			for _, arg := range args[i+1:] {
				if strings.HasPrefix(arg, "--") {
					break
				}
				gotDenied = append(gotDenied, arg)
			}
		}
		if !slices.Equal(gotDenied, denied) || slices.Contains(args, "--disallowedTools") != (len(denied) > 0) {
			t.Fatalf("denied %q, want %q", gotDenied, denied)
		}
		if mode, _ := flag(args, "--permission-mode"); mode != c.PermissionMode {
			t.Fatalf("--permission-mode %q", mode)
		}
		if prompts, _ := flag(args, "--permission-prompts"); prompts != "none" {
			t.Fatalf("--permission-prompts %q", prompts)
		}
		if slices.Contains(args, "--restricted") == c.Unrestricted {
			t.Fatalf("unrestricted: %v, but got %q", c.Unrestricted, args)
		}

		// Auto mode checks every command, so none may be approved as a whole.
		wantRules := rules
		if c.PermissionMode == modeAuto {
			wantRules = nil
			for _, r := range rules {
				if r != "Bash" && r != "Bash(*)" && r != "Bash(:*)" {
					wantRules = append(wantRules, r)
				}
			}
		}
		wantAllowed, wantTools, mcp := wantRules, map[string]bool{}, false
		if len(rules) == 0 {
			wantAllowed, wantTools = []string{"Read", "Glob", "Grep"}, map[string]bool{"Read": true, "Glob": true, "Grep": true, "Bash": true}
		}
		for _, r := range rules {
			if tool, _, _ := strings.Cut(r, "("); strings.HasPrefix(tool, "mcp__") {
				mcp = true
			} else {
				wantTools[tool] = true
			}
		}
		tools, limitsTools := flag(args, "--tools")
		gotTools := map[string]bool{}
		for _, tool := range strings.Split(tools, ",") {
			if tool != "" {
				gotTools[tool] = true
			}
		}
		strictMCP := slices.Contains(args, "--strict-mcp-config")
		if c.Unrestricted {
			if !slices.Equal(allowed, wantRules) || limitsTools || strictMCP != c.NoMCP {
				t.Fatalf("the settings files are overridden: %q", args)
			}
		} else if !slices.Equal(allowed, wantAllowed) || !maps.Equal(gotTools, wantTools) {
			t.Fatalf("allowed %q, tools %q", allowed, tools)
		} else if strictMCP == mcp {
			t.Fatalf("MCP allowed: %v, but got %q", mcp, args)
		}
		if turns, _ := flag(args, "--max-turns"); turns != strconv.Itoa(c.MaxTurns) {
			t.Fatalf("--max-turns %q", turns)
		}
		budget, limited := flag(args, "--max-budget-usd")
		if got, _ := strconv.ParseFloat(budget, 64); got != c.MaxBudgetUSD || limited != (c.MaxBudgetUSD > 0) {
			t.Fatalf("--max-budget-usd %q, want %v", budget, c.MaxBudgetUSD)
		}
		if model, given := flag(args, "--model"); model != c.Model || given != (c.Model != "") {
			t.Fatalf("--model %q, want %q", model, c.Model)
		}
	})
}

// A job must not be able to hide that it is an agent run, or which job it is.
func TestJobEnvCannotOverrideMarkers(t *testing.T) {
	key := rapid.SampledFrom([]string{agentRunEnv, "LAUNCHJOB_JOB", "LAUNCHJOB_RUN_ID", "PATH", "OTHER"})
	rapid.Check(t, func(t *rapid.T) {
		job := &Job{Name: "j", Claude: &ClaudeOptions{}, Env: rapid.MapOf(key, printable).Draw(t, "env")}
		got := map[string]string{}
		for _, kv := range jobEnv(job, &Run{ID: "r"}) { // the last one wins, as in os/exec
			k, v, _ := strings.Cut(kv, "=")
			got[k] = v
		}
		want := maps.Clone(job.Env)
		if want == nil {
			want = map[string]string{}
		}
		want[agentRunEnv], want["LAUNCHJOB_JOB"], want["LAUNCHJOB_RUN_ID"] = "1", "j", "r"
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s=%q, want %q", k, got[k], v)
			}
		}
	})
}

func TestTailKeepsTheLastLines(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.StringOf(rapid.SampledFrom([]rune("a\n"))).Draw(t, "text")
		n := rapid.IntRange(0, 10).Draw(t, "lines")
		lines := strings.SplitAfter(s, "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if n > 0 && len(lines) > n {
			lines = lines[len(lines)-n:]
		}
		if got, want := tail(s, n), strings.Join(lines, ""); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestTruncateLimitsLength(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s, n := rapid.String().Draw(t, "text"), rapid.IntRange(0, 10).Draw(t, "limit")
		whole := strings.TrimSpace(s)
		got := truncate(s, n)
		if utf8.RuneCountInString(whole) <= n {
			if got != whole {
				t.Fatalf("got %q, want all of %q", got, whole)
			}
			return
		}
		cut, ok := strings.CutSuffix(got, "…")
		if !ok || utf8.RuneCountInString(cut) != n || !strings.HasPrefix(whole, cut) {
			t.Fatalf("got %q", got)
		}
	})
}

func TestUUIDs(t *testing.T) {
	v4 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	var varies [2]map[byte]bool
	for i := range varies {
		varies[i] = map[byte]bool{}
	}
	for range 1000 {
		id := newUUID()
		if !v4.MatchString(id) || seen[id] {
			t.Fatalf("bad or repeated UUID %s", id)
		}
		seen[id] = true
		varies[0][id[15]], varies[1][id[19]] = true, true // next to the fixed bits
	}
	if len(varies[0]) != 16 || len(varies[1]) != 4 {
		t.Errorf("random bits are fixed: %v", varies)
	}
}

func TestShellQuoteMakesOneWord(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Paths cannot contain NUL.
		want := strings.ReplaceAll(rapid.OneOf(rapid.String(), rapid.StringMatching(`[ '"\\$*;&|~\n-]*`)).Draw(t, "text"), "\x00", "")
		out, err := exec.Command("/bin/sh", "-c", "printf '[%s]' "+shellQuote(want)).Output()
		if got := string(out); err != nil || got != "["+want+"]" {
			t.Fatalf("got %q, want %q: %v", got, want, err)
		}
	})
}

// latestRun and prune take the order of run IDs for the order of the runs.
func TestNewRunsSortLast(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp(root, "")
		if err != nil {
			t.Fatal(err)
		}
		store := &Store{dir}
		started := time.Now().UTC().Truncate(time.Millisecond)
		// The clock may have been ahead or behind when these runs started.
		names := []string{}
		future := false
		for _, ms := range rapid.SliceOfN(rapid.Int64Range(-1e10, 1e10), 0, 5).Draw(t, "earlier runs") {
			names = append(names, started.Add(time.Duration(ms)*time.Millisecond).Format(runIDFormat))
			future = future || ms >= 0
		}
		if rapid.Bool().Draw(t, "opened in Finder") {
			names = append(names, ".DS_Store")
		}
		for _, name := range names {
			if err := os.MkdirAll(store.runDir("j", name), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for range 3 {
			id, lock, err := store.createRun("j")
			if err != nil {
				t.Fatal(err)
			}
			lock.Close()
			if len(names) > 0 && id <= slices.Max(names) {
				t.Fatalf("%s does not sort after %q", id, names)
			}
			names = append(names, id)
			at, err := time.Parse(runIDFormat, id)
			if err != nil || at.Before(started) || !future && at.After(time.Now().Add(time.Second)) {
				t.Fatalf("%s was started at %s (%v)", id, started, err)
			}
		}
	})
}
