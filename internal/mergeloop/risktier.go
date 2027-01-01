package mergeloop

// RiskTier says how much scrutiny a change gets and who merges it. It is the
// one scale shared by the merge loop, safe-pr and Wayfinder; its meaning is
// defined by docs/policies/autonomous-merge.ai.md. The policy's third tier,
// exploration, is work that never asks to merge, so nothing here returns it.
type RiskTier string

const (
	// TierRoutine is a change its authoring agent may merge once every gate
	// passes.
	TierRoutine RiskTier = "routine"
	// TierCritical is a change only a human marks ready and merges.
	TierCritical RiskTier = "critical"
)

// TierForPaths returns the tier of a change to the given paths and, for a
// critical one, the path and pattern that make it so. Callers that cannot list
// every changed path must treat the change as critical themselves.
func (p Policy) TierForPaths(paths []string) (RiskTier, string) {
	for _, path := range paths {
		for _, glob := range p.SensitiveGlobs {
			if matchGlob(glob, path) {
				return TierCritical, "touches sensitive path " + path + " (matches " + glob + ")"
			}
		}
	}
	return TierRoutine, ""
}
