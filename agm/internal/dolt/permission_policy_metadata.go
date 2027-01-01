package dolt

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// permissionPolicyKey holds the session's resolved allowlist in the metadata
// document. Resume rebuilds the harness permission gate from it.
const permissionPolicyKey = "permission_policy"

func withPermissionPolicyMetadata(metadata map[string]any, policy *manifest.PermissionPolicy) map[string]any {
	if policy != nil {
		metadata[permissionPolicyKey] = policy
	}
	return metadata
}

// applyPermissionPolicyMetadata fails on a record it cannot read, because a
// session without a policy gets AGM's defaults, which can allow more.
func applyPermissionPolicyMetadata(session *manifest.Manifest, metadata map[string]any) error {
	raw, ok := metadata[permissionPolicyKey]
	if !ok {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("failed to marshal permission policy metadata: %w", err)
	}
	var policy *manifest.PermissionPolicy
	if err := json.Unmarshal(encoded, &policy); err != nil {
		return fmt.Errorf("failed to unmarshal permission policy metadata: %w", err)
	}
	if policy == nil {
		return errors.New("permission policy metadata is null, which AGM never writes")
	}
	session.PermissionPolicy = policy
	return nil
}
