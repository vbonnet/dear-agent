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
// coverage. Static references and runner discovery are separate checks so a
// scaffold cannot start BUILD, but a bound failing assertion can.
func validateBDDCoverage(projectDir string) error {
	const op = "start BUILD"
	report, features, err := reqcoverage.CheckProject(projectDir, specRequirementsFile)
	if errors.Is(err, reqcoverage.ErrNotConfigured) {
		return nil
	}
	if err != nil {
		return NewValidationError(op,
			fmt.Sprintf("BDD coverage check could not run: %v", err),
			fmt.Sprintf("Check %s and resolve relative feature paths from the project directory. Make %s readable and provide valid Gherkin in the listed feature files.",
				bddCoverageConfigFile, specRequirementsFile))
	}
	if !report.Passed() {
		return NewValidationError(op,
			fmt.Sprintf("BDD coverage is incomplete: %d finding(s) across %d requirement(s)",
				len(report.Findings), report.Requirements),
			formatCoverageFix(report))
	}

	if err := report.VerifyRunner(projectDir); err != nil {
		return NewValidationError(op, fmt.Sprintf("BDD runner evidence: %v", err),
			"Run the project's strict Godog suite from the project directory with absolute feature paths in godog.Options.Paths and events:.bddcoverage.ndjson. Include every credited case and bind its steps. Assertions may still fail before implementation.")
	}
	fmt.Fprintf(os.Stderr, "✓ BDD tags, discovery and step bindings verified (%d requirements, %d configured feature file(s))\n",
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
