package validator

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/vbonnet/dear-agent/pkg/hash"
)

// calculatePhaseEngramHash calculates SHA-256 hash of a phase engram file
// Returns hash in format "sha256:{hex_hash}"
// Returns error if:
// - Path expansion fails
// - File cannot be read
func calculatePhaseEngramHash(engramPath string) (string, error) {
	return hash.CalculateFileHash(engramPath)
}

func resolvePhaseEngramPath(projectDir, engramPath string) (string, error) {
	if filepath.IsAbs(engramPath) || isHomeRelativePath(engramPath) {
		return hash.ExpandPath(engramPath)
	}

	absoluteProjectDir, err := filepath.Abs(projectDir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve project directory: %w", err)
	}
	return filepath.Join(absoluteProjectDir, engramPath), nil
}

func isHomeRelativePath(path string) bool {
	return path == "~" || (len(path) > 1 && path[0] == '~' && os.IsPathSeparator(path[1]))
}

// validateMethodologyFreshness validates that the deliverable was created using
// the current version of the phase methodology (anti-hallucination check)
// Compares phase_engram_hash from deliverable frontmatter against actual engram file hash
// Returns ValidationError if:
// - Deliverable has no frontmatter
// - Hash mismatch and no --reason override provided
// Returns nil if:
// - Hashes match (deliverable is fresh)
// - Hash mismatch but --reason override provided (logs warning, allows completion)
func validateMethodologyFreshness(projectDir, phaseName, hashMismatchReason string, ledger *GateLedger) error {
	// Find deliverable file
	pattern := filepath.Join(projectDir, fmt.Sprintf("%s-*.md", phaseName))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return fmt.Errorf("failed to search for deliverable: %w", err)
	}

	if len(matches) == 0 {
		// No deliverable found - this should be caught by validateDeliverableExists
		return nil
	}

	deliverablePath := matches[0]

	var fm *DeliverableFrontmatter
	if err := ledger.run(gateFrontmatter, func() error {
		parsed, frontmatterErr := extractFrontmatter(deliverablePath)
		if frontmatterErr == nil {
			fm = parsed
			return nil
		}
		return NewValidationError(
			"complete "+phaseName,
			fmt.Sprintf("deliverable %s has invalid or missing frontmatter: %v", filepath.Base(deliverablePath), frontmatterErr),
			"Add YAML frontmatter with required fields (phase, phase_name, wayfinder_session_id, created_at, phase_engram_hash, phase_engram_path)",
		)
	}); err != nil {
		return err
	}
	if fm == nil {
		// Only the ablated run skipped parsing. Valid metadata still belongs
		// to the independent methodology check, even with this gate off.
		if parsed, parseErr := extractFrontmatter(deliverablePath); parseErr == nil {
			fm = parsed
		}
	}
	if fm == nil {
		return nil // no usable metadata and frontmatter is not being enforced
	}
	return ledger.run(gateMethodologyHash, func() error {
		return validateMethodologyHash(projectDir, phaseName, hashMismatchReason, fm)
	})
}

// validateMethodologyHash compares the methodology hash a deliverable declares
// with the current hash of the engram it names.
func validateMethodologyHash(projectDir, phaseName, hashMismatchReason string, fm *DeliverableFrontmatter) error {
	// phase_engram_path is an optional pipeline-internal field (ce-fvkz / ce-11fi).
	// Skip hash validation when the deliverable was authored without an engram pipeline.
	if fm.PhaseEngramPath == "" {
		return nil
	}

	// Resolve portable project-relative frontmatter to an absolute runtime path.
	engramPath, err := resolvePhaseEngramPath(projectDir, fm.PhaseEngramPath)
	if err != nil {
		return NewValidationError(
			"complete "+phaseName,
			fmt.Sprintf("failed to resolve phase engram path %s: %v", fm.PhaseEngramPath, err),
			"Ensure the phase_engram_path in frontmatter points to a valid engram file",
		)
	}

	// Calculate current hash of the phase engram.
	currentHash, err := calculatePhaseEngramHash(engramPath)
	if err != nil {
		return NewValidationError(
			"complete "+phaseName,
			fmt.Sprintf("failed to calculate hash of phase engram %s: %v", fm.PhaseEngramPath, err),
			"Ensure the phase_engram_path in frontmatter points to a valid engram file",
		)
	}

	// Compare hashes
	if fm.PhaseEngramHash != currentHash {
		// Hash mismatch - methodology has changed since deliverable was created
		if hashMismatchReason == "" {
			// No override reason provided - block completion
			return NewValidationError(
				"complete "+phaseName,
				fmt.Sprintf("deliverable was created with outdated methodology (hash mismatch: deliverable has %s, current is %s)",
					fm.PhaseEngramHash, currentHash),
				"The phase methodology has been updated since this deliverable was created. Either:\n"+
					"  1. Recreate the deliverable using the current methodology, OR\n"+
					"  2. Use --reason flag to override: complete-phase "+phaseName+" --reason \"Reviewed methodology changes, deliverable still valid\"",
			)
		}

		// Override reason provided: allow completion. complete-phase records
		// the reason in WAYFINDER-HISTORY.jsonl (WAY-23).
	}

	// Hashes match or override provided - validation passes
	return nil
}
