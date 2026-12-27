/-!
# Glob semantics for merge-loop carve-out paths

This is the reference meaning of the patterns in
`internal/mergeloop.DefaultSensitiveGlobs`. It is written to be read, not to
mirror the Go algorithm: `*` matches any run of characters inside one path
segment, and a whole segment `**` matches any number of segments, including
none. The Go matcher is checked against this definition by
`TestLeanGlobVectors` in `internal/mergeloop`.
-/

namespace MergeLoop

/-- One path segment against one pattern segment, where `*` matches any run
of characters (including none) and every other character matches itself. -/
def segMatch : List Char → List Char → Bool
  | [], s => s.isEmpty
  | p :: ps, s =>
    if p == '*' then
      match s with
      | [] => segMatch ps []
      | c :: cs => segMatch ps (c :: cs) || segMatch (p :: ps) cs
    else
      match s with
      | [] => false
      | c :: cs => p == c && segMatch ps cs
termination_by ps s => ps.length + s.length

/-- A path, split into segments, against a pattern split into segments. A
pattern segment `**` matches any number of path segments, including none. -/
def segsMatch : List String → List String → Bool
  | [], name => name.isEmpty
  | p :: ps, name =>
    if p == "**" then
      match name with
      | [] => segsMatch ps []
      | n :: ns => segsMatch ps (n :: ns) || segsMatch (p :: ps) ns
    else
      match name with
      | [] => false
      | n :: ns => segMatch p.toList n.toList && segsMatch ps ns
termination_by ps name => ps.length + name.length

/-- Whether `path` matches `pattern`, both split on `/` the way Go's
`strings.Split` does. -/
def globMatch (pattern path : String) : Bool :=
  segsMatch (pattern.splitOn "/") (path.splitOn "/")

-- Spot checks, evaluated at build time.
#guard globMatch "**/auth/**" "internal/auth/token.go"
#guard globMatch "**/auth/**" "auth"
#guard globMatch "infra/**" "infra/modules/net/main.tf"
#guard globMatch "**/*.tf" "infra/main.tf"
#guard globMatch "**/ratelimiter*.go" "agm/internal/gateway/ratelimiter.go"
#guard globMatch "AGENTS.md" "AGENTS.md"
#guard !globMatch "AGENTS.md" "docs/AGENTS.md"
#guard !globMatch "**/auth/**" "internal/oauth/token.go"
#guard !globMatch "cmd/safe-merge/**" "cmd/relocated/main.go"

end MergeLoop
