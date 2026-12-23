package main

import "time"

// The decisions about a job's state are pure functions: the callers read the job
// and the clock, and carry the decision out. That keeps the rules easy to test and
// to compare with lean/LaunchJob/Lifecycle.lean. The order in which callers read
// and write shared state matters just as much, and is not decided here.

// scheduledAction is what the runner does with a job that was not asked to run
// manually.
type scheduledAction string

const (
	scheduledIgnore          scheduledAction = "ignore"
	scheduledRun             scheduledAction = "run"
	scheduledCompleteThenRun scheduledAction = "complete, then run"
	scheduledRetire          scheduledAction = "retire"
)

func decideScheduled(job *Job, now time.Time) scheduledAction {
	switch {
	case job.State == stateCompleted:
		return scheduledRetire // the earlier run could not clean up
	case job.State != stateActive:
		return scheduledIgnore
	case job.Schedule.At == nil:
		return scheduledRun
	case !job.Schedule.due(now):
		return scheduledIgnore // started by RunAtLoad
	}
	return scheduledCompleteThenRun
}

// resumeAction is what `launchjob resume` does.
type resumeAction string

const (
	resumeNothing  resumeAction = "nothing"
	resumeRefuse   resumeAction = "refuse"
	resumeRegister resumeAction = "register"
)

// decideResume needs a job that was read after asking launchd whether it is loaded.
func decideResume(job *Job, loaded bool, now time.Time) resumeAction {
	switch {
	case job.State == stateActive && loaded:
		return resumeNothing
	case job.State == stateCompleted, job.State == statePaused && job.Schedule.due(now):
		return resumeRefuse // the time of a one-shot job has passed
	}
	return resumeRegister
}
