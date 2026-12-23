/-! # The lifecycle of one job name

The state is what `launchjob`, its runner and launchd share. Every write to it is
one event, and the runner and the CLI can be interleaved or killed between any two
events. `LifecycleProof.lean` proves
properties of every sequence of events.

Assumptions about the outside world:
- launchd runs at most one runner per job, and only while the job is loaded.
- A job that launchd no longer reports as loaded has no runner. The CLI waits for
  this after `launchctl bootout`.
- At login, launchd loads exactly the plists that are on disk.
- Replacing `job.json` is atomic and survives a power loss, and only one
  `launchjob` command changes a job at a time. -/
namespace LaunchJob.Lifecycle

inductive Status | active | paused | completed
deriving DecidableEq, Repr

/-- One successful parse of `add`. `resume` keeps the registration. -/
structure Reg where
  id : Nat
  oneShot : Bool -- `--at`; otherwise `--cron` or `--every`
deriving DecidableEq, Repr

/-- `job.json` -/
structure Job where
  reg : Reg
  status : Status
deriving DecidableEq, Repr

/-- Where the runner is in `Runner.Exec`, with the job it read at the start. -/
inductive Runner
  | none
  | read (j : Job)
  | manual (j : Job)   -- executing a `launchjob run` request
  | decide (j : Job)   -- about to look at the state and the schedule
  | recorded (j : Job) -- saved a one-shot job as completed, not started yet
  | running (j : Job)  -- executing a scheduled run
  | retiring
deriving DecidableEq, Repr

/-- What the CLI does next. `prev` is the job that `register` puts back on failure. -/
inductive Cli
  | idle
  | checkLoaded                          -- `resume`: ask launchd, then read the job
  | reread (loaded : Bool)
  | replace (new : Job)                  -- `register`: unload
  | save (new : Job) (prev : Option Job)
  | load (prev : Option Job)
  | restore (prev : Option Job)
  | reload
  | pause                                -- `pause`: unload
  | savePaused
  | remove                               -- `rm`: unload
  | delete
deriving DecidableEq, Repr

attribute [grind cases] Status

structure State where
  disk : Option Job := none
  plist : Bool := false
  loaded : Bool := false
  request : Bool := false -- a pending `launchjob run`
  runner : Runner := .none
  cli : Cli := .idle
  nextId : Nat := 0
  due : Reg → Bool := fun _ => false
  /-- How many scheduled runs each registration has started. -/
  runs : Reg → Nat := fun _ => 0

inductive Event
  -- launchd and time
  | start -- for any reason: the schedule, RunAtLoad, kickstart
  | setDue (r : Reg) (due : Bool) -- time passes, or the time zone changes
  | expire -- the run request is too old
  | reboot -- power loss, or logout and login
  -- the runner
  | take
  | manualDone (interrupted : Bool)
  | decide
  | begin (ok : Bool) -- `ok` is false if the run cannot be recorded
  | finish (interrupted : Bool)
  | retire (ok : Bool)
  | kill
  -- the CLI
  | add (oneShot : Bool)
  | resume
  | pause
  | remove
  | run
  | cli (ok : Bool) -- the next step; `ok` is whether launchd accepts a load
  | cliKill
deriving Repr

def count (runs : Reg → Nat) (r : Reg) : Reg → Nat := fun x => if x = r then runs x + 1 else runs x

/-- The unload finishes only when no runner is left. -/
def unload (s : State) (next : Cli) : Option State :=
  if s.runner = .none then some { s with plist := false, loaded := false, cli := next } else none

