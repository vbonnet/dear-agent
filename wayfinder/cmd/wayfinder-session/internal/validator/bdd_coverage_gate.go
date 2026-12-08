package validator

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/vbonnet/dear-agent/internal/reqcoverage"
)

// bddCoverageConfigFile opts a project into the BUILD-start BDD coverage gate.
// It lists the feature files that cover the project's SPEC, following the
// per-project .earslint.yml precedent. Without it the gate is a no-op.
const bddCoverageConfigFile = reqcoverage.ConfigFile

// specRequirementsFile is the canonical SPEC phase deliverable.
const specRequirementsFile = "SPEC-solution-requirements.md"

// maxListedFindings bounds the remediation text so a large gap stays readable.
const maxListedFindings = 20

// validateBDDCoverage gates the start of BUILD on per-requirement BDD
// coverage: every EARS requirement in the SPEC deliverable must carry an ID and
// be named by at least one non-empty scenario tag in the configured features.
// This is the "BDD before BUILD" stage of the SPEC -> BDD -> BUILD pipeline.
func validateBDDCoverage(projectDir string) error {
	const op = "start BUILD"
	report, features, err := reqcoverage.CheckProject(projectDir, specRequirementsFile)
	if errors.Is(err, reqcoverage.ErrNotConfigured) {
		return nil
	}
	if err != nil {
		return NewValidationError(op,
			fmt.Sprintf("BDD coverage check could not run: %v", err),
			fmt.Sprintf("Fix %s (relative feature paths resolve from the project directory) and make %s and the features readable, valid Gherkin; remove %s to turn the gate off",
				bddCoverageConfigFile, specRequirementsFile, bddCoverageConfigFile))
	}
	if !report.Passed() {
		return NewValidationError(op,
			fmt.Sprintf("BDD coverage is incomplete: %d finding(s) across %d requirement(s)",
				len(report.Findings), report.Requirements),
			formatCoverageFix(report))
	}

	fmt.Fprintf(os.Stderr, "✓ BDD coverage check passed (%d requirements, %d feature file(s))\n",
		report.Requirements, len(features))
	return nil
}

func formatCoverageFix(report reqcoverage.Report) string {
	var b strings.Builder
	b.WriteString("Tag at least one non-empty scenario with @<ID> for every requirement before BUILD.\n")
	b.WriteString("Draft tagged scenarios with `ears-to-bdd`, then write real steps.\n")
	for i, f := range report.Findings {
		if i == maxListedFindings {
			fmt.Fprintf(&b, "  ... and %d more\n", len(report.Findings)-maxListedFindings)
			break
		}
		fmt.Fprintf(&b, "  - %s\n", f.String())
	}
	return strings.TrimRight(b.String(), "\n")
}
