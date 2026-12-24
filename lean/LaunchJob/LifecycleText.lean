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

/-- Whether a command that ended with the step `last` succeeded. -/
def Sim.succeeded (m : Sim) (last : Cli) : Bool := match last with
  | .load _ | .savePaused _ | .delete | .request _ => true
  | .reread _ => m.s.disk.any (·.status = .active)
  | .rereadPaused => m.s.disk.isSome
  | _ => false

/-- Finishes the CLI command of process `p`, and says whether it succeeded. launchd accepts
the first load (`ok`), refuses it (`fail`), or the CLI is killed just before it (`die`) or
while launchd unloads the job (`cut`). -/
def Sim.finishCli (m : Sim) (p : Nat) (how : String) : Nat → Sim × Bool
  | 0 => (m, false)
  | n + 1 =>
    let c := m.s.cli p
    let e : Event := match c with
      | .load _ => if how == "die" then .cliKill p else .cli p (how != "fail")
      | .bootout _ => if how == "cut" && m.s.loaded then .cliKill p else .cli p true
      | _ => .cli p true
    match m.event e with
    | none => (m, false)
    | some m =>
      if m.s.cli p = .idle then (m, e matches .cli .. && m.succeeded c) else m.finishCli p how n

/-- Process `p`, which is waiting to do `c`, takes the lock and finishes. A `race` lets
launchd start the runner after the CLI has read the job and before it asks launchd. -/
def Sim.turn (m : Sim) (p : Nat) (c : Command) (how : String := "ok") (race : String := "-") :
    Option (Sim × Bool) := do
  let job := m.s.disk
  let mut m ← m.event (.lock p)
  if c matches .pause | .remove then m ← m.event (.cli p true)
  if m.s.cli p = .idle then return (m, false)
  if race != "-" && job.isSome then m := m.tick race
  if c = .pause && job.any (·.status = .completed) && !m.s.kept then
    return (← m.event (.cliKill p), false)
  return m.finishCli p how 10

def parseCommand : List String → Option (Command × String)
  | ["add", kind, how] => some (.add (kind == "at"), how)
  | ["resume", how] => some (.resume, how)
  | ["pause", how] => some (.pause, how)
  | ["rm", how] => some (.remove, how)
  | _ => none

/-- Runs one line and says whether the command succeeded. `c + d` starts the command `d`
while `c` has the lock. A last word other than `-` is the `race` of `Sim.turn`. -/
def Sim.line (m : Sim) (words : List String) : Option (Sim × Bool) :=
  if words.contains "+" then do
    let (c, how) ← parseCommand (words.takeWhile (· != "+"))
    let (d, how') ← parseCommand ((words.dropWhile (· != "+")).drop 1)
    let m ← m.event (.command 0 c)
    let m ← m.event (.command 1 d)
    let (m, ok) ← m.turn 0 c how
    let (m, ok') ← m.turn 1 d how'
    return (m, ok && ok')
  else match words with
  | ["run", how] => do
    let (m, ok) ← (← m.event (.command 0 .run)).turn 0 .run
    return if ok then (m.tick how, how == "ok") else (m, false)
  | ["tick", how] => some (m.tick how, true)
  | ["time", when_] => match m.s.disk with
    | some j => (m.event (.setDue j.reg (when_ == "due"))).map (·, true)
    | none => some (m, true)
  | ["reboot"] => (m.event .reboot).map (·, true)
  | ["unloaded"] => some ((m.event .unloaded).getD m, true)
  | _ => do
    let (c, how) ← parseCommand words.dropLast
    (← m.event (.command 0 c)).turn 0 c how (← words.getLast?)

def Sim.describe (m : Sim) (ok : Bool) : String :=
  let job := match m.s.disk with
    | none => "no job"
    | some j =>
      let status := match j.status with
        | .active => "active" | .paused => "paused" | .completed => "completed"
      s!"job {j.reg.id} {status}"
  s!"ok={ok} {job} loaded={m.s.loaded} plist={m.s.plist} scheduled={m.scheduled} manual={m.manual}"

end LaunchJob.Lifecycle
