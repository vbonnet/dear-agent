package harnessexec

import (
	"fmt"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
	"github.com/vbonnet/dear-agent/agm/internal/rbac"
)

// Seams for tests: the real gate writes under the user's home directory.
var (
	agyGateRoot      = agygate.DefaultRoot
	agyUserHooksPath = agygate.UserHooksPath
)

// installAgyPermissionGate writes the session's gate policy for every AGY
// launch and, when the launch bypasses AGY's prompts, registers AGM's
// PreToolUse gate in AGY's user-level hooks. Any failure stops the launch, so
// AGM never starts AGY without prompts and without the gate.
func installAgyPermissionGate(launch AgyLaunch, executable string) error {
	root, err := agyGateRoot()
	if err != nil {
		return err
	}
	allow := launch.PermissionAllow
	if allow == nil {
		allow = rbac.DefaultPermissions
	}
	if _, err := agygate.EnsurePolicy(root, launch.SessionName, launch.Permission, allow); err != nil {
		return fmt.Errorf("prepare AGY permission gate: %w", err)
	}
	if !agygate.BypassMode(launch.Permission) {
		return nil
	}
	hooksFile, err := agyUserHooksPath()
	if err != nil {
		return err
	}
	if err := agygate.EnsureUserHook(hooksFile, executable); err != nil {
		return fmt.Errorf("prepare AGY permission gate: %w", err)
	}
	return nil
}

// guardAgyBypassLaunch refuses an AGY launch that skips AGY's own prompts
// unless AGM's permission gate is in place for it. Other modes pass through.
func guardAgyBypassLaunch(sessionName, mode string) error {
	if !agygate.BypassMode(mode) {
		return nil
	}
	if err := verifyAgyPermissionGate(sessionName, mode); err != nil {
		return fmt.Errorf("refusing to launch AGY without prompts: %w", err)
	}
	return nil
}

// verifyAgyPermissionGate re-checks, inside the private executor and right
// before exec, that the gate the preparer installed is still in place for
// this exact session, mode and agm binary.
func verifyAgyPermissionGate(sessionName, mode string) error {
	root, err := agyGateRoot()
	if err != nil {
		return err
	}
	policy, err := agygate.LoadPolicy(root, sessionName)
	if err != nil {
		return err
	}
	if !policy.Gated || policy.Mode != mode {
		return fmt.Errorf("agy permission gate policy does not cover mode %q", mode)
	}
	executable, err := resolvePrivateExecutable()
	if err != nil {
		return fmt.Errorf("resolve AGM private executor: %w", err)
	}
	hooksFile, err := agyUserHooksPath()
	if err != nil {
		return err
	}
	return agygate.VerifyUserHook(hooksFile, executable)
}
