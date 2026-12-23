// Command launchjob schedules jobs on macOS through launchd.
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// skill is the guide for agents. It ships in the binary so that it always
// matches the installed version.
//
//go:embed skills/launchjob/SKILL.md
var skill string

const usage = `launchjob schedules commands and Claude Code prompts on macOS (launchd).

  launchjob add <name> <schedule> [options] -- <command> [args...]
  launchjob add <name> <schedule> [options] --claude "<prompt>"
  launchjob run <name> [--no-wait]        run now, under launchd, and show the output
  launchjob list                          all jobs with next and last run
  launchjob status <name>                 one job in detail, with recent runs
  launchjob logs <name> [--run ID] [--lines N]
  launchjob result <name> [--run ID]      final answer of a --claude job
  launchjob pause|resume|rm <name>
  launchjob skill                         guide for agents, in SKILL.md format

Every command accepts --json. Adding an existing name replaces that job.

Schedule (exactly one):
  --cron "0 9 * * 1-5"   minute hour day-of-month month day-of-week, local time
  --every 30m            fixed interval, at least 1m
  --at "15:04"           once; also "+30m" or "2026-01-31 15:04"

Options:
  --cwd DIR              working directory (default: current directory)
  --env KEY=VALUE        extra environment variable (repeatable)
  --timeout 1h           stop the job after this long; 0 disables
  --notify WHEN          failure, always or never
                         (default: failure, or always with --claude)

Options for --claude:
  --allow-tools LIST     comma-separated tools or rules, such as
                         "Read,Edit,Bash(git commit *)" (default: read-only)
  --unrestricted         use your and the project's Claude Code settings files:
                         allow rules, hooks, env and MCP servers (default:
                         ignore them); only for a --cwd you trust
  --max-turns N          default 50
  --max-budget-usd N     stop at this estimated cost
  --model NAME
`

const (
	notifyFailure = "failure"
	notifyAlways  = "always"
	notifyNever   = "never"

	// agentRunEnv marks processes started by a scheduled agent. They may look
	// at jobs but not change them, so that agents cannot multiply themselves.
	agentRunEnv = "LAUNCHJOB_AGENT_RUN"

	// jobEnvName and runEnvName tell a job its own name and run.
	jobEnvName = "LAUNCHJOB_JOB"
	runEnvName = "LAUNCHJOB_RUN_ID"

	// configDirEnv moves Claude Code's settings away from ~/.claude.
	configDirEnv = "CLAUDE_CONFIG_DIR"

	recentRuns = 10

	exitTimeout = 124 // as in timeout(1)
)

// savedEnv lists the variables that add copies from its own environment.
var savedEnv = []string{"PATH", "LANG", "LC_ALL"}

type usageError struct{ error }

func usagef(format string, a ...any) error { return usageError{fmt.Errorf(format, a...)} }

// exitError makes the process exit with a job's own exit code.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

type App struct {
	store      *Store
	launchd    Launchd
	executable string
	out        io.Writer
	json       bool
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Print(usage)
		return
	}
	if err := start(args); err != nil {
		var code exitError
		if errors.As(err, &code) {
			os.Exit(int(code))
		}
		if wantsJSON(args) {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": err.Error()})
		} else {
			fmt.Fprintln(os.Stderr, "launchjob:", err)
		}
		if errors.As(err, new(usageError)) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func wantsJSON(args []string) bool {
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[:i]
	}
	return slices.Contains(args, "--json") || slices.Contains(args, "-json")
}

