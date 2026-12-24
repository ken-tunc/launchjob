import LaunchJob.Lifecycle

namespace LaunchJob.Lifecycle

/-! ## The invariant -/

/-- A one-shot job that is not marked completed has never started on schedule. -/
def Job.Unused (s : State) (j : Job) : Prop :=
  j.reg.oneShot = true → j.status ≠ .completed → s.runs j.reg = 0

/-- The job can be written to disk or put back. -/
def Job.Good (s : State) (j : Job) : Prop := j.Unused s ∧ j.reg.id < s.nextId

/-- launchd has the job if it is active, now and after the next login. -/
def Registered (s : State) : Prop :=
  ∀ j, s.disk = some j → j.status = .active → s.loaded = true ∧ s.plist = true

def RunnerOk (s : State) : Prop := match s.runner with
  | .none => True
  | .retiring => ∀ j, s.disk = some j → j.status = .completed
  | .read j | .manual j | .decide j => s.disk = some j
  | .recorded j => s.disk = some { j with status := .completed } ∧ j.reg.oneShot = true ∧ s.runs j.reg = 0
  | .running j => ∃ d, s.disk = some d ∧ d.reg = j.reg ∧ (d.reg.oneShot = true → d.status = .completed)

def Goal.Ok (s : State) : Goal → Prop
  | .replace new => new.Good s ∧ new.status = .active ∧ ∀ j, s.disk = some j → j.reg ≠ new.reg
  | .resume | .pause | .remove => True

/-- What holds while a process that has the lock is about to do `c`. -/
def CliOk (s : State) (c : Cli) : Prop := match c with
  | .idle | .waiting _ => False
  | .checkLoaded | .pause | .remove | .run => True
  | .unload g => g.Ok s
  | .bootout g => g.Ok s ∧ s.plist = false
  | .reread true => Registered s
  | .reread false => s.loaded = false ∧ s.plist = false
  | .readPrev new => s.loaded = false ∧ s.plist = false ∧ new.Good s ∧ new.status = .active
  | .save new prev => s.loaded = false ∧ s.plist = false ∧ new.Good s ∧ new.status = .active ∧
      ∀ p, prev = some p → p.Good s
  | .load prev => s.loaded = false ∧ s.plist = false ∧ s.request = none ∧
      (∀ p, prev = some p → p.Good s) ∧ ∀ j, s.disk = some j → j.status = .active
  | .restore prev => s.loaded = false ∧ s.plist = false ∧ s.request = none ∧
      ∀ p, prev = some p → p.Good s
  | .reload => s.loaded = false ∧ s.plist = false ∧ ∀ j, s.disk = some j → j.status = .active
  | .rereadPaused | .delete => s.loaded = false ∧ s.plist = false
  | .savePaused j => s.loaded = false ∧ s.plist = false ∧ s.disk = some j ∧ j.status = .active
  | .runLoaded j | .request j => ∃ d, s.disk = some d ∧ d.reg = j.reg

/-- What holds whatever the CLI is doing. -/
structure Shared (s : State) : Prop where
  once : ∀ r, r.oneShot = true → s.runs r ≤ 1
  fresh : ∀ r, s.nextId ≤ r.id → s.runs r = 0
  disk : ∀ j, s.disk = some j → j.Good s
  quiet : ∀ j, s.disk = some j → j.status = .paused → s.loaded = false ∧ s.plist = false
  unloaded : s.loaded = false → s.runner = .none
  runner : RunnerOk s
  requested : ∀ r, s.request = some r → ∃ j, s.disk = some j ∧ j.reg = r

/-- Only the process with the lock is past `waiting`. -/
structure Turns (s : State) : Prop where
  holder : ∀ p, s.lock = some p → CliOk s (s.cli p)
  others : ∀ p, s.lock ≠ some p → s.cli p = .idle ∨ ∃ c, s.cli p = .waiting c

structure Inv (s : State) : Prop extends Shared s, Turns s

/-! ### The CLI -/

/-- `CliOk` is only about what the processes share. -/
theorem cliOk_iff {s : State} {cli : Nat → Cli} {lock : Option Nat} (c : Cli) :
    CliOk { s with cli, lock } c ↔ CliOk s c := by cases c <;> exact Iff.rfl

theorem turns_goto {s : State} {p : Nat} {next : Cli} (hl : s.lock = some p)
    (others : ∀ q, s.lock ≠ some q → s.cli q = .idle ∨ ∃ c, s.cli q = .waiting c)
    (hc : CliOk s next) : Turns (s.goto p next) := by
  constructor <;> intro q hq <;> simp only [State.goto, setCli] at hq ⊢
  · have : q = p := by grind
    simpa only [this, ite_true] using (cliOk_iff next).2 hc
  · grind

