package main

import (
	"fmt"
	"maps"
	"os"
	"time"
)

// update changes only what the options name. Unlike add, it needs no values that
// launchjob hides, and a paused job stays paused.
func (a *App) update(args []string) error {
	name, o, err := a.parseOptions("update", args)
	if err != nil {
		return err
	}
	delete(o.set, "json")
	if len(o.set) == 0 && len(o.command) == 0 {
		return usagef("nothing to change: give a schedule, an option or -- <command>")
	}
	if o.command != nil && len(o.command) == 0 {
		return usagef("nothing to run after --")
	}
	job, unlock, err := a.lockAndLoad(name)
	if err != nil {
		return err
	}
	defer unlock()
	if err := a.checkNotSelf(name); err != nil {
		return err
	}
	updated, err := o.applyTo(job, time.Now())
	if err != nil {
		return err
	}
	if updated.State == statePaused {
		if err := a.store.saveJob(updated); err != nil {
			return err
		}
		return a.show(updated)
	}
	if err := a.checkPermanent(); err != nil {
		return err
	}
	// Unload before the last look at the state: a one-shot job may complete until
	// then, and must not run twice. Try twice, as register does.
	if err := a.launchd.Unload(name); err != nil && a.launchd.Unload(name) != nil {
		return err
	}
	if job, err = a.store.loadJob(name); err != nil {
		return err
	}
	if job.State == stateCompleted && !o.setsSchedule() {
		return fmt.Errorf("one-shot job %q started during the update, which may have stopped its run; check `launchjob status %s`, and give a new --at to run it again", name, name)
	}
	return a.register(updated)
}

func errAlreadyRan(name string) error {
	return fmt.Errorf("one-shot job %q has already run; give a new --at to run it again", name)
}

func (o *addOptions) setsSchedule() bool { return o.set["cron"] || o.set["every"] || o.set["at"] }

// applyTo returns a copy of the job with the given options changed.
func (o *addOptions) applyTo(old *Job, now time.Time) (*Job, error) {
	job := *old
	var err error
	if o.setsSchedule() {
		if job.Schedule, err = parseSchedule(o.set, o.cron, o.every, o.at, now); err != nil {
			return nil, usageError{err}
		}
		if job.State == stateCompleted {
			job.State = stateActive
		}
	} else if job.State == stateCompleted {
		return nil, errAlreadyRan(job.Name)
	}
	if o.set["timeout"] {
		if job.TimeoutSeconds, err = o.timeoutSeconds(); err != nil {
			return nil, err
		}
	}
	if o.set["cwd"] {
		if job.Cwd, err = o.directory(); err != nil {
			return nil, err
		}
	}
	if o.set["notify"] {
		if job.Notify, err = o.notifyWhen(); err != nil {
			return nil, err
		}
		if o.notify == "" && old.Claude != nil {
			job.Notify = notifyAlways // the default of --claude jobs
		}
	}
	job.Env = maps.Clone(old.Env)
	if job.Env == nil {
		job.Env = map[string]string{}
	}
	maps.Copy(job.Env, o.env)
	if old.Claude != nil {
		err = o.applyToClaude(&job)
	} else {
		err = o.applyToCommand(&job)
	}
	if err != nil {
		return nil, err
	}
	return &job, checkText(&job)
}

func (o *addOptions) applyToCommand(job *Job) error {
	if o.set["claude"] {
		return usagef("job %q runs a command; use `launchjob add` to turn it into a --claude job", job.Name)
	}
	if err := o.refuseClaudeOptions(); err != nil {
		return err
	}
	if len(o.command) == 0 {
		return nil
	}
	command, err := o.resolvedCommand(job.Cwd)
	job.Command = command
	return err
}

func (o *addOptions) applyToClaude(job *Job) error {
	if len(o.command) > 0 {
		return usagef("job %q is a --claude job; use `launchjob add` to turn it into a command", job.Name)
	}
	if o.set["claude"] && isBlank(o.claude.Prompt) {
		return errNoPrompt
	}
	if err := o.checkClaudeOptions(); err != nil {
		return err
	}
	c := *job.Claude
	if o.set["claude"] {
		c.Prompt = o.claude.Prompt
		// Like a new command, a new prompt finds the program again: it may have moved.
		var err error
		if c.Path, err = resolveCommand("claude", job.Cwd); err != nil {
			return err
		}
	}
	if o.set["allow-tools"] {
		c.AllowTools = o.claude.AllowTools
	}
	if o.set["deny-tools"] {
		c.DenyTools = o.claude.DenyTools // an empty list removes the rules
	}
	if o.set["unrestricted"] {
		c.Unrestricted = o.claude.Unrestricted
	}
	if o.set["no-mcp"] {
		c.NoMCP = o.claude.NoMCP
	}
	if o.set["permission-mode"] {
		c.PermissionMode = o.claude.PermissionMode
	}
	if err := c.check(); err != nil {
		return err
	}
	if o.set["max-turns"] {
		c.MaxTurns = o.claude.MaxTurns
	}
	if o.set["max-budget-usd"] {
		c.MaxBudgetUSD = o.claude.MaxBudgetUSD
	}
	if o.set["model"] {
		c.Model = o.claude.Model
	}
	job.Claude = &c
	// As in add: the job must read the same settings as the user.
	if dir := os.Getenv(configDirEnv); o.set["unrestricted"] && c.Unrestricted && dir != "" {
		if _, given := job.Env[configDirEnv]; !given {
			job.Env[configDirEnv] = dir
		}
	}
	return nil
}
