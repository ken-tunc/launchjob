package main

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// configDirEnv moves Claude Code's settings away from ~/.claude.
const configDirEnv = "CLAUDE_CONFIG_DIR"

// savedEnv lists the variables that add copies from its own environment.
var savedEnv = []string{"PATH", "LANG", "LC_ALL"}

// addOptions is the command line of add.
type addOptions struct {
	set             map[string]bool // names of the flags that were given
	cron, every, at string
	cwd             string
	env             map[string]string
	timeout         time.Duration
	notify          string
	claude          ClaudeOptions
	command         []string // what follows "--"
}

func (a *App) add(args []string) error {
	name, o, err := a.parseAdd(args)
	if err != nil {
		return err
	}
	job, err := o.job(name, time.Now())
	if err != nil {
		return err
	}
	if err := a.checkPermanent(); err != nil {
		return err
	}
	unlock, err := a.store.lockJob(name)
	if err != nil {
		return err
	}
	defer unlock()
	return a.register(job)
}

// checkPermanent refuses to register a binary that `go run` deletes afterwards.
func (a *App) checkPermanent() error {
	if strings.Contains(a.executable, "/go-build") {
		return errors.New("launchd needs a permanent launchjob binary; use `go install` instead of `go run`")
	}
	return nil
}

func (a *App) parseAdd(args []string) (string, *addOptions, error) {
	return a.parseOptions("add", args)
}

// parseOptions reads the command line of add or update.
func (a *App) parseOptions(command string, args []string) (string, *addOptions, error) {
	o := &addOptions{set: map[string]bool{}, env: map[string]string{}}
	if i := slices.Index(args, "--"); i >= 0 {
		args, o.command = args[:i], args[i+1:]
	}
	fs := newFlags(command)
	fs.StringVar(&o.cron, "cron", "", "")
	fs.StringVar(&o.every, "every", "", "")
	fs.StringVar(&o.at, "at", "", "")
	fs.StringVar(&o.cwd, "cwd", ".", "")
	fs.DurationVar(&o.timeout, "timeout", time.Hour, "")
	fs.StringVar(&o.notify, "notify", "", "")
	fs.Func("env", "", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return errors.New("want KEY=VALUE")
		}
		if v == hiddenValue {
			return fmt.Errorf("%s only stands for the hidden value of %s; to keep that value, use `launchjob update` without this option", hiddenValue, k)
		}
		o.env[k] = v
		return nil
	})
	fs.StringVar(&o.claude.Prompt, "claude", "", "")
	fs.Func("allow-tools", "", func(s string) error {
		o.claude.AllowTools = splitTools(s)
		return nil
	})
	fs.Func("deny-tools", "", func(s string) error {
		rules, err := parseDenyTools(s)
		// Add up repeated flags: dropping a rule would silently allow the action.
		o.claude.DenyTools = append(o.claude.DenyTools, rules...)
		return err
	})
	fs.BoolVar(&o.claude.Unrestricted, "unrestricted", false, "")
	fs.BoolVar(&o.claude.NoMCP, "no-mcp", false, "")
	fs.StringVar(&o.claude.PermissionMode, "permission-mode", modeDontAsk, "")
	fs.IntVar(&o.claude.MaxTurns, "max-turns", defaultMaxTurns, "")
	fs.Float64Var(&o.claude.MaxBudgetUSD, "max-budget-usd", 0, "")
	fs.StringVar(&o.claude.Model, "model", "", "")
	name, err := a.parse(fs, args)
	if err != nil {
		return "", nil, err
	}
	if err := checkName(name); err != nil {
		return "", nil, usageError{err}
	}
	fs.Visit(func(f *flag.Flag) { o.set[f.Name] = true })
	return name, o, nil
}

// job checks the options and turns them into a job.
func (o *addOptions) job(name string, now time.Time) (*Job, error) {
	job := &Job{Name: name, State: stateActive, Env: o.env, CreatedAt: now}
	var err error
	if job.Schedule, err = parseSchedule(o.set, o.cron, o.every, o.at, now); err != nil {
		return nil, usageError{err}
	}
	if job.TimeoutSeconds, err = o.timeoutSeconds(); err != nil {
		return nil, err
	}
	if job.Cwd, err = o.directory(); err != nil {
		return nil, err
	}
	// launchd starts jobs with a minimal PATH and no locale.
	for _, k := range savedEnv {
		if v, ok := os.LookupEnv(k); ok {
			o.defaultEnv(k, v)
		}
	}
	if o.set["claude"] {
		job.Claude, err = o.claudeJob(job.Cwd)
	} else {
		job.Command, err = o.commandJob(job.Cwd)
	}
	if err != nil {
		return nil, err
	}
	if job.Notify, err = o.notifyWhen(); err != nil {
		return nil, err
	}
	return job, checkText(job)
}

func (o *addOptions) timeoutSeconds() (int, error) {
	if o.timeout < 0 || o.timeout%time.Second != 0 {
		return 0, usagef("--timeout must be in whole seconds, or 0 for no limit")
	}
	return int(o.timeout / time.Second), nil
}

