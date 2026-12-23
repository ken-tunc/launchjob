import LaunchJob.Lifecycle

namespace LaunchJob.Lifecycle

/-! ## The invariant -/

/-- A one-shot job that is not marked completed has never started on schedule. -/
def Job.Unused (s : State) (j : Job) : Prop :=
  j.reg.oneShot = true → j.status ≠ .completed → s.runs j.reg = 0

/-- The job can be written to disk or put back. -/
def Job.Good (s : State) (j : Job) : Prop := j.Unused s ∧ j.reg.id < s.nextId

def RunnerOk (s : State) : Prop := match s.runner with
  | .none | .retiring => True
  | .read j | .manual j | .decide j => s.disk = some j
  | .recorded j => s.disk = some { j with status := .completed } ∧ j.reg.oneShot = true ∧ s.runs j.reg = 0
  | .running _ => ∃ d, s.disk = some d ∧ (d.reg.oneShot = true → d.status = .completed)

def CliOk (s : State) : Prop := match s.cli with
  | .idle | .checkLoaded | .pause | .remove => True
  | .reread loaded => loaded = false → s.loaded = false
  | .replace new => new.Good s ∧ new.status = .active ∧
      (s.loaded = true → ∀ j, s.disk = some j → j.reg ≠ new.reg)
  | .save new prev => s.loaded = false ∧ s.plist = false ∧ new.Good s ∧ new.status = .active ∧
      ∀ p, prev = some p → p.Good s
  | .load prev => s.loaded = false ∧ s.plist = false ∧ (∀ p, prev = some p → p.Good s) ∧
      ∀ j, s.disk = some j → j.status = .active
  | .restore prev => s.loaded = false ∧ s.plist = false ∧ ∀ p, prev = some p → p.Good s
  | .reload => s.loaded = false ∧ s.plist = false ∧ ∀ j, s.disk = some j → j.status = .active
  | .savePaused | .delete => s.loaded = false ∧ s.plist = false

structure Inv (s : State) : Prop where
  once : ∀ r, r.oneShot = true → s.runs r ≤ 1
  fresh : ∀ r, s.nextId ≤ r.id → s.runs r = 0
  disk : ∀ j, s.disk = some j → j.Good s
  quiet : ∀ j, s.disk = some j → j.status = .paused → s.loaded = false ∧ s.plist = false
  unloaded : s.loaded = false → s.runner = .none
  runner : RunnerOk s
  cli : CliOk s

set_option maxHeartbeats 4000000 in
theorem inv_step {s s' : State} {e : Event} (h : Inv s) (hs : step s e = some s') : Inv s' := by
  obtain ⟨once, fresh, disk, quiet, unloaded, runner, cli⟩ := h
  cases e <;> simp only [step, unload] at hs <;> (repeat' split at hs) <;>
    simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
    constructor <;>
    simp only [RunnerOk, CliOk, Job.Good, Job.Unused, count] at * <;> grind

theorem reachable_inv {s : State} (h : Reachable s) : Inv s := by
  induction h with
  | init => constructor <;> simp [RunnerOk, CliOk]
  | step e _ hs ih => exact inv_step ih hs

/-! ## What users rely on -/

/-- A one-shot job starts on schedule at most once, whatever crashes or is replaced. -/
theorem one_shot_at_most_once {s : State} (h : Reachable s) (r : Reg) (hr : r.oneShot = true) :
    s.runs r ≤ 1 := (reachable_inv h).once r hr

/-- A paused job is not loaded, will not be loaded at login, and has no runner. -/
theorem paused_is_quiet {s : State} (h : Reachable s) {j : Job} (hd : s.disk = some j)
    (hp : j.status = .paused) : s.loaded = false ∧ s.plist = false ∧ s.runner = .none := by
  have i := reachable_inv h
  have q := i.quiet j hd hp
  exact ⟨q.1, q.2, i.unloaded q.1⟩

/-- A scheduled run only starts for the registered job, never while it is paused. A
one-shot job is marked completed first. -/
theorem scheduled_start {s s' : State} (h : Reachable s) {e : Event} (hs : step s e = some s')
    {r : Reg} (hr : s'.runs r ≠ s.runs r) :
    ∃ j, s.disk = some j ∧ j.reg = r ∧ j.status ≠ .paused ∧
      (r.oneShot = true → j.status = .completed) := by
  obtain ⟨_, _, _, _, _, runner, _⟩ := reachable_inv h
  cases e <;> simp only [step, unload] at hs <;> (repeat' split at hs) <;>
    simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
    simp_all only [RunnerOk, count] <;> grind

/-- The runner only marks a one-shot job completed when its time has come. -/
theorem recorded_when_due {s s' : State} {e : Event} (hs : step s e = some s') {j : Job}
    (h' : s'.runner = .recorded j) : s.runner = .recorded j ∨ s.due j.reg = true := by
  cases e <;> simp only [step, unload] at hs <;> (repeat' split at hs) <;>
    simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;> grind

/-- info: 'LaunchJob.Lifecycle.one_shot_at_most_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_shot_at_most_once

end LaunchJob.Lifecycle