theorem turns_done {s : State} {p : Nat} (hl : s.lock = some p)
    (others : ∀ q, s.lock ≠ some q → s.cli q = .idle ∨ ∃ c, s.cli q = .waiting c) :
    Turns (s.done p) := by
  constructor <;> intro q hq <;> simp only [State.done, setCli] at hq ⊢
  · simp [hl] at hq
  · split
    · exact .inl rfl
    · exact others q (by rw [hl]; grind)

/-- A process that takes a step has the lock. -/
theorem lock_of_cliStep {s s' : State} {p : Nat} {ok : Bool} (h : Turns s)
    (hs : cliStep s p ok (s.cli p) = some s') : s.lock = some p := by
  rcases Decidable.em (s.lock = some p) with hl | hl
  · exact hl
  · rcases h.others p hl with hc | ⟨_, hc⟩ <;> simp [hc, cliStep] at hs

theorem cliStep_runner {s s' : State} {p : Nat} {ok : Bool} {c : Cli}
    (hs : cliStep s p ok c = some s') : s'.runner = s.runner ∧ s'.runs = s.runs := by
  cases c <;> simp only [cliStep, Goal.next] at hs <;> (repeat' split at hs) <;>
    simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;> exact ⟨rfl, rfl⟩

set_option maxHeartbeats 4000000 in
theorem inv_cliStep {s s' : State} {p : Nat} {ok : Bool} (h : Inv s)
    (hs : cliStep s p ok (s.cli p) = some s') : Inv s' := by
  have hl := lock_of_cliStep h.toTurns hs
  have hc := h.holder p hl
  have others := h.others
  obtain ⟨once, fresh, disk, quiet, unloaded, runner, requested⟩ := h.toShared
  clear h
  generalize s.cli p = c at hs hc
  cases c <;> simp only [cliStep] at hs <;> (repeat' split at hs) <;>
    simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
    (try rename Goal => g; cases g) <;> (try simp only [Goal.next]) <;>
    refine ⟨?_, by first
      | exact turns_done hl others
      | exact turns_goto hl others (by simp only [RunnerOk, CliOk, Goal.Ok, Registered, State.kept, Job.Good, Job.Unused] at * <;> grind)⟩ <;>
    constructor <;>
    simp only [RunnerOk, CliOk, Goal.Ok, Registered, State.kept, Job.Good, Job.Unused, State.goto, State.done] at * <;> grind

/-! ### Every event -/

set_option maxHeartbeats 4000000 in
theorem inv_step {s s' : State} {e : Event} (h : Inv s) (hs : step s e = some s') : Inv s' := by
  cases e with
  | cli p ok => exact inv_cliStep h hs
  | command p c =>
    obtain ⟨⟨once, fresh, disk, quiet, unloaded, runner, requested⟩, holder, others⟩ := h
    simp only [step] at hs
    split at hs <;> simp only [Option.some.injEq, reduceCtorEq] at hs
    subst hs
    refine ⟨⟨once, fresh, disk, quiet, unloaded, runner, requested⟩, ?_, ?_⟩ <;>
      intro q hq <;> simp only [State.goto, setCli] at hq ⊢ <;> split
    · have := holder q hq
      simp_all [CliOk]
    · exact (cliOk_iff _).2 (holder q hq)
    · exact .inr ⟨c, rfl⟩
    · exact others q hq
  | cliKill p =>
    obtain ⟨⟨once, fresh, disk, quiet, unloaded, runner, requested⟩, holder, others⟩ := h
    simp only [step, Option.some.injEq] at hs
    subst hs
    refine ⟨⟨once, fresh, disk, quiet, unloaded, runner, requested⟩, ?_, ?_⟩ <;>
      intro q hq <;> simp only [State.done, setCli] at hq ⊢ <;>
      by_cases hp : q = p <;> simp only [hp, ite_true, ite_false]
    · grind
    · exact (cliOk_iff _).2 (holder q (by grind))
    · exact .inl trivial
    · exact others q (by grind)
  | lock p =>
    obtain ⟨⟨once, fresh, disk, quiet, unloaded, runner, requested⟩, holder, others⟩ := h
    simp only [step] at hs
    (repeat' split at hs) <;> simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
      refine ⟨?_, turns_goto rfl (fun q _ => others q (by simp_all)) ?_⟩ <;>
      first
      | (constructor <;>
          simp only [RunnerOk, Job.Good, Job.Unused, State.goto] at * <;> grind)
      | (simp only [CliOk, Goal.Ok, Job.Good, Job.Unused] at *; grind)
  | reboot =>
    obtain ⟨⟨once, fresh, disk, quiet, unloaded, runner, requested⟩, _, _⟩ := h
    simp only [step, Option.some.injEq] at hs
    subst hs
    refine ⟨?_, by simp, by simp⟩
    constructor <;> simp only [RunnerOk, Job.Good, Job.Unused] at * <;> grind
  | _ =>
    obtain ⟨⟨once, fresh, disk, quiet, unloaded, runner, requested⟩, holder, others⟩ := h
    simp only [step] at hs <;> (repeat' split at hs) <;>
      simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
      refine ⟨by
        constructor <;> simp only [RunnerOk, Job.Good, Job.Unused, count] at * <;> grind, fun q hq => ?_, others⟩ <;>
      have hc := holder q hq <;>
      clear holder others <;>
      simp only at hc ⊢ <;>
      generalize s.cli q = c at hc ⊢ <;>
      cases c <;> simp only [RunnerOk, CliOk, Goal.Ok, Registered, Job.Good, Job.Unused, count] at * <;> grind

theorem reachable_inv {s : State} (h : Reachable s) : Inv s := by
  induction h with
  | init => refine ⟨?_, ?_⟩ <;> constructor <;> simp [RunnerOk]
  | step e _ hs ih => exact inv_step ih hs

/-! ## What users rely on

All of it holds however many commands change the job at once. -/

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
  have runner := (reachable_inv h).runner
  cases e with
  | cli => simp [(cliStep_runner hs).2] at hr
  | _ =>
    simp only [step, State.goto, State.done] at hs <;> (repeat' split at hs) <;>
      simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
      simp_all only [RunnerOk, count] <;> grind

/-- The runner only marks a one-shot job completed when its time has come. -/
theorem recorded_when_due {s s' : State} {e : Event} (hs : step s e = some s') {j : Job}
    (h' : s'.runner = .recorded j) : s.runner = .recorded j ∨ s.due j.reg = true := by
  cases e with
  | cli => exact .inl ((cliStep_runner hs).1 ▸ h')
  | _ =>
    simp only [step, State.goto, State.done] at hs <;> (repeat' split at hs) <;>
      simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;> grind

/-- `launchjob run` only runs the registration that it looked at, never one that has
replaced it since. -/
theorem manual_is_requested {s s' : State} (h : Reachable s) (hs : step s .take = some s') {j : Job}
    (h' : s'.runner = .manual j) : s.request = some j.reg := by
  have i := reachable_inv h
  have runner := i.runner
  have requested := i.requested
  simp only [step] at hs
  split at hs <;> simp only [Option.some.injEq, reduceCtorEq] at hs
  subst hs
  simp only [RunnerOk, *] at runner
  cases hq : s.request with
  | none => simp [hq] at h'
  | some r =>
    obtain ⟨d, hd, rfl⟩ := requested r hq
    simp [hq] at h'
    grind

/-! ### An active job does not disappear -/

/-- What can take an active job away from launchd: the process that changes it dies or gives
up between the unload and the end of the command, or launchd refuses to load the job and
then also the one that it is meant to replace. -/
def Disturbs (s : State) : Event → Prop
  | .cliKill p => s.lock = some p ∧ (s.cli p).changing = true
  | .reboot => ∃ p, s.lock = some p ∧ (s.cli p).changing = true
  | .cli p ok => s.cli p = .reload ∧ ok = false
  | _ => False

/-- `s'` follows from `s` by events that disturb nothing. -/
inductive Undisturbed (s : State) : State → Prop
  | refl : Undisturbed s s
  | step {t t'} (e : Event) : Undisturbed s t → step t e = some t' → ¬ Disturbs t e → Undisturbed s t'

/-- An active job is registered, except while a command is replacing, pausing, resuming or
removing it. -/
def Safe (s : State) : Prop := (∃ p, s.lock = some p ∧ (s.cli p).changing = true) ∨ Registered s

/-- Whatever has gone wrong before, a command that ends by itself leaves an active job
registered. So `add` or `resume` repairs a job that launchd has lost. `run` changes nothing. -/
theorem registered_after_command {s s' : State} (h : Reachable s) {p : Nat} {ok : Bool}
    (hs : step s (.cli p ok) = some s') (done : s'.lock = none)
    (hd : ¬ Disturbs s (.cli p ok)) (hrun : s.cli p ≠ .run ∧ ∀ j, s.cli p ≠ .runLoaded j ∧ s.cli p ≠ .request j) :
    Registered s' := by
  have i := reachable_inv h
  have hl := lock_of_cliStep i.toTurns hs
  have hc := i.holder p hl
  simp only [Disturbs] at hd
  simp only [step] at hs
  generalize s.cli p = c at hs hc hd hrun
  cases c <;> simp only [cliStep] at hs <;> (repeat' split at hs) <;>
    simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
    simp only [CliOk, Registered, State.kept, State.goto, State.done] at * <;> grind

theorem safe_step {s s' : State} (h : Reachable s) (safe : Safe s) {e : Event}
    (hs : step s e = some s') (hd : ¬ Disturbs s e) : Safe s' := by
  have i := reachable_inv h
  cases e with
  | cli p ok =>
    have hl := lock_of_cliStep i.toTurns hs
    have hc := i.holder p hl
    simp only [Disturbs] at hd
    simp only [step] at hs
    simp only [Safe, hl, Option.some.injEq, exists_eq_left'] at safe
    generalize s.cli p = c at hs hc hd safe
    cases c <;> simp only [cliStep] at hs <;> (repeat' split at hs) <;>
      simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
      (try rename Goal => g; cases g) <;>
      simp only [Safe, Goal.next, CliOk, Registered, State.kept, State.goto, State.done, setCli,
        Cli.changing] at * <;> grind
  | _ =>
    obtain ⟨⟨_, _, _, quiet, unloaded, runner, _⟩, holder, others⟩ := i
    simp only [step] at hs <;> (repeat' split at hs) <;>
      simp only [Option.some.injEq, reduceCtorEq] at hs <;> subst hs <;>
      simp only [Safe, Disturbs, RunnerOk, Registered, State.goto, State.done, setCli] at * <;>
      grind [Cli.changing]

theorem safe_undisturbed {s s' : State} (h : Reachable s) (start : Safe s)
    (path : Undisturbed s s') : Safe s' := by
  have : Reachable s' ∧ Safe s' := by
    induction path with
    | refl => exact ⟨h, start⟩
    | step e _ hs hd ih => exact ⟨.step e ih.1 hs, safe_step ih.1 ih.2 hs hd⟩
  exact this.2

/-- An active job is loaded and comes back at login, however many commands, runs, crashes of
the runner and reboots there are, as long as nothing in `Disturbs` happens and no command is
changing the job. It is enough to start without a job, or after a command that
`registered_after_command` is about. -/
theorem active_stays_registered {s s' : State} (h : Reachable s) (start : Registered s)
    (path : Undisturbed s s') (idle : s'.lock = none) {j : Job} (hd : s'.disk = some j)
    (active : j.status = .active) : s'.loaded = true ∧ s'.plist = true := by
  rcases safe_undisturbed h (.inr start) path with ⟨_, hp, _⟩ | hr
  · simp [idle] at hp
  · exact hr j hd active

/-! Each event in `Disturbs` is there for a reason: it can leave an active job that launchd
does not have, or forgets at the next login. -/

/-- The status, `loaded` and `plist` after a new job is added and `es` happen. -/
def afterAdd (es : List Event) : Option (Option Status × Bool × Bool) :=
  let add : List Event := [.command 0 (.add false), .lock 0] ++ .replicate 5 (.cli 0 true)
  ((add ++ es).foldlM step ({} : State)).map fun s => (s.disk.map (·.status), s.loaded, s.plist)

example : afterAdd [] = some (some .active, true, true) := rfl
example : afterAdd [.command 1 .pause, .lock 1, .cli 1 true, .cli 1 true, .cliKill 1]
    = some (some .active, true, false) := rfl
example : afterAdd [.command 1 .pause, .lock 1, .cli 1 true, .cli 1 true, .reboot]
    = some (some .active, false, false) := rfl
example : afterAdd ([.command 1 (.add false), .lock 1] ++ .replicate 4 (.cli 1 true) ++
    [.cli 1 false, .cli 1 true, .cli 1 false]) = some (some .active, false, false) := rfl

/-- info: 'LaunchJob.Lifecycle.one_shot_at_most_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_shot_at_most_once

/-- info: 'LaunchJob.Lifecycle.active_stays_registered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms active_stays_registered

end LaunchJob.Lifecycle
