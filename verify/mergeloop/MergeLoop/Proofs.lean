import MergeLoop.Classify

/-!
# Proofs

Agents may rewrite anything in this file. What is claimed is fixed by
`MergeLoop/Statements.lean`, which a person owns: it defines the carve-out
condition and states the main theorem, so a weaker lemma here no longer
proves it.
-/

namespace MergeLoop

theorem policyBlock_ne_green (p : Policy) (pr : PR) : policyBlock p pr ≠ some .green := by
  unfold policyBlock
  repeat' split
  all_goals simp

theorem policyBlock_none {p : Policy} {pr : PR} (h : policyBlock p pr = none) :
    p.blockLabels.any pr.hasLabel = false ∧ pr.changedFilesError = "" ∧
    pr.changedFilesTruncated = false ∧ pr.touchesSensitive p.sensitiveGlobs = false ∧
    pr.reviewDecision ≠ "CHANGES_REQUESTED" := by
  unfold policyBlock at h
  split at h
  · simp at h
  · split at h
    · simp at h
    · split at h
      · simp at h
      · split at h
        · simp at h
        · split at h
          · simp at h
          · simp_all

theorem classify_green {p : Policy} {pr : PR} {attempts : Nat} {agentActive : Bool}
    (h : classify p pr attempts agentActive = .green) :
    pr.isDraft = false ∧ policyBlock p pr = none := by
  unfold classify at h
  split at h
  · simp at h
  · rename_i hdraft
    split at h
    · simp at h
    · cases hpb : policyBlock p pr with
      | some s =>
        rw [hpb] at h
        simp only at h
        exact absurd (h ▸ hpb) (policyBlock_ne_green p pr)
      | none =>
        refine ⟨?_, rfl⟩
        simp at hdraft
        exact hdraft.1

/-- A green PR never meets a carve-out condition, spelled out condition by
condition. `Statements.lean` restates this as `green_implies_carveOutClear`. -/
theorem classify_green_clear {p : Policy} {pr : PR} {attempts : Nat} {agentActive : Bool}
    (h : classify p pr attempts agentActive = .green) :
    pr.isDraft = false ∧
    p.blockLabels.any pr.hasLabel = false ∧
    pr.changedFilesError = "" ∧
    pr.changedFilesTruncated = false ∧
    pr.touchesSensitive p.sensitiveGlobs = false ∧
    pr.reviewDecision ≠ "CHANGES_REQUESTED" := by
  obtain ⟨hd, hpb⟩ := classify_green h
  obtain ⟨hl, he, ht, hs, hr⟩ := policyBlock_none hpb
  exact ⟨hd, hl, he, ht, hs, hr⟩

theorem segMatch_self : ∀ (s : List Char), s.all (· != '*') = true → segMatch s s = true
  | [], _ => by simp [segMatch]
  | c :: cs, h => by
    simp only [List.all_cons, Bool.and_eq_true, bne_iff_ne, ne_eq] at h
    rw [segMatch]
    simp [h.1, segMatch_self cs h.2]

theorem starstar_matches_all : ∀ (name : List String), segsMatch ["**"] name = true
  | [] => by simp [segsMatch]
  | n :: ns => by
    rw [segsMatch]
    simp [starstar_matches_all ns]

/-- A pattern `dir/**`, where `dir` is a literal segment, matches every path
under `dir`, and `dir` itself. -/
theorem dir_glob_covers (dir : String) (rest : List String)
    (hlit : dir.toList.all (· != '*') = true) (hne : dir ≠ "**") :
    segsMatch [dir, "**"] (dir :: rest) = true := by
  rw [segsMatch]
  simp [hne, segMatch_self _ hlit, starstar_matches_all]

end MergeLoop
