import MergeLoop.Glob

/-!
# Model of the merge-loop classifier

A model of `internal/mergeloop.Policy.Classify`, keeping only what decides the
state. Reasons, PR numbers and titles are left out. The check order follows the
Go code and ADR-029.
-/

namespace MergeLoop

/-- The normalized outcome of one status check. -/
inductive Verdict where
  | pending
  | pass
  | fail
  deriving DecidableEq, Repr

/-- A status check on the PR head. Only required checks count. -/
structure Check where
  verdict : Verdict
  required : Bool
  deriving Repr

/-- The fields of a pull request that classification reads. -/
structure PR where
  isDraft : Bool
  mergeable : String
  mergeStateStatus : String
  reviewDecision : String
  labels : List String
  checks : List Check
  checkProjectionError : String
  /-- Whether `checkProjectionError` is a permanent policy error. The Go code
  decides this by matching error text; the model takes the answer as given. -/
  checkProjectionPermanent : Bool
  changedFiles : List String
  changedFilesTruncated : Bool
  changedFilesError : String

/-- The classification thresholds. -/
structure Policy where
  blockLabels : List String
  abandonLabels : List String
  sensitiveGlobs : List String
  maxAgentAttempts : Nat

/-- The state a PR is in for one tick of the loop. -/
inductive State where
  | draft
  | abandoned
  | blockedPolicy
  | agentInFlight
  | conflicted
  | behind
  | ciFailing
  | ciPending
  | green
  deriving DecidableEq, Repr

/-- Case-insensitive label match. -/
def PR.hasLabel (pr : PR) (want : String) : Bool :=
  pr.labels.any (fun l => l.toLower == want.toLower)

/-- Whether any changed path matches any sensitive glob. -/
def PR.touchesSensitive (pr : PR) (globs : List String) : Bool :=
  pr.changedFiles.any (fun f => globs.any (fun g => globMatch g f))

/-- Required checks collapsed to one verdict: any failure fails, else any
pending is pending, else pass. -/
def PR.requiredVerdict (pr : PR) : Verdict :=
  let required := pr.checks.filter (·.required)
  if required.any (·.verdict == .fail) then .fail
  else if required.any (·.verdict == .pending) then .pending
  else .pass

def Policy.maxAttempts (p : Policy) : Nat :=
  if p.maxAgentAttempts == 0 then 2 else p.maxAgentAttempts

/-- Human-only blocks, and the pending stop when the file list is unreadable. -/
def policyBlock (p : Policy) (pr : PR) : Option State :=
  if p.blockLabels.any pr.hasLabel then some .blockedPolicy
  else if pr.changedFilesError != "" then some .ciPending
  else if pr.changedFilesTruncated then some .blockedPolicy
  else if pr.touchesSensitive p.sensitiveGlobs then some .blockedPolicy
  else if pr.reviewDecision == "CHANGES_REQUESTED" then some .blockedPolicy
  else none

/-- The model of `Policy.Classify`. -/
def classify (p : Policy) (pr : PR) (attempts : Nat) (agentActive : Bool) : State :=
  if pr.isDraft || pr.mergeStateStatus == "DRAFT" then .draft
  else if p.abandonLabels.any pr.hasLabel then .abandoned
  else match policyBlock p pr with
    | some s => s
    | none =>
      if agentActive then .agentInFlight
      else if pr.mergeable == "CONFLICTING" || pr.mergeStateStatus == "DIRTY" then .conflicted
      else if pr.mergeStateStatus == "BEHIND" then .behind
      else if pr.checkProjectionError != "" then
        (if pr.checkProjectionPermanent then .blockedPolicy else .ciPending)
      else match pr.requiredVerdict with
        | .fail => if attempts ≥ p.maxAttempts then .abandoned else .ciFailing
        | .pending => .ciPending
        | .pass => if pr.mergeable == "UNKNOWN" then .ciPending else .green

end MergeLoop
