import MergeLoop.Proofs

/-!
# Pinned theorem statements

This file is owned by a person, not an agent. It pins what is proved, so an
agent that rewrites the proofs cannot also weaken the claims. The build fails
if a statement below changes, or if a proof starts to depend on `sorryAx` or
any axiom beyond Lean's standard three.

To change what is proved, change the definitions or theorems in
`MergeLoop/Proofs.lean` and update the expected output here in the same PR.
That PR touches a carve-out path, so a person merges it.
-/

namespace MergeLoop

/-- info: MergeLoop.green_implies_carveOutClear {p : Policy} {pr : PR} {attempts : Nat} {agentActive : Bool}
  (h : classify p pr attempts agentActive = State.green) : carveOutClear p pr -/
#guard_msgs in #check @green_implies_carveOutClear

/-- info: 'MergeLoop.green_implies_carveOutClear' depends on axioms: [propext] -/
#guard_msgs in #print axioms green_implies_carveOutClear

/-- info: MergeLoop.dir_glob_covers (dir : String) (rest : List String) (hlit : dir.toList.all fun x => x != '*' = true)
  (hne : dir ≠ "**") : segsMatch [dir, "**"] (dir :: rest) = true -/
#guard_msgs in #check @dir_glob_covers

/-- info: 'MergeLoop.dir_glob_covers' depends on axioms: [propext] -/
#guard_msgs in #print axioms dir_glob_covers

end MergeLoop
