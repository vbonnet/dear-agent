package ops

import (
	"slices"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

func cloneCreateString(value *string) *string {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

func cloneCreatePermissionPolicy(policy *manifest.PermissionPolicy) *manifest.PermissionPolicy {
	if policy == nil {
		return nil
	}
	clone := *policy
	clone.Sources = append([]string{}, policy.Sources...)
	clone.Explicit = append([]string{}, policy.Explicit...)
	clone.Allow = append([]string{}, policy.Allow...)
	clone.Targets = append([]manifest.PermissionPolicyTarget{}, policy.Targets...)
	return &clone
}

func cloneCreateSandboxConfig(sandbox *manifest.SandboxConfig) *manifest.SandboxConfig {
	if sandbox == nil {
		return nil
	}
	clone := *sandbox
	clone.ExtraAddDirs = append([]string{}, sandbox.ExtraAddDirs...)
	return &clone
}

func appendUniqueString(values []string, value string) []string {
	if slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}