/-- `none` means that the event cannot happen in this state. -/
def step (s : State) : Event → Option State
  | .start => match s.loaded, s.runner, s.disk with
    | true, .none, some j => some { s with runner := .read j }
    | _, _, _ => none
  | .setDue r due => some { s with due := fun x => if x = r then due else s.due x }
  | .expire => some { s with request := false }
  | .reboot => some { s with loaded := s.plist, runner := .none, cli := .idle }
  | .take => match s.runner with
    | .read j => some { s with request := false, runner := if s.request then .manual j else .decide j }
    | _ => none
  | .manualDone interrupted => match s.runner with
    | .manual j =>
      some { s with runner := if interrupted || !(j.reg.oneShot && s.due j.reg) then .none else .decide j }
    | _ => none
  | .decide => match s.runner with
    | .decide j => match j.status with
      | .completed => some { s with runner := .retiring }
      | .paused => some { s with runner := .none }
      | .active =>
        if !j.reg.oneShot then some { s with runner := .running j, runs := count s.runs j.reg }
        else if !s.due j.reg then some { s with runner := .none }
        else some { s with disk := some { j with status := .completed }, runner := .recorded j }
    | _ => none
  | .begin ok => match s.runner with
    | .recorded j =>
      if ok then some { s with runner := .running j, runs := count s.runs j.reg }
      else some { s with runner := .retiring }
    | _ => none
  | .finish interrupted => match s.runner with
    | .running j => some { s with runner := if j.reg.oneShot && !interrupted then .retiring else .none }
    | _ => none
  | .retire ok => match s.runner with
    | .retiring => some { s with plist := false, loaded := s.loaded && !ok, runner := .none }
    | _ => none
  | .kill => some { s with runner := .none }
  | .add oneShot => match s.cli with
    | .idle => some { s with cli := .replace ⟨⟨s.nextId, oneShot⟩, .active⟩, nextId := s.nextId + 1 }
    | _ => none
  | .resume => match s.cli, s.disk with
    | .idle, some _ => some { s with cli := .checkLoaded }
    | _, _ => none
  | .pause => match s.cli, s.disk with
    -- The CLI refuses a completed job that is not loaded, but here nothing depends on it.
    | .idle, some _ => some { s with cli := .pause }
    | _, _ => none
  | .remove => match s.cli, s.disk with
    | .idle, some _ => some { s with cli := .remove }
    | _, _ => none
  | .run => match s.cli, s.disk with
    -- The CLI checks first that the job is active and loaded, but that may have changed.
    | .idle, some _ => some { s with request := true }
    | _, _ => none
  | .cli ok => match s.cli with
    | .idle => none
    | .checkLoaded => some { s with cli := .reread s.loaded }
    | .reread loaded => match s.disk with
      | none => some { s with cli := .idle }
      | some j =>
        let refused := match j.status with
          | .completed => true
          | .active => loaded -- nothing to do
          | .paused => j.reg.oneShot && s.due j.reg
        some { s with cli := if refused then .idle else .replace { j with status := .active } }
    | .replace new => unload s (.save new s.disk)
    | .save new prev => some { s with disk := some new, request := false, cli := .load prev }
    | .load prev => some { s with plist := ok, loaded := ok, cli := if ok then .idle else .restore prev }
    | .restore prev => match prev with
      | some p =>
        if p.status = .active then some { s with disk := prev, request := false, cli := .reload }
        else some { s with disk := prev, cli := .idle }
      | none => some { s with disk := none, request := false, cli := .idle }
    | .reload => some { s with plist := ok, loaded := ok, cli := .idle }
    | .pause => unload s .savePaused
    -- Nothing else can write here: the job is unloaded and has no runner.
    | .savePaused => match s.disk with
      | some j =>
        if j.status = .active then some { s with disk := some { j with status := .paused }, cli := .idle }
        else some { s with cli := .idle }
      | none => some { s with cli := .idle }
    | .remove => unload s .delete
    | .delete => some { s with disk := none, request := false, cli := .idle }
  | .cliKill => some { s with cli := .idle }

inductive Reachable : State → Prop
  | init : Reachable {}
  | step {s s'} (e : Event) : Reachable s → step s e = some s' → Reachable s'

end LaunchJob.Lifecycle
