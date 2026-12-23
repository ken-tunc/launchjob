package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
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
	if strings.Contains(a.executable, "/go-build") {
		return errors.New("launchd needs a permanent launchjob binary; use `go install` instead of `go run`")
	}
	return a.register(job)
}

func (a *App) parseAdd(args []string) (string, *addOptions, error) {
	o := &addOptions{set: map[string]bool{}, env: map[string]string{}}
	if i := slices.Index(args, "--"); i >= 0 {
		args, o.command = args[:i], args[i+1:]
	}
	fs := newFlags("add")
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
		o.env[k] = v
		return nil
	})
	fs.StringVar(&o.claude.Prompt, "claude", "", "")
	fs.Func("allow-tools", "", func(s string) error {
		o.claude.AllowTools = splitTools(s)
		return nil
	})
	fs.BoolVar(&o.claude.Unrestricted, "unrestricted", false, "")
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
	if o.timeout < 0 || o.timeout%time.Second != 0 {
		return nil, usagef("--timeout must be in whole seconds, or 0 for no limit")
	}
	job.TimeoutSeconds = int(o.timeout / time.Second)
	if job.Cwd, err = filepath.Abs(o.cwd); err != nil {
		return nil, err
	}
	if info, err := os.Stat(job.Cwd); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("working directory %s does not exist", job.Cwd)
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
	return job, nil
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
	if strings.TrimSpace(c.Prompt) == "" {
		return nil, usagef("--claude needs a prompt")
	}
	if c.MaxTurns < 1 || c.MaxBudgetUSD < 0 {
		return nil, usagef("--max-turns and --max-budget-usd must be positive")
	}
	var err error
	if c.Path, err = resolveCommand("claude", cwd); err != nil {
		return nil, err
	}
	if o.set["allow-tools"] && len(c.AllowTools) == 0 {
		return nil, usagef("--allow-tools is empty")
	}
	// Without this, Claude Code would read the settings in ~/.claude instead
	// of the ones the user works with.
	if dir := os.Getenv(configDirEnv); c.Unrestricted && dir != "" {
		o.defaultEnv(configDirEnv, dir)
	}
	return c, nil
}

func (o *addOptions) commandJob(cwd string) ([]string, error) {
	for _, f := range []string{"allow-tools", "unrestricted", "max-turns", "max-budget-usd", "model"} {
		if o.set[f] {
			return nil, usagef("--%s only applies to --claude jobs", f)
		}
	}
	if len(o.command) == 0 {
		return nil, usagef("nothing to run: end with -- <command>, or use --claude \"<prompt>\"")
	}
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

// register stores the job and loads it. If launchd refuses a replacement, the
// previous job is put back.
func (a *App) register(job *Job) error {
	if err := a.checkNotSelf(job.Name); err != nil {
		return err
	}
	// Unload first: an old runner must not write to the new job's files. Try twice,
	// because a job that unloads only after the first wait would stay unregistered.
	if err := a.launchd.Unload(job.Name); err != nil && a.launchd.Unload(job.Name) != nil {
		return err
	}
	// Read the previous job only now. A one-shot job may have completed while it
	// was unloading, and putting back an older copy would run it twice.
	previous, _ := a.store.loadJob(job.Name)
	if err := a.activate(job); err != nil {
		if previous == nil {
			return errors.Join(err, os.RemoveAll(a.store.jobDir(job.Name)))
		}
		if previous.State == stateActive {
			return errors.Join(err, a.activate(previous))
		}
		return errors.Join(err, a.store.saveJob(previous))
	}
	return a.show(job)
}

// checkNotSelf refuses to change the job this process belongs to. launchd would
// kill the process along with the job, leaving the change half done. A process
// that outlived its run, such as a tmux server, still has the variables but is
// not part of the job any more.
func (a *App) checkNotSelf(name string) error {
	if os.Getenv(jobEnvName) == name && a.store.runnerAlive(name, os.Getenv(runEnvName)) {
		return fmt.Errorf("job %q cannot change itself while it is running", name)
	}
	return nil
}

// activate saves and loads a job that is not loaded.
func (a *App) activate(job *Job) error {
	plist, err := buildPlist(job, a.executable, a.store.root, a.store.runnerLog(job.Name))
	if err != nil {
		return err
	}
	// A leftover manual request would make RunAtLoad run a one-shot job now.
	if err := os.Remove(a.store.requestFile(job.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := a.store.saveJob(job); err != nil {
		return err
	}
	return a.launchd.Load(job.Name, plist)
}