func start(args []string) error {
	if args[0] == "skill" {
		return (&App{out: os.Stdout}).skill(args[1:])
	}
	store, err := openStore()
	if err != nil {
		return err
	}
	launchd, err := newLaunchctl()
	if err != nil {
		return err
	}
	if args[0] == execCommand && len(args) == 2 {
		return newRunner(store, launchd, macNotify).Exec(args[1])
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return (&App{store: store, launchd: launchd, executable: exe, out: os.Stdout}).dispatch(args)
}

func (a *App) dispatch(args []string) error {
	name, args := args[0], args[1:]
	commands := map[string]struct {
		run     func([]string) error
		changes bool
	}{
		"add":    {a.add, true},
		"run":    {a.run, true},
		"pause":  {a.pause, true},
		"resume": {a.resume, true},
		"rm":     {a.remove, true},
		"list":   {a.list, false},
		"status": {a.status, false},
		"logs":   {a.logs, false},
		"result": {a.result, false},
	}
	c, ok := commands[name]
	if !ok {
		return usagef("unknown command %q (see `launchjob help`)", name)
	}
	if c.changes && os.Getenv(agentRunEnv) != "" {
		return fmt.Errorf("`launchjob %s` is not allowed from inside a scheduled agent run", name)
	}
	return c.run(args)
}

// parse reads flags in any position and returns the job name.
func (a *App) parse(fs *flag.FlagSet, args []string) (string, error) {
	fs.SetOutput(io.Discard)
	fs.BoolVar(&a.json, "json", false, "")
	var names []string
	for {
		if err := fs.Parse(args); err != nil {
			return "", usagef("%s: %w (see `launchjob help`)", fs.Name(), err)
		}
		if fs.NArg() == 0 {
			break
		}
		names = append(names, fs.Arg(0))
		args = fs.Args()[1:]
	}
	want := 1
	if fs.Name() == "list" || fs.Name() == "skill" {
		want = 0
	}
	if len(names) != want {
		return "", usagef("%s takes %d job name(s), got %q", fs.Name(), want, names)
	}
	if want == 0 {
		return "", nil
	}
	return names[0], nil
}

// parseJob is parse for commands whose job must already exist.
func (a *App) parseJob(fs *flag.FlagSet, args []string) (*Job, error) {
	name, err := a.parse(fs, args)
	if err != nil {
		return nil, err
	}
	return a.store.loadJob(name)
}

func newFlags(name string) *flag.FlagSet { return flag.NewFlagSet(name, flag.ContinueOnError) }

func (a *App) printJSON(v any) error {
	e := json.NewEncoder(a.out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

func (a *App) skill(args []string) error {
	if _, err := a.parse(newFlags("skill"), args); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(map[string]string{"skill": skill})
	}
	_, err := io.WriteString(a.out, skill)
	return err
}

func (a *App) add(args []string) error {
	var command []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, command = args[:i], args[i+1:]
	}
	fs := newFlags("add")
	cron := fs.String("cron", "", "")
	every := fs.String("every", "", "")
	at := fs.String("at", "", "")
	cwd := fs.String("cwd", ".", "")
	timeout := fs.Duration("timeout", time.Hour, "")
	notify := fs.String("notify", "", "")
	prompt := fs.String("claude", "", "")
	allowTools := fs.String("allow-tools", "", "")
	unrestricted := fs.Bool("unrestricted", false, "")
	maxTurns := fs.Int("max-turns", defaultMaxTurns, "")
	maxBudget := fs.Float64("max-budget-usd", 0, "")
	model := fs.String("model", "", "")
	env := map[string]string{}
	fs.Func("env", "", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return errors.New("want KEY=VALUE")
		}
		env[k] = v
		return nil
	})
	name, err := a.parse(fs, args)
	if err != nil {
		return err
	}
	if err := checkName(name); err != nil {
		return usageError{err}
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	now := time.Now()
	job := &Job{Name: name, State: stateActive, Env: env, Notify: *notify, CreatedAt: now}
	if job.Schedule, err = parseSchedule(set, *cron, *every, *at, now); err != nil {
		return usageError{err}
	}
	if *timeout < 0 || *timeout%time.Second != 0 {
		return usagef("--timeout must be in whole seconds, or 0 for no limit")
	}
	job.TimeoutSeconds = int(*timeout / time.Second)
	if job.Cwd, err = filepath.Abs(*cwd); err != nil {
		return err
	}
	if info, err := os.Stat(job.Cwd); err != nil || !info.IsDir() {
		return fmt.Errorf("working directory %s does not exist", job.Cwd)
	}
	// launchd starts jobs with a minimal PATH and no locale.
	for _, k := range savedEnv {
		if v, ok := os.LookupEnv(k); ok {
			if _, given := env[k]; !given {
				env[k] = v
			}
		}
	}

	if set["claude"] {
		if len(command) > 0 {
			return usagef("use either --claude or -- <command>, not both")
		}
		if strings.TrimSpace(*prompt) == "" {
			return usagef("--claude needs a prompt")
		}
		// Without the flag the budget is 0, which means no limit. NaN is not > 0.
		if *maxTurns < 1 || set["max-budget-usd"] && !(*maxBudget > 0) {
			return usagef("--max-turns and --max-budget-usd must be positive")
		}
		path, err := resolveCommand("claude", job.Cwd)
		if err != nil {
			return err
		}
		job.Claude = &ClaudeOptions{Path: path, Prompt: *prompt, AllowTools: splitTools(*allowTools),
			Unrestricted: *unrestricted, MaxTurns: *maxTurns, MaxBudgetUSD: *maxBudget, Model: *model}
		if set["allow-tools"] && len(job.Claude.AllowTools) == 0 {
			return usagef("--allow-tools is empty")
		}
		// Without this, Claude Code would read the settings in ~/.claude instead
		// of the ones the user works with.
		if dir := os.Getenv(configDirEnv); *unrestricted && dir != "" {
			if _, given := env[configDirEnv]; !given {
				env[configDirEnv] = dir
			}
		}
	} else {
		for _, f := range []string{"allow-tools", "unrestricted", "max-turns", "max-budget-usd", "model"} {
			if set[f] {
				return usagef("--%s only applies to --claude jobs", f)
			}
		}
		if len(command) == 0 {
			return usagef("nothing to run: end with -- <command>, or use --claude \"<prompt>\"")
		}
		path, err := resolveCommand(command[0], job.Cwd)
		if err != nil {
			return err
		}
		job.Command = append([]string{path}, command[1:]...)
	}
	switch job.Notify {
	case "":
		job.Notify = notifyFailure
		if job.Claude != nil {
			job.Notify = notifyAlways
		}
	case notifyFailure, notifyAlways, notifyNever:
	default:
		return usagef("--notify must be failure, always or never")
	}
	if strings.Contains(a.executable, "/go-build") {
		return errors.New("launchd needs a permanent launchjob binary; use `go install` instead of `go run`")
	}
	return a.register(job)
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

func (a *App) pause(args []string) error {
	job, err := a.parseJob(newFlags("pause"), args)
	if err != nil {
		return err
	}
	if err := a.checkNotSelf(job.Name); err != nil {
		return err
	}
	// A one-shot job is marked completed when it starts, so while it is still
	// loaded it may be running and can be stopped.
	if job.State == stateCompleted && !a.launchd.Loaded(job.Name) {
		return fmt.Errorf("job %q was a one-shot job and has already run", job.Name)
	}
	if err := a.launchd.Unload(job.Name); err != nil {
		return err
	}
	// Reload: a one-shot job may have completed while it was unloading.
	if job, err = a.store.loadJob(job.Name); err != nil {
		return err
	}
	if job.State == stateActive {
		job.State = statePaused
		if err := a.store.saveJob(job); err != nil {
			return err
		}
	}
	return a.show(job)
}

func (a *App) resume(args []string) error {
	job, err := a.parseJob(newFlags("resume"), args)
	if err != nil {
		return err
	}
	// Read the job again after the check: a one-shot job may have completed and
	// unloaded in between, and an older copy would run it twice.
	loaded := a.launchd.Loaded(job.Name)
	if job, err = a.store.loadJob(job.Name); err != nil {
		return err
	}
	if job.State == stateActive && loaded {
		return a.show(job)
	}
	if job.State == stateCompleted || job.State == statePaused && job.Schedule.due(time.Now()) {
		return fmt.Errorf("the time of one-shot job %q has passed; add it again with a new --at", job.Name)
	}
	job.State = stateActive
	return a.register(job)
}

func (a *App) remove(args []string) error {
	job, err := a.parseJob(newFlags("rm"), args)
	if err != nil {
		return err
	}
	if err := a.checkNotSelf(job.Name); err != nil {
		return err
	}
	if err := a.launchd.Unload(job.Name); err != nil {
		return err
	}
	if err := os.RemoveAll(a.store.jobDir(job.Name)); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(map[string]string{"removed": job.Name})
	}
	fmt.Fprintf(a.out, "removed %s and its history\n", job.Name)
	return nil
}

