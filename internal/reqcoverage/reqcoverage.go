// Package reqcoverage checks static links between EARS requirements and
// Gherkin scenarios. Report.VerifyRunner checks discovery and step bindings
// separately using the runner's event stream. Neither check executes project code.
package reqcoverage

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	gherkin "github.com/cucumber/gherkin/go/v26"
	messages "github.com/cucumber/messages/go/v21"
	"gopkg.in/yaml.v3"

	"github.com/vbonnet/dear-agent/internal/earsbdd"
	"github.com/vbonnet/dear-agent/internal/earslint"
)

// maxFileBytes bounds every SPEC, feature, and config file this package reads.
const maxFileBytes = 1 << 20

// FindingKind is a stable category of coverage finding. Callers classify
// findings by kind rather than by message text.
type FindingKind string

// Finding kinds.
const (
	KindNoRequirements FindingKind = "no-requirements"
	KindMissingID      FindingKind = "missing-id"
	KindDuplicateID    FindingKind = "duplicate-id"
	KindUncovered      FindingKind = "uncovered-requirement"
	KindUnknownTag     FindingKind = "unknown-requirement-tag"
	KindEmptyScenario  FindingKind = "empty-scenario"
)

// Finding is one coverage violation.
type Finding struct {
	Kind    FindingKind
	ID      string
	File    string
	Line    int
	Message string
}

func (f Finding) String() string {
	loc := f.File
	if f.Line > 0 {
		loc = fmt.Sprintf("%s:%d", f.File, f.Line)
	}
	return fmt.Sprintf("%s: %s", loc, f.Message)
}

// Report is the result of a static tag check.
type Report struct {
	// Requirements is the number of EARS requirements found in the SPEC.
	Requirements int
	// Covered maps each covered requirement ID to the scenarios naming it,
	// as "file:line".
	Covered map[string][]string
	// Findings lists every violation, sorted by file then line.
	Findings []Finding

	sources map[string][sha256.Size]byte
	cases   map[string][]string
}

// Passed reports whether the static check found no violations.
func (r Report) Passed() bool { return len(r.Findings) == 0 }

// tagID matches a Gherkin tag that names a requirement ID, e.g. @WAY-20 or
// @REQ1. It follows the identifier grammar earslint accepts, where the
// hyphen before the number is optional.
var tagID = regexp.MustCompile(`^@([A-Z][A-Z0-9-]*\d+)$`)

// idStem returns a requirement ID without its final number, keeping any
// hyphen before it: "WAY-" for "WAY-20", "AGM-CLI-" for "AGM-CLI-3" and
// "REQ" for "REQ1". Comparing stems keeps metadata such as @P1 apart from a
// P-1 requirement, while a stale @WAY-99 is still recognised as a WAY- tag.
func idStem(id string) string {
	return strings.TrimRight(id, "0123456789")
}

// Check reads the SPEC at specPath and the feature files in featurePaths and
// reports per-requirement coverage. An error is returned only when a file
// cannot be read or parsed; coverage gaps are findings.
func Check(specPath string, featurePaths []string) (Report, error) {
	return CheckKeyword(specPath, "", featurePaths)
}

