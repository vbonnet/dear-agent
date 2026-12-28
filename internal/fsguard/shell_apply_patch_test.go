package fsguard

import (
	"strings"
	"testing"
)

// Codex puts an apply_patch program on the shell's PATH. Run that way, an edit
// reaches only the Bash guard, with its targets hidden in the patch text.
func TestInspectCommand_ApplyPatchThroughShell(t *testing.T) {
	t.Parallel()
	const patch = "*** Begin Patch\n*** Add File: a.txt\n+it's here\n*** End Patch"
	g := &Guard{Home: "/home/u"}
	const worktree = "/home/u/worktrees/repo/branch"

	for _, command := range []string{
		"apply_patch '" + patch + "'",
		"apply_patch <<'EOF'\n" + patch + "\nEOF",
		"apply_patch 2>&1 <<'EOF'\n" + patch + "\nEOF",
		"\"apply_patch\" <<'EOF'\n" + patch + "\nEOF",
		"timeout 30 apply_patch <<'EOF'\n" + patch + "\nEOF",
		"if apply_patch <<'EOF'\n" + patch + "\nEOF\nthen echo ok; fi",
		"bash -lc \"apply_patch <<'EOF'\n" + patch + "\nEOF\"",
		"cd ~/src/repo; apply_patch <<EOF\n" + patch + "\nEOF",
		"cd ~/src/repo && apply_patch << EOF\n" + patch + "\nEOF",
		"true&&applypatch \"$PATCH\"",
		"cat change.patch | apply_patch",
		"cat change.patch |apply_patch 2>&1 | tail -5",
		"cat change.patch | apply_patch # note",
		"apply_patch >/dev/null < change.patch",
		"sudo -n timeout 30 apply_patch < change.patch",
		"while apply_patch < change.patch; do :; done",
		"/opt/codex/apply_patch < change.patch",
		"\\apply_patch < change.patch",
		"LANG=C exec apply_patch 0< change.patch",
		"/usr/bin/env apply_patch < change.patch",
		"command -p -- apply_patch < change.patch",
		"out=\"$(cat change.patch | apply_patch 2>&1)\"",
		"if true; then apply_patch < change.patch; fi",
		"echo ready\napply_patch $(cat change.patch)",
		"bash -c 'apply_patch < change.patch'",
		// The quotes that hold a substitution don't pair with a later quote.
		"echo \"$(date)\"; apply_patch < change.patch; echo \"done\"",
		"echo \"`date`\"; apply_patch < change.patch; echo \"done\"",
		"echo \"it's\"; apply_patch < change.patch; echo \"it's done\"",
		"echo \"$(cat \"a b.patch\" | apply_patch 2>&1)\"",
		// Text next to a substitution is checked too, though it can't run.
		"git commit -m \"Notes of $(date): run setup; apply_patch < change.patch\"",
		"echo \\\"; apply_patch < change.patch; echo \\\"",
	} {
		allowed, message := g.InspectCommand(command, worktree)
		if allowed || !strings.Contains(message, "apply_patch tool") {
			t.Errorf("InspectCommand(%q) = %t, %q; want a block that names the tool", command, allowed, message)
		}
	}

	for _, command := range []string{
		"grep -rn apply_patch internal",
		"grep -rn 'apply_patch' internal",
		"git log --grep=apply_patch",
		"go test -run ApplyPatch ./...",
		"cat apply_patch.md",
		"echo 'Example: run setup; apply_patch \"$PATCH\"'",
		"git commit -m \"Explain the tool\n\napply_patch < change.patch isn't checked.\"",
		"git commit -m \"Notes of $(date)\" -m \"Example: run setup; apply_patch < change.patch\"",
		"git commit -m \"Notes of $(date \"+%B (%Y)\")\" -m \"Example: run setup; apply_patch < change.patch\"",
		"command -v apply_patch",
		"if command -v apply_patch >/dev/null 2>&1; then echo ok; fi",
		"type apply_patch",
		"which apply_patch",
		"rg -n 'applypatch|apply_patch' internal | head",
		"grep -rnE '(apply_patch|applypatch)' internal",
		"sed -n 1,20p codex-rs/apply_patch/parser.rs",
		"cat > notes.md <<EOF\nHow a patch starts: *** Begin Patch\nEOF",
		"cat > notes.md <<EOF\napply_patch carries several files in one patch.\nEOF",
		"git commit -m 'Read Codex patches\n\napply_patch carries several files in one patch.'",
	} {
		if allowed, message := g.InspectCommand(command, worktree); !allowed {
			t.Errorf("InspectCommand(%q) blocked: %s", command, message)
		}
	}
}
