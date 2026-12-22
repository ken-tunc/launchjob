import LaunchJob.Lifecycle

/-! Runs scripts of commands on the model, for comparison with the real CLI and runner in
spec_test.go. Everything goes through `step`, so the theorems apply to each script. -/
namespace LaunchJob.Lifecycle

structure Sim where
  s : State := {}
  scheduled : Nat := 0
  manual : Nat := 0

def Sim.event (m : Sim) (e : Event) : Option Sim := do
  let s ← step m.s e
  if s.disk.isNone then return { s }
  let began := match e, s.runner with
    | .decide, .running _ | .begin _, .running _ => 1
    | _, _ => 0
  let manual := match e, s.runner with
    | .take, .manual _ => 1
    | _, _ => 0
  return { s, scheduled := m.scheduled + began, manual := m.manual + manual }

/-- How a runner ends: `ok`, `interrupt` (SIGTERM), `crash` (killed after the command
finished), `norun` (no run can be recorded) or `stuck` (the bootout fails). -/
def Sim.runner (m : Sim) (how : String) : Nat → Sim
  | 0 => m
  | n + 1 =>
    let e : Option Event := match m.s.runner with
      | .none => none
      | .read _ => some .take
      | .manual _ => some (if how == "crash" then .kill else .manualDone (how == "interrupt"))
      | .decide j => some (if how == "norun" && j.status = .active && !j.reg.oneShot then .kill else .decide)
      | .recorded _ => some (.begin (how != "norun"))
      | .running _ => some (if how == "crash" then .kill else .finish (how == "interrupt"))
      | .retiring => some (.retire (how != "stuck"))
    match e.bind m.event with
    | some m => m.runner how n
    | none => m

def Sim.tick (m : Sim) (how : String) : Sim :=
  match m.event .start with
  | some m => m.runner how 10
  | none => m

/-- Finishes a CLI command. launchd accepts the first load (`ok`), refuses it (`fail`),
or the CLI is killed just before it (`die`). -/
def Sim.finishCli (m : Sim) (how : String) : Nat → Sim
  | 0 => m
  | n + 1 =>
    let e : Event := match m.s.cli with
      | .load _ => if how == "die" then .cliKill else .cli (how == "ok")
      | _ => .cli true
    match m.event e with
    | some m => m.finishCli how n
    | none => m

/-- Runs one line and says whether the command succeeded. A last word of `race:how` lets
launchd start the runner after the CLI has read the job and before it asks launchd. -/
def Sim.line (m : Sim) (words : List String) : Option (Sim × Bool) :=
  let command (e : Event) (how race : String) : Sim × Bool :=
    match m.event e with
    | none => (m, false)
    | some m =>
      let m := if race == "-" then m else m.tick race
      (m.finishCli how 10, how == "ok")
  match words with
  | ["add", kind, how, race] => some (command (.add (kind == "at")) how race)
  | ["resume", how, race] => match m.event .resume with
    | none => some (m, false)
    | some m => do
      let m := if race == "-" then m else m.tick race
      let m ← (← m.event (.cli true)).event (.cli true)
      if m.s.cli = .idle then return (m, m.s.disk.any (·.status = .active))
      return (m.finishCli how 10, how == "ok")
  | ["pause", race] => match m.event .pause with
    | none => some (m, false)
    | some after =>
      let after := if race == "-" then after else after.tick race
      if m.s.disk.any (·.status = .completed) && !after.s.loaded then
        (after.event .cliKill).map (·, false)
      else some (after.finishCli "ok" 10, true)
  | ["rm", race] => some (command .remove "ok" race)
  | ["run", how] =>
    if m.s.loaded && m.s.disk.any (·.status = .active) then
      (m.event .run).map fun m => (m.tick how, how == "ok")
    else some (m, false)
  | ["tick", how] => some (m.tick how, true)
  | ["time", when_] => match m.s.disk with
    | some j => (m.event (.setDue j.reg (when_ == "due"))).map (·, true)
    | none => some (m, true)
  | ["reboot"] => (m.event .reboot).map (·, true)
  | _ => none

def Sim.describe (m : Sim) (ok : Bool) : String :=
  let job := match m.s.disk with
    | none => "no job"
    | some j =>
      let status := match j.status with
        | .active => "active" | .paused => "paused" | .completed => "completed"
      s!"job {j.reg.id} {status}"
  s!"ok={ok} {job} loaded={m.s.loaded} scheduled={m.scheduled} manual={m.manual}"

end LaunchJob.Lifecycle
