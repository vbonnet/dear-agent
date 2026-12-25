import MergeLoop.Glob

/-!
`globcheck` reads `pattern<TAB>path` lines on standard input and prints
`true` or `false` for each, using the reference glob semantics. The Go test
`TestLeanGlobVectors` drives it.
-/

def stripNewline (line : String) : String :=
  let cs := line.toList
  let cs := if cs.getLast? == some '\n' then cs.dropLast else cs
  let cs := if cs.getLast? == some '\r' then cs.dropLast else cs
  String.ofList cs

partial def loop (stdin stdout : IO.FS.Stream) : IO Unit := do
  let line ← stdin.getLine
  if line.isEmpty then return
  match (stripNewline line).splitOn "\t" with
  | [pattern, path] =>
    stdout.putStrLn (toString (MergeLoop.globMatch pattern path))
    loop stdin stdout
  | _ => throw <| IO.userError s!"expected pattern<TAB>path, got {repr line}"

def main : IO Unit := do
  let stdin ← IO.getStdin
  let stdout ← IO.getStdout
  loop stdin stdout
  stdout.flush
