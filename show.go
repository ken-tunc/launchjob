package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

type jobView struct {
	*Job
	Loaded       bool       `json:"loaded"`
	ScheduleText string     `json:"schedule_text"`
	NextRun      *time.Time `json:"next_run"` // null when paused, done or unknown
	LastRun      *Run       `json:"last_run"`
	Note         string     `json:"note,omitempty"`
	RecentRuns   []*Run     `json:"recent_runs,omitempty"`
}

func (a *App) view(job *Job) (*jobView, error) {
	last, err := a.store.latestRun(job.Name)
	if err != nil {
		return nil, err
	}
	shown := *job
	shown.Env = hideEnv(job.Env)
	v := &jobView{Job: &shown, Loaded: a.launchd.Loaded(job.Name), ScheduleText: job.Schedule.String(), LastRun: last}
	switch {
	case job.State != stateActive:
	case !v.Loaded:
		v.Note = "not loaded in launchd, so it will not run; `launchjob resume " + job.Name + "` reloads it"
	default:
		v.NextRun = job.Schedule.Next(time.Now())
		switch {
		case job.Schedule.Cron != "":
			v.Note = "times missed during sleep run once on wake; times missed while powered off or logged out are skipped"
		case job.Schedule.At != nil:
			v.Note = "if missed because of sleep, power-off or logout, it runs at the next wake or login"
		default:
			v.Note = "intervals that pass during sleep are skipped, and the interval restarts at login; launchd does not report the next time"
		}
	}
	return v, nil
}

// hiddenValue is shown in place of what was given with --env.
const hiddenValue = "***"

// hideEnv masks the values given with --env, which may be secrets, so that they
// do not end up in terminals or agent transcripts.
func hideEnv(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		if !slices.Contains(savedEnv, k) {
			v = hiddenValue
		}
		out[k] = v
	}
	return out
}

func formatTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04 Mon")
}

func (r *Run) summary() string {
	if r == nil {
		return "never"
	}
	s := r.Status + " " + r.StartedAt.Local().Format("2006-01-02 15:04")
	if r.ExitCode != nil && *r.ExitCode != 0 {
		s += fmt.Sprintf(" (exit %d)", *r.ExitCode)
	}
	return s
}

func (a *App) show(job *Job) error {
	v, err := a.view(job)
	if err != nil {
		return err
	}
	if v.RecentRuns, err = a.store.runs(job.Name, recentRuns); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(v)
	}
	row := func(k, format string, args ...any) {
		fmt.Fprintf(a.out, "%-9s %s\n", k+":", fmt.Sprintf(format, args...))
	}
	row("name", "%s", job.Name)
	row("state", "%s", job.State)
	row("schedule", "%s", v.ScheduleText)
	row("next", "%s", formatTime(v.NextRun))
	if v.Note != "" {
		row("note", "%s", v.Note)
	}
	if c := job.Claude; c != nil {
		tools := "read-only"
		if len(c.AllowTools) > 0 {
			tools = strings.Join(c.AllowTools, ", ")
		}
		if c.Unrestricted {
			tools = strings.Join(append([]string{"from settings files"}, c.AllowTools...), ", ")
		}
		row("claude", "%s", c.Prompt)
		row("tools", "%s", tools)
		if len(c.DenyTools) > 0 {
			row("denied", "%s", strings.Join(c.DenyTools, ", "))
		}
		if c.NoMCP {
			row("mcp", "off")
		}
		row("mode", "%s", c.PermissionMode)
		limit := fmt.Sprintf("%d turns", c.MaxTurns)
		if c.MaxBudgetUSD > 0 {
			limit += fmt.Sprintf(", $%g", c.MaxBudgetUSD)
		}
		row("limits", "%s", limit)
	} else {
		row("command", "%q", job.Command)
	}
	row("cwd", "%s", job.Cwd)
	var names []string
	for _, k := range slices.Sorted(maps.Keys(job.Env)) {
		if !slices.Contains(savedEnv, k) {
			names = append(names, k)
		}
	}
	if len(names) > 0 {
		row("env", "%s (values hidden)", strings.Join(names, ", "))
	}
	timeout := "none"
	if job.TimeoutSeconds > 0 {
		timeout = (time.Duration(job.TimeoutSeconds) * time.Second).String()
	}
	row("timeout", "%s", timeout)
	row("notify", "%s", job.Notify)
	if len(v.RecentRuns) == 0 {
		fmt.Fprintf(a.out, "\nno runs yet; `launchjob run %s` runs it now\n", job.Name)
		return nil
	}
	if v.LastRun != nil && v.LastRun.Hint != "" {
		row("hint", "%s", v.LastRun.Hint)
	}
	fmt.Fprintln(a.out)
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "RUN\tTRIGGER\tRESULT\tSECONDS\tERROR")
	for _, r := range v.RecentRuns {
		fmt.Fprintf(w, "%s\t%s\t%s\t%.0f\t%s\n", r.ID, r.Trigger, r.summary(), r.DurationSeconds,
			strings.ReplaceAll(r.Error, "\n", " "))
	}
	return w.Flush()
}

// pickRun returns the named run, or the latest one.
func (a *App) pickRun(name, id string) (*Run, error) {
	if id != "" {
		return a.store.loadRun(name, id)
	}
	r, err := a.store.latestRun(name)
	if err == nil && r == nil {
		err = fmt.Errorf("job %q has not run yet; launchd problems are logged in %s", name, a.store.runnerLog(name))
	}
	return r, err
}

// showOutput prints a run with its output. A lines value of 0 prints it all.
func (a *App) showOutput(job *Job, r *Run, lines int) error {
	var text [3]string
	for i, name := range []string{"stdout.log", "stderr.log", "result.md"} {
		b, err := os.ReadFile(filepath.Join(a.store.runDir(job.Name, r.ID), name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		text[i] = tail(string(b), lines)
	}
	if a.json {
		return a.printJSON(struct {
			*Run
			Stdout string `json:"stdout"`
			Stderr string `json:"stderr"`
			Result string `json:"result,omitempty"`
		}{r, text[0], text[1], text[2]})
	}
	fmt.Fprintf(a.out, "run %s: %s, %.1fs\n", r.ID, r.summary(), r.DurationSeconds)
	if r.Error != "" {
		fmt.Fprintf(a.out, "error: %s\n", r.Error)
	}
	if r.Hint != "" {
		fmt.Fprintf(a.out, "hint: %s\n", r.Hint)
	}
	if r.Claude != nil {
		fmt.Fprintf(a.out, "session: %s\n", r.Claude.SessionID)
		if len(r.Claude.DeniedTools) > 0 {
			fmt.Fprintf(a.out, "denied tools: %s\n", strings.Join(r.Claude.DeniedTools, ", "))
		}
	}
	section := func(title, s string) {
		if s != "" {
			fmt.Fprintf(a.out, "--- %s ---\n%s\n", title, strings.TrimSuffix(s, "\n"))
		}
	}
	if text[2] != "" {
		section("result", text[2]) // stdout is the same answer as raw JSON
	} else {
		section("stdout", text[0])
	}
	section("stderr", text[1])
	return nil
}

func tail(s string, lines int) string {
	if lines <= 0 {
		return s
	}
	end := len(strings.TrimSuffix(s, "\n"))
	for i := end - 1; i >= 0; i-- {
		if s[i] == '\n' {
			if lines--; lines == 0 {
				return s[i+1:]
			}
		}
	}
	return s
}
