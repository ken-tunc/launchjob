import LaunchJob.Cron

/-! Reads and prints cron expressions, for comparison with parseCron in schedule.go.
Nothing here is proved. -/
namespace LaunchJob.Cron

def value (min max : Nat) (names : List String) (s : String) : Option Nat :=
  match names.findIdx? (· == s) with
  | some i => some (min + i)
  | none => do
    guard (s ≠ "" && s.all Char.isDigit); let n ← s.toNat?
    guard (min ≤ n && n ≤ max); pure n

def item (min max : Nat) (names : List String) (s : String) : Option Item := do
  let (rng, step) ← match s.splitOn "/" with
    | [r] => some (r, none)
    | [r, st] => do guard (st ≠ "" && st.all Char.isDigit); let n ← st.toNat?; guard (n ≥ 1); pure (r, some n)
    | _ => none
  if rng == "*" then return ⟨min, if max == 7 then 6 else max, step.getD 1⟩
  match rng.splitOn "-" with
  | [a] => do
    let lo ← value min max names a
    if step.isSome && max == 7 then none
    return ⟨lo, if step.isSome then max else lo, step.getD 1⟩
  | [a, b] => do
    let lo ← value min max names a; let hi ← value min max names b
    guard (lo ≤ hi); return ⟨lo, hi, step.getD 1⟩
  | _ => none

def field (min max : Nat) (names : List String) (s : String) : Option Field := do
  return ⟨s.startsWith "*", ← (s.splitOn ",").mapM (item min max names)⟩

def expr (s : String) : Option Expr := do
  let [a, b, c, d, e] := (s.toLower.splitOn " ").filter (· ≠ "") | none
  return ⟨← field 0 59 [] a, ← field 0 23 [] b, ← field 1 31 [] c,
    ← field 1 12 ["jan","feb","mar","apr","may","jun","jul","aug","sep","oct","nov","dec"] d,
    ← field 0 7 ["sun","mon","tue","wed","thu","fri","sat"] e⟩

def monthDays (m : Nat) : Nat := if m == 2 then 29 else if [4,6,9,11].contains m then 30 else 31

def everFires (e : Expr) : Bool :=
  (List.range' 0 60).any e.minute.has && (List.range' 0 24).any e.hour.has &&
  (List.range' 1 12).any fun m => e.month.has m && (List.range' 1 (monthDays m)).any fun d =>
    (List.range 7).any fun w => e.dayMatches ⟨m, d, w, 0, 0⟩

def keyName : Key → String
  | .month => "Month" | .day => "Day" | .weekday => "Weekday" | .hour => "Hour" | .minute => "Minute"

def entryText (e : Entry) : String := ",".intercalate (e.map fun (k, v) => s!"{keyName k}={v}")

/-- The entries of one expression, or "reject". -/
def answer (s : String) : String :=
  match expr s with
  | none => "reject"
  | some e => match compile e with
    | none => "reject"
    | some es => if everFires e && es.length ≤ 2000 then ";".intercalate (es.map entryText) else "reject"

end LaunchJob.Cron