// CheckKeyword is Check for a SPEC whose requirements use keyword (for
// example "must") instead of "shall". An empty keyword means "shall".
func CheckKeyword(specPath, keyword string, featurePaths []string) (Report, error) {
	report := Report{
		Covered: map[string][]string{},
		sources: map[string][sha256.Size]byte{},
		cases:   map[string][]string{},
	}

	specData, err := readBounded(specPath)
	if err != nil {
		return report, err
	}
	reqs, err := earsbdd.ExtractKeyword(specPath, bytes.NewReader(specData), keyword)
	if err != nil {
		return report, err
	}
	report.Requirements = len(reqs)
	if len(reqs) == 0 {
		report.Findings = append(report.Findings, Finding{
			Kind: KindNoRequirements, File: specPath,
			Message: "SPEC contains no EARS requirements to cover",
		})
	}

	known := map[string]earsbdd.Requirement{}
	prefixes := map[string]bool{}
	for _, r := range reqs {
		if r.ID == "" {
			report.Findings = append(report.Findings, Finding{
				Kind: KindMissingID, File: specPath, Line: r.Line,
				Message: "requirement has no **ID** prefix, so no scenario can trace it",
			})
			continue
		}
		if prev, dup := known[r.ID]; dup {
			report.Findings = append(report.Findings, Finding{
				Kind: KindDuplicateID, ID: r.ID, File: specPath, Line: r.Line,
				Message: fmt.Sprintf("requirement ID %s is already used on line %d", r.ID, prev.Line),
			})
			continue
		}
		known[r.ID] = r
		prefixes[idStem(r.ID)] = true
	}

	for _, path := range featurePaths {
		if err := scanFeature(path, known, prefixes, &report); err != nil {
			return report, err
		}
	}

	for id, r := range known {
		if len(report.Covered[id]) == 0 {
			report.Findings = append(report.Findings, Finding{
				Kind: KindUncovered, ID: id, File: specPath, Line: r.Line,
				Message: fmt.Sprintf("requirement %s has no scenario tagged @%s", id, id),
			})
		}
	}

	sort.SliceStable(report.Findings, func(i, j int) bool {
		a, b := report.Findings[i], report.Findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return report, nil
}

// scanFeature records the requirement tags of every scenario in one feature
// file. Only scenario tags and Examples tags count: a Feature or Rule tag would
// let one blanket tag cover every requirement without a scenario of its own.
func scanFeature(path string, known map[string]earsbdd.Requirement, prefixes map[string]bool, report *Report) error {
	// Check and CheckProject can both supply relative feature names. Anchor
	// their locations where the files are read, before comparing runner URIs.
	path, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve feature path: %w", err)
	}
	data, err := readBounded(path)
	if err != nil {
		return err
	}
	n := 0
	doc, err := gherkin.ParseGherkinDocument(bytes.NewReader(data), func() string {
		n++
		return fmt.Sprintf("reqcoverage-%d", n)
	})
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if doc.Feature == nil {
		return nil
	}
	before := len(report.cases)
	outlines := outlineKeywords(doc.Feature.Language)
	for _, child := range doc.Feature.Children {
		if child.Scenario != nil {
			scanScenario(path, child.Scenario, outlines, known, prefixes, report)
		}
		if child.Rule != nil {
			for _, rc := range child.Rule.Children {
				if rc.Scenario != nil {
					scanScenario(path, rc.Scenario, outlines, known, prefixes, report)
				}
			}
		}
	}
	// A focused suite can omit a configured file with no credited cases.
	if len(report.cases) > before {
		report.sources[fmt.Sprintf("%s:%d", path, doc.Feature.Location.Line)] = sha256.Sum256(data)
	}
	return nil
}

func scanScenario(path string, sc *messages.Scenario, outlines map[string]bool, known map[string]earsbdd.Requirement, prefixes map[string]bool, report *Report) {
	// A scenario's own tags apply to every instance it produces. An Examples
	// block's tags apply only to that block's rows, so a block without rows
	// contributes no runnable coverage.
	runnable := requirementTags(path, sc.Tags, known, prefixes, report)
	named := slices.Clone(runnable)
	// Without Examples, Gherkin runs a scenario once with its <placeholders>
	// left literal, so an outline with no example data is not real coverage.
	producesInstances := len(sc.Examples) == 0 && !outlines[strings.TrimSpace(sc.Keyword)]
	for _, ex := range sc.Examples {
		blockIDs := requirementTags(path, ex.Tags, known, prefixes, report)
		named = append(named, blockIDs...)
		if len(ex.TableBody) == 0 {
			continue
		}
		producesInstances = true
		runnable = append(runnable, blockIDs...)
	}
	if len(named) == 0 {
		return
	}
	line := int(sc.Location.Line)
	if len(sc.Steps) == 0 {
		report.Findings = append(report.Findings, Finding{
			Kind: KindEmptyScenario, ID: strings.Join(named, ","), File: path, Line: line,
			Message: fmt.Sprintf("scenario %q names a requirement but has no steps", sc.Name),
		})
		return
	}
	if !producesInstances {
		msg := fmt.Sprintf("scenario outline %q names a requirement but no Examples block has rows", sc.Name)
		if len(sc.Examples) == 0 {
			msg = fmt.Sprintf("scenario outline %q names a requirement but has no Examples", sc.Name)
		}
		report.Findings = append(report.Findings, Finding{
			Kind: KindEmptyScenario, ID: strings.Join(named, ","), File: path, Line: line, Message: msg,
		})
		return
	}
	loc := fmt.Sprintf("%s:%d", path, line)
	report.requireCases(path, sc, runnable)
	for _, id := range runnable {
		if !slices.Contains(report.Covered[id], loc) {
			report.Covered[id] = append(report.Covered[id], loc)
		}
	}
}

// outlineKeywords returns the Scenario Outline keywords of a feature's
// Gherkin dialect ("Scenario Outline" and "Scenario Template" in English,
// "Plan du scénario" in French). Gherkin still runs an outline without
// Examples once, with its <placeholders> left literal. A plain Scenario is
// left alone, since angle brackets in its text can be meant literally.
func outlineKeywords(language string) map[string]bool {
	dialect := gherkin.DialectsBuiltin().GetDialect(language)
	if dialect == nil {
		dialect = gherkin.DialectsBuiltin().GetDialect(gherkin.DefaultDialect)
	}
	out := map[string]bool{}
	for _, kw := range dialect.ScenarioOutlineKeywords() {
		out[strings.TrimSpace(kw)] = true
	}
	return out
}

// requirementTags returns the SPEC requirement IDs that tags name, and
// reports tags that use a SPEC prefix but name no defined requirement.
func requirementTags(path string, tags []*messages.Tag, known map[string]earsbdd.Requirement, prefixes map[string]bool, report *Report) []string {
	var ids []string
	for _, tag := range tags {
		m := tagID.FindStringSubmatch(tag.Name)
		if m == nil {
			continue
		}
		id := m[1]
		if _, ok := known[id]; ok {
			ids = append(ids, id)
			continue
		}
		if prefixes[idStem(id)] {
			report.Findings = append(report.Findings, Finding{
				Kind: KindUnknownTag, ID: id, File: path, Line: int(tag.Location.Line),
				Message: fmt.Sprintf("tag @%s names a requirement the SPEC does not define", id),
			})
		}
	}
	return ids
}

// Config selects the feature files that cover a SPEC.
type Config struct {
	// Features lists feature file paths or glob patterns. Relative entries
	// resolve against the directory that holds the config file.
	Features []string `yaml:"features"`
}

// LoadConfig reads a coverage config file.
func LoadConfig(path string) (Config, error) {
	var cfg Config
	data, err := readBounded(path)
	if err != nil {
		return cfg, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	// Only one document: a later one would otherwise go unchecked.
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return cfg, fmt.Errorf("parse %s: the coverage config must be a single YAML document", path)
	}
	if len(cfg.Features) == 0 {
		return cfg, fmt.Errorf("%s lists no feature files", path)
	}
	return cfg, nil
}

// ResolveFeatures expands the config's entries against baseDir. Every entry
// must match at least one regular .feature file, so a mistyped path fails
// instead of silently covering nothing.
func ResolveFeatures(baseDir string, cfg Config) ([]string, error) {
	var out []string
	for _, entry := range cfg.Features {
		pattern := entry
		if !filepath.IsAbs(pattern) {
			// Only the configured entry is a glob. The project's own
			// directory name can contain literal pattern characters.
			base := baseDir
			if filepath.Separator != '\\' {
				base = strings.ReplaceAll(base, `\`, `\\`)
			}
			base = strings.NewReplacer("[", "[[]", "*", "[*]", "?", "[?]").Replace(base)
			pattern = filepath.Join(base, pattern)
		}
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("feature pattern %q: %w", entry, err)
		}
		found := 0
		for _, m := range matches {
			info, err := os.Stat(m)
			if err != nil || !info.Mode().IsRegular() || filepath.Ext(m) != ".feature" {
				continue
			}
			if !slices.Contains(out, m) {
				out = append(out, m)
			}
			found++
		}
		if found == 0 {
			return nil, fmt.Errorf("feature pattern %q matches no .feature file", entry)
		}
	}
	return out, nil
}

func readBounded(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("read %s: expected a regular file", path)
	}
	if info.Size() > maxFileBytes {
		return nil, fmt.Errorf("read %s: file is %d bytes, over the %d byte read limit", path, info.Size(), maxFileBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("read %s: over the %d byte read limit", path, maxFileBytes)
	}
	return data, nil
}

// ConfigFile is the per-project file that opts a Wayfinder project into the
// BUILD-start coverage gate and lists the covering feature files.
const ConfigFile = ".bddcoverage.yml"

// misspelledConfigFile is the common alternative spelling, rejected so that a
// project which meant to opt in is not silently left ungated.
const misspelledConfigFile = ".bddcoverage.yaml"

// EARSConfigFile is the per-project EARS lint config whose requirement
// keyword the coverage check follows, as the SPEC gate does.
const EARSConfigFile = ".earslint.yml"

// ErrNotConfigured reports that a project has no ConfigFile, so the coverage
// gate does not apply to it.
var ErrNotConfigured = errors.New(ConfigFile + " not present")

// CheckProject runs the coverage check for a project directory: it loads
// ConfigFile from projectDir, resolves its feature entries relative to
// projectDir, and checks specFile (relative to projectDir) against them. It
// returns ErrNotConfigured when the project has no ConfigFile.
func CheckProject(projectDir, specFile string) (Report, []string, error) {
	cfgPath := filepath.Join(projectDir, ConfigFile)
	// Lstat, so a dangling symlink counts as a broken config, not as no config.
	if _, err := os.Lstat(cfgPath); err != nil {
		if !os.IsNotExist(err) {
			return Report{}, nil, fmt.Errorf("check %s: %w", cfgPath, err)
		}
		alt := filepath.Join(projectDir, misspelledConfigFile)
		if _, altErr := os.Lstat(alt); altErr == nil {
			return Report{}, nil, fmt.Errorf("found %s, but the coverage config must be named %s", alt, ConfigFile)
		}
		return Report{}, nil, ErrNotConfigured
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return Report{}, nil, err
	}
	features, err := ResolveFeatures(projectDir, cfg)
	if err != nil {
		return Report{}, nil, err
	}
	keyword, err := earsKeyword(projectDir)
	if err != nil {
		return Report{}, nil, err
	}
	report, err := CheckKeyword(filepath.Join(projectDir, specFile), keyword, features)
	return report, features, err
}

// earsKeyword returns the requirement keyword that the project's EARS lint
// config sets, so coverage reads the SPEC the way the SPEC gate does.
func earsKeyword(projectDir string) (string, error) {
	path := filepath.Join(projectDir, EARSConfigFile)
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("check %s: %w", path, err)
	}
	data, err := readBounded(path)
	if err != nil {
		return "", err
	}
	cfg, err := earslint.ParseConfig(path, data)
	if err != nil {
		return "", fmt.Errorf("invalid %s: %w", path, err)
	}
	return cfg.RequirementKeyword, nil
}