func (o *addOptions) directory() (string, error) {
	dir, err := filepath.Abs(o.cwd)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("working directory %s does not exist", dir)
	}
	return dir, nil
}

// checkText refuses text that job.json cannot hold. Encoding it as JSON would
// silently replace the bytes that are not UTF-8.
func checkText(job *Job) error {
	text := append([]string{job.Cwd}, job.Command...)
	if c := job.Claude; c != nil {
		text = append(append(text, c.Path, c.Prompt, c.Model), slices.Concat(c.AllowTools, c.DenyTools)...)
	}
	for _, s := range text {
		if !utf8.ValidString(s) {
			return usagef("%q is not valid UTF-8", s)
		}
	}
	for k, v := range job.Env {
		if !utf8.ValidString(k) || !utf8.ValidString(v) {
			return usagef("environment variable %q is not valid UTF-8", k) // the value may be secret
		}
	}
	return nil
}

// defaultEnv sets a variable of the job unless --env gave it.
func (o *addOptions) defaultEnv(k, v string) {
	if _, given := o.env[k]; !given {
		o.env[k] = v
	}
}

func (o *addOptions) claudeJob(cwd string) (*ClaudeOptions, error) {
	c := &o.claude
	if len(o.command) > 0 {
		return nil, usagef("use either --claude or -- <command>, not both")
	}
	if isBlank(c.Prompt) {
		return nil, errNoPrompt
	}
	if err := o.checkClaudeOptions(); err != nil {
		return nil, err
	}
	if o.set["deny-tools"] && len(c.DenyTools) == 0 {
		return nil, usagef("--deny-tools is empty") // only update has rules to remove
	}
	if err := c.check(); err != nil {
		return nil, err
	}
	var err error
	if c.Path, err = resolveCommand("claude", cwd); err != nil {
		return nil, err
	}
	// Without this, Claude Code would read the settings in ~/.claude instead
	// of the ones the user works with.
	if dir := os.Getenv(configDirEnv); c.Unrestricted && dir != "" {
		o.defaultEnv(configDirEnv, dir)
	}
	return c, nil
}

var errNoPrompt = usagef("--claude needs a prompt")

func isBlank(s string) bool { return strings.TrimSpace(s) == "" }

func (o *addOptions) checkClaudeOptions() error {
	c := o.claude
	// Without the flag the budget is 0, which means no limit. NaN is not > 0, and
	// job.json cannot hold an infinite number.
	if c.MaxTurns < 1 || o.set["max-budget-usd"] && !(c.MaxBudgetUSD > 0) || math.IsInf(c.MaxBudgetUSD, 0) {
		return usagef("--max-turns and --max-budget-usd must be positive and finite")
	}
	if o.set["allow-tools"] && len(c.AllowTools) == 0 {
		return usagef("--allow-tools is empty")
	}
	return nil
}

func (o *addOptions) refuseClaudeOptions() error {
	for _, f := range []string{"allow-tools", "deny-tools", "unrestricted", "no-mcp", "permission-mode", "max-turns", "max-budget-usd", "model"} {
		if o.set[f] {
			return usagef("--%s only applies to --claude jobs", f)
		}
	}
	return nil
}

func (o *addOptions) commandJob(cwd string) ([]string, error) {
	if err := o.refuseClaudeOptions(); err != nil {
		return nil, err
	}
	if len(o.command) == 0 {
		return nil, usagef("nothing to run: end with -- <command>, or use --claude \"<prompt>\"")
	}
	return o.resolvedCommand(cwd)
}

func (o *addOptions) resolvedCommand(cwd string) ([]string, error) {
	path, err := resolveCommand(o.command[0], cwd)
	if err != nil {
		return nil, err
	}
	return append([]string{path}, o.command[1:]...), nil
}

func (o *addOptions) notifyWhen() (string, error) {
	switch o.notify {
	case "":
		if o.set["claude"] {
			return notifyAlways, nil
		}
		return notifyFailure, nil
	case notifyFailure, notifyAlways, notifyNever:
		return o.notify, nil
	}
	return "", usagef("--notify must be failure, always or never")
}

func parseSchedule(set map[string]bool, cron, every, at string, now time.Time) (s Schedule, err error) {
	n := 0
	for _, f := range []string{"cron", "every", "at"} {
		if set[f] {
			n++
		}
	}
	if n != 1 {
		return s, errors.New("give exactly one of --cron, --every and --at")
	}
	switch {
	case set["cron"]:
		s.Cron = cron
		_, err = parseCron(cron)
	case set["every"]:
		s.EverySeconds, err = parseEvery(every)
	default:
		var t time.Time
		t, err = parseAt(at, now)
		s.At = &t
	}
	return s, err
}

// resolveCommand finds the absolute path now, while the user's PATH is known.
func resolveCommand(name, cwd string) (string, error) {
	path := name
	if strings.Contains(name, "/") && !filepath.IsAbs(name) {
		path = filepath.Join(cwd, name)
	}
	found, err := exec.LookPath(path)
	if err != nil {
		return "", fmt.Errorf("cannot run %q: %w (for shell syntax, aliases or pipes, use -- /bin/zsh -c '...')", name, err)
	}
	return filepath.Abs(found)
}
