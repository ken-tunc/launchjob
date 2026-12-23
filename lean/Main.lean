import LaunchJob

/-! Answers questions from spec_test.go, one line at a time. -/
open LaunchJob

partial def cron (input output : IO.FS.Stream) : IO Unit := do
  let line ← input.getLine
  unless line.isEmpty do
    output.putStrLn (Cron.answer line.trimAscii.toString)
    cron input output

/-- An empty line starts a new script. -/
partial def lifecycle (input output : IO.FS.Stream) (m : Lifecycle.Sim) : IO Unit := do
  let line ← input.getLine
  unless line.isEmpty do
    let line := line.trimAscii.toString
    if line.isEmpty then
      output.putStrLn ""
      lifecycle input output {}
    else match m.line (line.splitOn " ") with
      | some (m, ok) =>
        output.putStrLn (m.describe ok)
        lifecycle input output m
      | none => throw (IO.userError s!"invalid line: {line}")

def main (args : List String) : IO UInt32 := do
  let input ← IO.getStdin
  let output ← IO.getStdout
  match args with
  | ["cron"] => cron input output; return 0
  | ["lifecycle"] => lifecycle input output {}; return 0
  | _ => IO.eprintln "usage: spec cron|lifecycle"; return 2
