/-! # Cron expressions

What an expression means, how it compiles to launchd entries, and a proof that the two
agree at every valid time. Daylight saving and `next` in schedule.go are not covered. -/
namespace LaunchJob.Cron

inductive Key | month | day | weekday | hour | minute
deriving DecidableEq, Repr

structure Time where
  (month day weekday hour minute : Nat)

def Time.get (t : Time) : Key → Nat
  | .month => t.month | .day => t.day | .weekday => t.weekday
  | .hour => t.hour | .minute => t.minute

def Time.Valid (t : Time) : Prop :=
  (1 ≤ t.month ∧ t.month < 13) ∧ (1 ≤ t.day ∧ t.day < 32) ∧ t.weekday < 7 ∧
  t.hour < 24 ∧ t.minute < 60

/-- One comma-separated item: the values lo, lo+step, ... up to hi. -/
structure Item where
  (lo hi step : Nat)

structure Field where
  star : Bool -- the text starts with "*"
  items : List Item

structure Expr where
  (minute hour dom month dow : Field)

/-! ## Specification -/

def Item.has (i : Item) (v : Nat) : Bool := i.lo ≤ v && v ≤ i.hi && (v - i.lo) % i.step == 0
def Field.has (f : Field) (v : Nat) : Bool := f.items.any (·.has v)
/-- Sunday is both 0 and 7. -/
def Field.hasDow (f : Field) (v : Nat) : Bool := f.has v || (v == 0 && f.has 7)

def Expr.dayMatches (e : Expr) (t : Time) : Bool :=
  if e.dom.star || e.dow.star then e.dom.has t.day && e.dow.hasDow t.weekday
  else e.dom.has t.day || e.dow.hasDow t.weekday

def Expr.matches (e : Expr) (t : Time) : Bool :=
  e.month.has t.month && e.dayMatches t && e.hour.has t.hour && e.minute.has t.minute

/-! ## Compiler, following calendarEntries in schedule.go -/

abbrev Values := Option (List Nat) -- none matches anything
abbrev Entry := List (Key × Nat)

def values (p : Nat → Bool) (min size : Nat) : Values :=
  let r := List.range' min size
  if r.all p then none else some (r.filter p)

def expand : List (Key × Values) → List Entry
  | [] => [[]]
  | (_, none) :: r => expand r
  | (k, some vs) :: r => vs.flatMap fun v => (expand r).map ((k, v) :: ·)

def compile (e : Expr) : Option (List Entry) :=
  let mi := values e.minute.has 0 60
  let h := values e.hour.has 0 24
  let d := values e.dom.has 1 31
  let mo := values e.month.has 1 12
  let w := values e.dow.hasDow 0 7
  let either := !e.dom.star && !e.dow.star
  let (d, w) := if either && (d.isNone || w.isNone) then (none, none) else (d, w)
  let mi := if mi.isNone && h.isNone && d.isNone && mo.isNone && w.isNone
    then some (List.range' 0 60) else mi
  let go := fun d w => expand [(.month, mo), (.day, d), (.weekday, w), (.hour, h), (.minute, mi)]
  if d.isSome && w.isSome then
    if either then some (go d none ++ go none w) else none
  else some (go d w)

/-- launchd: every key in the entry must equal the time; missing keys match anything. -/
def fires (es : List Entry) (t : Time) : Bool := es.any fun e => e.all fun (k, v) => t.get k == v

/-! ## Proof -/

def Values.has : Values → Nat → Bool
  | none, _ => true
  | some vs, v => vs.contains v

theorem values_has {p : Nat → Bool} {min size v : Nat} (h : min ≤ v ∧ v < min + size) :
    (values p min size).has v = p v := by
  unfold values
  have hm : v ∈ List.range' min size := by simp [List.mem_range'_1, h]
  by_cases ha : (List.range' min size).all p = true
  · have := List.all_eq_true.mp ha v hm
    simp [ha, Values.has, this]
  · rw [Bool.eq_iff_iff]
    simp [ha, Values.has, List.mem_filter]
    intro _; omega

theorem fires_append (a b : List Entry) (t : Time) : fires (a ++ b) t = (fires a t || fires b t) := by
  simp [fires]

theorem fires_expand (fs : List (Key × Values)) (t : Time) :
    fires (expand fs) t = fs.all fun (k, vs) => vs.has (t.get k) := by
  induction fs with
  | nil => simp [expand, fires]
  | cons f r ih =>
    obtain ⟨k, _ | vs⟩ := f
    · simpa [expand, Values.has] using ih
    · rw [Bool.eq_iff_iff] at ih ⊢
      simp only [List.all_cons, Bool.and_eq_true, ← ih]
      simp only [fires, expand, Values.has, List.any_eq_true, List.mem_flatMap, List.mem_map,
        List.contains_iff_mem]
      constructor
      · rintro ⟨_, ⟨v, hv, e, he, rfl⟩, h⟩
        simp only [List.all_cons, Bool.and_eq_true, beq_iff_eq] at h
        exact ⟨h.1 ▸ hv, e, he, h.2⟩
      · rintro ⟨hv, e, he, h⟩
        exact ⟨_, ⟨_, hv, e, he, rfl⟩, by simp [h]⟩

/-- Whenever an expression is accepted, launchd fires exactly when cron would. -/
theorem compile_correct (e : Expr) (es : List Entry) (t : Time) (ht : t.Valid)
    (h : compile e = some es) : fires es t = e.matches t := by
  obtain ⟨hmo, hd, hw, hh, hmi⟩ := ht
  have Mi := values_has (p := e.minute.has) (min := 0) (size := 60) (v := t.minute) (by omega)
  have H := values_has (p := e.hour.has) (min := 0) (size := 24) (v := t.hour) (by omega)
  have D := values_has (p := e.dom.has) (min := 1) (size := 31) (v := t.day) (by omega)
  have Mo := values_has (p := e.month.has) (min := 1) (size := 12) (v := t.month) (by omega)
  have W := values_has (p := e.dow.hasDow) (min := 0) (size := 7) (v := t.weekday) (by omega)
  have all60 : t.minute ∈ List.range' 0 60 := by simp [List.mem_range'_1, hmi]
  unfold compile at h
  unfold Expr.matches Expr.dayMatches
  rw [← Mi, ← H, ← D, ← Mo, ← W]
  clear Mi H D Mo W hmo hd hw hh
  generalize values e.minute.has 0 60 = mi at h ⊢
  generalize values e.hour.has 0 24 = h' at h ⊢
  generalize values e.dom.has 1 31 = d at h ⊢
  generalize values e.month.has 1 12 = mo at h ⊢
  generalize values e.dow.hasDow 0 7 = w at h ⊢
  cases hs1 : e.dom.star <;> cases hs2 : e.dow.star <;>
  cases d <;> cases w <;> cases mi <;> cases h' <;> cases mo <;>
    simp [hs1, hs2] at h <;> subst h <;>
    simp [fires_append, fires_expand, Values.has, Time.get, hmi, Bool.and_assoc,
      Bool.and_or_distrib_left, Bool.and_or_distrib_right] <;> grind

/-- info: 'LaunchJob.Cron.compile_correct' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms compile_correct

end LaunchJob.Cron
