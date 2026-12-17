package auth

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
)

// securityBinary is the absolute path to the system keychain tool.
const securityBinary = "/usr/bin/security"

// securityStdinLineLimit bounds the command line fed to `security -i`, whose
// interactive reader uses a fixed 4 KiB line buffer. The margin matches the
// Claude Code CLI, which applies the same limit before choosing stdin. A
// credential blob is a few hundred bytes, so the fallback below is reached only
// by a pathological payload.
const securityStdinLineLimit = 4096 - 64

// keychainQuotablePattern admits identity values that can sit inside a double
// quoted `security -i` argument with no escaping. The CLI-derived service and
// account always match; anything else (a quote, backslash or newline) could
// split or inject an interactive command, so it never reaches stdin.
var keychainQuotablePattern = regexp.MustCompile(`^[A-Za-z0-9 ._-]+$`)

// Write upserts the credential item.
//
// The payload is hex-encoded and stored via -X because that is how the CLI
// stores it: writing the JSON as a plaintext -w argument produces an item the
// CLI reads back as garbage.
//
// Hex encoding is not a confidentiality measure, so the payload must stay out
// of the argument vector, where any local process can read it from the process
// list (CWE-214). The command is therefore fed to `security -i` on stdin, the
// same route the Claude Code CLI takes, and the item is read back to confirm
// the upsert landed, because interactive mode does not reliably surface a
// failed command through its exit status.
//
// Only when that route cannot be used (an oversized payload or an identity
// that cannot be quoted safely) or does not verify does Write fall back to the
// argv form. The fallback keeps the CLI's store converged, which is the point
// of this change, at the cost of the exposure the stdin route avoids.
func (k KeychainStore) Write(ctx context.Context, creds fullCredentials) error {
	if k.Identity.Service == "" || k.Identity.Account == "" {
		return fmt.Errorf("keychain identity incomplete (service=%q account=%q)",
			k.Identity.Service, k.Identity.Account)
	}
	data, err := json.Marshal(creds)
	if err != nil {
		return fmt.Errorf("marshal credentials: %w", err)
	}
	payload := hex.EncodeToString(data)

	if line, ok := k.stdinUpsertLine(payload); ok {
		if _, err := k.run(ctx, []string{"-i"}, []byte(line)); err == nil {
			if got, ok := k.readRaw(ctx); ok && bytes.Equal(got, data) {
				return nil
			}
		}
		if ctx.Err() != nil {
			return fmt.Errorf("keychain upsert: %w", ctx.Err())
		}
	}

	if _, err := k.run(ctx, []string{
		"add-generic-password",
		"-U",
		"-a", k.Identity.Account,
		"-s", k.Identity.Service,
		"-X", payload,
	}, nil); err != nil {
		return fmt.Errorf("keychain upsert: %w", err)
	}
	return nil
}

// stdinUpsertLine renders the interactive-mode upsert command, reporting false
// when the stdin route cannot carry it safely.
func (k KeychainStore) stdinUpsertLine(payload string) (string, bool) {
	if !keychainQuotablePattern.MatchString(k.Identity.Account) ||
		!keychainQuotablePattern.MatchString(k.Identity.Service) {
		return "", false
	}
	line := fmt.Sprintf("add-generic-password -U -a %q -s %q -X %q\n",
		k.Identity.Account, k.Identity.Service, payload)
	if len(line) > securityStdinLineLimit {
		return "", false
	}
	return line, true
}

// runSecurity invokes the macOS security(1) binary under the caller's context,
// bounded by keychainTimeout, so a cancelled caller terminates the subprocess.
func runSecurity(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, keychainTimeout)
	defer cancel()
	// Absolute path: this subprocess carries credentials, so it must be the
	// system binary and not whatever a mutated PATH resolves "security" to.
	cmd := exec.CommandContext(ctx, securityBinary, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	return cmd.Output()
}
