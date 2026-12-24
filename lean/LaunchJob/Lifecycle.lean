/-! # The lifecycle of one job name

The state is what `launchjob`, its runner and launchd share. Every write to it is
one event. The runner and any number of CLI commands can be interleaved or killed between
any two events. `LifecycleProof.lean` proves properties of every sequence of events.

Assumptions about the outside world:
- launchd runs at most one runner per job, and only while the job is loaded.
- A job that launchd no longer reports as loaded has no runner. The CLI waits for
  this after `launchctl bootout`.
- At login, launchd loads exactly the plists that are on disk.
- Replacing `job.json` is atomic and survives a power loss.
- At most one process holds the lock of a job, and the lock ends with the process. When a
  command is killed, a `launchctl` that it started has no effect afterwards. -/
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

inductive Command | add (oneShot : Bool) | resume | pause | remove | run
deriving DecidableEq, Repr

/-- What a CLI process does next. It holds the lock in every state after `waiting`.
`prev` is the job that `register` puts back on failure. -/
inductive Cli
  | idle
  | waiting (c : Command)                -- for the lock
  | checkLoaded                          -- `resume`: ask launchd, then read the job
  | reread (loaded : Bool)
  | replace (new : Job)                  -- `register`: unload
  | readPrev (new : Job)
  | save (new : Job) (prev : Option Job)
  | load (prev : Option Job)
  | restore (prev : Option Job)
  | reload
  | pause                                -- `pause`: read the job
  | unloadPaused
  | rereadPaused
  | savePaused (j : Job)
  | remove                               -- `rm`: read the job
  | unloadRemoved
  | delete
  | run                                  -- `run`: read the job
  | runLoaded (j : Job)                  -- ask launchd
  | request (j : Job)
deriving DecidableEq, Repr

attribute [grind cases] Status

structure State where
  disk : Option Job := none
  plist : Bool := false
  loaded : Bool := false
  /-- A pending `launchjob run`, with the registration that the command read. -/
  request : Option Reg := none
  runner : Runner := .none
  /-- Every CLI process, by number. -/
  cli : Nat → Cli := fun _ => .idle
  lock : Option Nat := none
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
  -- the CLI process `p`
  | command (p : Nat) (c : Command)
  | lock (p : Nat)
  | cli (p : Nat) (ok : Bool) -- the next step; `ok` is whether launchd accepts a load
  | cliKill (p : Nat) -- or it gives up waiting for the lock
deriving Repr

def count (runs : Reg → Nat) (r : Reg) : Reg → Nat := fun x => if x = r then runs x + 1 else runs x

def setCli (cli : Nat → Cli) (p : Nat) (c : Cli) : Nat → Cli := fun q => if q = p then c else cli q

/-- Process `p` goes on with `next`. -/
def State.goto (s : State) (p : Nat) (next : Cli) : State := { s with cli := setCli s.cli p next }

/-- Process `p` ends, and its lock with it. -/
def State.done (s : State) (p : Nat) : State :=
  { s with cli := setCli s.cli p .idle, lock := if s.lock = some p then none else s.lock }

/-- The unload finishes only when no runner is left. -/
def unload (s : State) (p : Nat) (next : Cli) : Option State :=
  if s.runner = .none then some ({ s with plist := false, loaded := false }.goto p next) else none

/-- The next step of process `p`, which is in state `c` and holds the lock. -/
def cliStep (s : State) (p : Nat) (ok : Bool) : Cli → Option State
  | .idle | .waiting _ => none
  | .checkLoaded => some (s.goto p (.reread s.loaded))
  | .reread loaded => match s.disk with
    | none => some (s.done p)
    | some j =>
      let refused := match j.status with
        | .completed => true
        | .active => loaded -- nothing to do
        | .paused => j.reg.oneShot && s.due j.reg
      some (if refused then s.done p else s.goto p (.replace { j with status := .active }))
  | .replace new => unload s p (.readPrev new)
  | .readPrev new => some (s.goto p (.save new s.disk))
  | .save new prev => some ({ s with disk := some new, request := none }.goto p (.load prev))
  | .load prev =>
    let s := { s with plist := ok, loaded := ok }
    some (if ok then s.done p else s.goto p (.restore prev))
  | .restore prev => match prev with
    | some j =>
      if j.status = .active then some ({ s with disk := prev, request := none }.goto p .reload)
      else some ({ s with disk := prev }.done p)
    | none => some ({ s with disk := none, request := none }.done p)
  | .reload => some ({ s with plist := ok, loaded := ok }.done p)
  -- The CLI refuses a completed job that is not loaded, but here nothing depends on it.
  | .pause => some (if s.disk = none then s.done p else s.goto p .unloadPaused)
  | .unloadPaused => unload s p .rereadPaused
  | .rereadPaused => match s.disk with
    | some j => some (if j.status = .active then s.goto p (.savePaused j) else s.done p)
    | none => some (s.done p)
  | .savePaused j => some ({ s with disk := some { j with status := .paused } }.done p)
  | .remove => some (if s.disk = none then s.done p else s.goto p .unloadRemoved)
  | .unloadRemoved => unload s p .delete
  | .delete => some ({ s with disk := none, request := none }.done p)
  | .run => match s.disk with
    | some j => some (if j.status = .active then s.goto p (.runLoaded j) else s.done p)
    | none => some (s.done p)
  | .runLoaded j => some (if s.loaded then s.goto p (.request j) else s.done p)
  -- `start` is the kickstart. The CLI keeps the lock until the run exists, and deletes the
  -- request (`expire`) if it gives up, but the proofs do not need that.
  | .request j => some ({ s with request := some j.reg }.done p)

/-- `none` means that the event cannot happen in this state. -/
def step (s : State) : Event → Option State
  | .start => match s.loaded, s.runner, s.disk with
    | true, .none, some j => some { s with runner := .read j }
    | _, _, _ => none
  | .setDue r due => some { s with due := fun x => if x = r then due else s.due x }
  | .expire => some { s with request := none }
  | .reboot => some { s with loaded := s.plist, runner := .none, cli := fun _ => .idle, lock := none }
  | .take => match s.runner with
    | .read j => some { s with request := none, runner := if s.request.isSome then .manual j else .decide j }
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
  | .command p c => if s.cli p = .idle then some (s.goto p (.waiting c)) else none
  | .lock p => match s.lock, s.cli p with
    | none, .waiting c =>
      let s := { s with lock := some p }
      match c with
      -- A new registration needs its number only now, because nobody else has seen it.
      | .add oneShot =>
        some ({ s with nextId := s.nextId + 1 }.goto p (.replace ⟨⟨s.nextId, oneShot⟩, .active⟩))
      | .resume => some (s.goto p .checkLoaded)
      | .pause => some (s.goto p .pause)
      | .remove => some (s.goto p .remove)
      | .run => some (s.goto p .run)
    | _, _ => none
  | .cli p ok => cliStep s p ok (s.cli p)
  | .cliKill p => some (s.done p)

inductive Reachable : State → Prop
  | init : Reachable {}
  | step {s s'} (e : Event) : Reachable s → step s e = some s' → Reachable s'

end LaunchJob.Lifecycle