// startTimeout covers launchd's 10 second throttle between starts of one job.
var startTimeout = 30 * time.Second

const startRetry = 2 * time.Second

func (a *App) run(args []string) error {
	fs := newFlags("run")
	noWait := fs.Bool("no-wait", false, "")
	job, err := a.parseJob(fs, args)
	if err != nil {
		return err
	}
	if job.State != stateActive || !a.launchd.Loaded(job.Name) {
		return fmt.Errorf("job %q is not loaded (state: %s); use `launchjob resume` or add it again", job.Name, job.State)
	}
	last, err := a.store.latestRun(job.Name)
	if err != nil {
		return err
	}
	if last != nil && last.Status != statusRunning {
		a.awaitRunnerExit(job.Name, last.ID)
		// A scheduled run may have started in the meantime.
		if last, err = a.store.latestRun(job.Name); err != nil {
			return err
		}
	}
	if last != nil && last.Status == statusRunning {
		return fmt.Errorf("job %q is already running (run %s)", job.Name, last.ID)
	}
	request := newUUID()
	if err := writeFile(a.store.requestFile(job.Name), []byte(request)); err != nil {
		return err
	}
	if err := a.launchd.Start(job.Name); err != nil {
		return errors.Join(err, os.Remove(a.store.requestFile(job.Name)))
	}
	r, err := a.awaitRun(job.Name, request, !*noWait)
	if err != nil {
		return err
	}
	if err := a.showOutput(job, r, 0); err != nil {
		return err
	}
	switch {
	case r.Status == statusRunning || r.Status == statusSucceeded:
		return nil
	case r.Status == statusTimedOut:
		return exitError(exitTimeout)
	case r.ExitCode != nil && *r.ExitCode > 0:
		return exitError(*r.ExitCode)
	}
	return exitError(1)
}

// awaitRunnerExit waits for the runner of a finished run to go away, because
// launchd does not start a job whose previous process is still alive.
func (a *App) awaitRunnerExit(name, id string) {
	deadline := time.Now().Add(startTimeout)
	for a.store.runnerAlive(name, id) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
}

func (a *App) awaitRun(name, request string, finish bool) (*Run, error) {
	started := time.Now()
	deadline := started.Add(startTimeout)
	var retryErr error
	id := ""
	for ; ; time.Sleep(100 * time.Millisecond) {
		if id == "" {
			runs, err := a.store.runs(name, 3)
			if err != nil {
				return nil, err
			}
			for _, r := range runs {
				if r.RequestID == request {
					id = r.ID
				}
			}
			if id == "" {
				if time.Now().After(deadline) {
					err := fmt.Errorf("launchd did not start %q within %s; see %s", name, startTimeout, a.store.runnerLog(name))
					return nil, errors.Join(err, retryErr)
				}
				// launchd ignores a start while the previous process is still
				// exiting, so ask again until the request is picked up. A failed
				// retry is not final: the first start may still go through.
				if _, err := os.Stat(a.store.requestFile(name)); err == nil && time.Since(started) > startRetry {
					started = time.Now()
					retryErr = a.launchd.Start(name)
				}
				continue
			}
		}
		r, err := a.store.loadRun(name, id)
		if err != nil || !finish || r.Status != statusRunning {
			return r, err
		}
	}
}
