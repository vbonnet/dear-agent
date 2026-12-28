package ops

import (
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/vbonnet/dear-agent/pkg/cihealth"
)

// AnalyzeRetroRequest defines the input for multi-lens retrospective analysis.
//
// The analysis is pure static analysis of a retrospective markdown FILE: it
// parses the existing retro content and extracts structured insights per lens.
// It does NOT re-run the session or call out to an LLM — the DEAR retro format
// (Definitions / Enforcement / Audit / Retro) is structured enough to mine
// directly. Older retros use Define, Enforce or Execute, and Refine; those
// headings are still read.
type AnalyzeRetroRequest struct {
	// InputPath is the path to the retrospective markdown file to analyze.
	InputPath string `json:"input_path"`
	// Lens selects a single lens to run. Empty (with AllLenses=false) defaults
	// to running all lenses. One of: root-cause, recurrence, remediation,
	// systemic-vs-oneoff.
	Lens string `json:"lens,omitempty"`
	// AllLenses runs all four lenses regardless of Lens.
	AllLenses bool `json:"all_lenses,omitempty"`
}

// Lens identifiers. These are the four analytical lenses a supervisor can
// synthesize across multiple worker retros.
const (
	LensRootCause   = "root-cause"
	LensRecurrence  = "recurrence"
	LensRemediation = "remediation"
	LensSystemic    = "systemic-vs-oneoff"
)

// AllLensIDs is the canonical ordered list of lens identifiers.
var AllLensIDs = []string{LensRootCause, LensRecurrence, LensRemediation, LensSystemic}

// RootCauseLens extracts the root-cause chain from a retro: what failed, why,
// and the contributing factors.
type RootCauseLens struct {
	Summary string   `json:"summary"`
	Chain   []string `json:"chain"`
}

// RecurrenceLens scores whether the pattern has appeared before.
//
// Score: 0 = novel, 1 = seen-once, 2 = recurring. PriorInstances lists bead
// IDs referenced as earlier occurrences of the same pattern.
type RecurrenceLens struct {
	Score          int      `json:"score"`
	Label          string   `json:"label"`
	PriorInstances []string `json:"prior_instances"`
	Signals        []string `json:"signals,omitempty"`
}

// RemediationAction is one concrete follow-up extracted from a retro.
type RemediationAction struct {
	Bead        string `json:"bead,omitempty"`
	PR          string `json:"pr,omitempty"`
	Description string `json:"description"`
}

// RemediationLens collects concrete follow-up actions: bead IDs, PR numbers,
// and process changes.
type RemediationLens struct {
	Actions []RemediationAction `json:"actions"`
}

// SystemicLens classifies the issue as systemic (structural, will recur) or
// one-off (context-specific, unlikely to repeat).
type SystemicLens struct {
	Classification string `json:"classification"`
	Reason         string `json:"reason"`
	SystemicScore  int    `json:"systemic_score"`
	OneOffScore    int    `json:"oneoff_score"`
}

// RetroLenses bundles the findings of each lens that was run. Lenses not run
// are nil so agent-mode JSON stays compact.
type RetroLenses struct {
	RootCause   *RootCauseLens   `json:"root_cause,omitempty"`
	Recurrence  *RecurrenceLens  `json:"recurrence,omitempty"`
	Remediation *RemediationLens `json:"remediation,omitempty"`
	Systemic    *SystemicLens    `json:"systemic,omitempty"`
}

// AnalyzeRetroResult is the output of AnalyzeRetro.
type AnalyzeRetroResult struct {
	Operation string      `json:"operation"`
	RetroFile string      `json:"retro_file"`
	Title     string      `json:"title,omitempty"`
	Lenses    RetroLenses `json:"lenses"`
	// Synthesis is the supervisor's cross-lens verdict. It is only populated
	// when all four lenses ran, since the synthesis reasons across every lens.
	Synthesis *RetroSynthesis `json:"synthesis,omitempty"`
}

var (
	beadRe    = regexp.MustCompile(`\bce-[a-z0-9]{3,}\b`)
	prRe      = regexp.MustCompile(`(?i)\bPR[ -]?#?(\d{2,})\b|#(\d{2,})\b`)
	prURLRe   = regexp.MustCompile(`/pull/(\d+)\b`)
	headingRe = regexp.MustCompile(`^#{1,4}\s+(.*\S)\s*$`)
	// numbered or bulleted list item: "1. foo", "- foo", "* foo"
	listItemRe = regexp.MustCompile(`^\s*(?:\d+\.|[-*])\s+(.*\S)\s*$`)
	boldKVRe   = regexp.MustCompile(`^\*\*([^*]+):\*\*\s*(.*)$`)
)

// AnalyzeRetro runs the requested analytical lenses over a retrospective file.
func AnalyzeRetro(req *AnalyzeRetroRequest) (*AnalyzeRetroResult, error) {
	if strings.TrimSpace(req.InputPath) == "" {
		return nil, ErrInvalidInput("input", "an --input retrospective file path is required")
	}

	raw, err := os.ReadFile(req.InputPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrInvalidInput("input", "retrospective file not found: "+req.InputPath)
		}
		return nil, ErrInvalidInput("input", "cannot read retrospective file: "+err.Error())
	}

	content := string(raw)
	doc := parseRetro(content)

	// Decide which lenses to run.
	run := map[string]bool{}
	if req.AllLenses || strings.TrimSpace(req.Lens) == "" {
		for _, id := range AllLensIDs {
			run[id] = true
		}
	} else {
		lens := normalizeLens(req.Lens)
		if lens == "" {
			return nil, ErrInvalidInput("lens",
				"unknown lens "+req.Lens+"; expected one of: "+strings.Join(AllLensIDs, ", "))
		}
		run[lens] = true
	}

	result := &AnalyzeRetroResult{
		Operation: "retro_analyze",
		RetroFile: req.InputPath,
		Title:     doc.title,
	}
	if run[LensRootCause] {
		result.Lenses.RootCause = analyzeRootCause(doc)
	}
	if run[LensRecurrence] {
		result.Lenses.Recurrence = analyzeRecurrence(content)
	}
	if run[LensRemediation] {
		result.Lenses.Remediation = analyzeRemediation(doc)
	}
	if run[LensSystemic] {
		result.Lenses.Systemic = analyzeSystemic(content)
	}

	// Supervisor step: when every lens ran, synthesize the four findings into a
	// single prioritized verdict. synthesizeLenses returns nil for partial sets.
	result.Synthesis = synthesizeLenses(&result.Lenses)

	return result, nil
}

// normalizeLens maps user-supplied lens aliases to canonical IDs.
func normalizeLens(lens string) string {
	switch strings.ToLower(strings.TrimSpace(lens)) {
	case "root-cause", "root_cause", "rootcause", "root":
		return LensRootCause
	case "recurrence", "recur", "frequency":
		return LensRecurrence
	case "remediation", "remediate", "actions", "followup", "follow-up":
		return LensRemediation
	case "systemic-vs-oneoff", "systemic", "systemic_vs_oneoff", "classification", "class":
		return LensSystemic
	default:
		return ""
	}
}

// retroSection is one heading-delimited block of a retro document.
type retroSection struct {
	heading string // heading text without leading #'s
	level   int    // heading level (number of #'s)
	body    []string
}

// retroDoc is the parsed structure of a retrospective markdown file.
type retroDoc struct {
	title    string
	meta     map[string]string // **Key:** value lines near the top
	preamble []string          // lines before the first section
	sections []retroSection
}

// parseRetro splits a retro markdown file into title, metadata, and sections.
func parseRetro(content string) retroDoc {
	doc := retroDoc{meta: map[string]string{}}
	var cur *retroSection
	for line := range strings.SplitSeq(content, "\n") {
		if m := headingRe.FindStringSubmatch(line); m != nil {
			level := len(line) - len(strings.TrimLeft(line, "#"))
			if level == 1 && doc.title == "" {
				doc.title = strings.TrimSpace(m[1])
				continue
			}
			doc.sections = append(doc.sections, retroSection{heading: m[1], level: level})
			cur = &doc.sections[len(doc.sections)-1]
			continue
		}
		if kv := boldKVRe.FindStringSubmatch(strings.TrimSpace(line)); kv != nil {
			doc.meta[strings.ToLower(strings.TrimSpace(kv[1]))] = strings.TrimSpace(kv[2])
		}
		if cur != nil {
			cur.body = append(cur.body, line)
		} else {
			doc.preamble = append(doc.preamble, line)
		}
	}
	return doc
}

// findSection returns the first section whose heading contains any of the
// given keywords (case-insensitive), or nil.
func (d retroDoc) findSection(keywords ...string) *retroSection {
	for i := range d.sections {
		h := strings.ToLower(d.sections[i].heading)
		for _, kw := range keywords {
			if strings.Contains(h, kw) {
				return &d.sections[i]
			}
		}
	}
	return nil
}

// firstParagraph returns the first non-empty prose paragraph from body lines,
// skipping blank lines, list markers, and code fences.
func firstParagraph(body []string) string {
	var para []string
	inFence := false
	for _, line := range body {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if t == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		// Skip standalone bold-label lines like "**The invariant violated:**"
		// and horizontal rules so the summary is prose, not a section label.
		if t == "---" || (boldKVRe.MatchString(t) && strings.TrimSpace(boldKVRe.FindStringSubmatch(t)[2]) == "") {
			continue
		}
		para = append(para, t)
	}
	return strings.TrimSpace(strings.Join(para, " "))
}

// headingMarkerRe matches a leading number or letter such as "2. " or "E — ".
var headingMarkerRe = regexp.MustCompile(`^(?:\d+[.)]|[A-Za-z]\s*[.):—–-])\s*`)

func unmarkedHeading(heading string) string {
	return headingMarkerRe.ReplaceAllString(strings.TrimSpace(heading), "")
}

// headingNames reports whether a heading opens with a DEAR part's name, after an
// optional number or letter. name is lowercase.
func headingNames(heading, name string) bool {
	return strings.HasPrefix(strings.ToLower(unmarkedHeading(heading)), name)
}

// isEnforcementHeading reports whether a heading opens the Enforcement part of a
// retro. Only a leading "Enforcement" counts, so a finding whose sentence merely
// mentions enforcement is not mistaken for it.
func isEnforcementHeading(heading string) bool {
	return headingNames(heading, "enforcement")
}

// usesCurrentHeadings reports whether a retro follows the Definitions,
// Enforcement, Audit, Retro format rather than an older one.
func (d retroDoc) usesCurrentHeadings() bool {
	for i := range d.sections {
		h := d.sections[i].heading
		if headingNames(h, "definitions") || isEnforcementHeading(h) {
			return true
		}
	}
	return false
}

// partHeadingRe matches a heading that is a DEAR part's name, with at most a
// gloss: "Audit" or "Audit (what was fixed)", but not "Audit follow-ups".
var partHeadingRe = regexp.MustCompile(`(?i)^(definitions|enforcement|audit|retro)(?:\s*$|\s*[(:—–]|\s+-)`)

// parts returns the DEAR part each section of a current retro belongs to, or ""
// for none. A subsection stays in its part, whatever it is called, unless it names
// another part. A sibling or higher heading ends the part.
func (d retroDoc) parts() []string {
	parts := make([]string, len(d.sections))
	var open []int // indexes of the enclosing sections
	for i := range d.sections {
		for len(open) > 0 && d.sections[open[len(open)-1]].level >= d.sections[i].level {
			open = open[:len(open)-1]
		}
		if len(open) > 0 {
			parts[i] = parts[open[len(open)-1]]
		}
		open = append(open, i)
		heading := unmarkedHeading(d.sections[i].heading)
		if m := partHeadingRe.FindStringSubmatch(heading); m != nil {
			parts[i] = strings.ToLower(m[1])
			continue
		}
		for _, name := range []string{"definitions", "enforcement", "audit", "retro"} {
			if parts[i] == "" && headingNames(heading, name) {
				parts[i] = name
			}
		}
	}
	return parts
}

// criteriaRe matches a heading or label that introduces what should be true, and
// brokenRe one that says it did not hold. Only the first kind is not a cause.
// defectHeadingRe matches a heading that introduces defects without naming one.
var (
	criteriaRe      = regexp.MustCompile(`(?i)\b(?:criteria|criterion|invariants?|exit conditions?|requirements?|should be true)\b`)
	brokenRe        = regexp.MustCompile(`(?i)broke|violat|fail|miss`)
	defectHeadingRe = regexp.MustCompile(`(?i)^(?:what (?:broke|happened|failed|went wrong)\b.*|(?:the )?(?:defects?|failures?|problems?|issues?|findings?|seams?|causes?)\W*)$`)
	// labelRe matches a bold label, with its colon inside or outside the bold.
	labelRe = regexp.MustCompile(`^\*\*([^*]+)(?::\*\*|\*\*:)\s*(.*)$`)
)

func statesCriteria(label string) bool {
	return criteriaRe.MatchString(label) && !brokenRe.MatchString(label)
}

// causeItems returns the list items of a Definitions section that can be causes.
// Items under a label such as "**Acceptance criteria:**" are left out, and so is
// an item with such a label of its own. criteria says how the section starts.
func causeItems(body []string, criteria bool) []string {
	var kept []string
	for _, line := range body {
		text, isItem := strings.TrimSpace(line), false
		if m := listItemRe.FindStringSubmatch(line); m != nil {
			text, isItem = m[1], true
		}
		if rootCauseLineRe.MatchString(line) {
			continue // read by labelledRootCauses
		}
		m := labelRe.FindStringSubmatch(text)
		switch {
		case m != nil && isItem && m[2] != "":
			if statesCriteria(m[1]) {
				continue
			}
		case m != nil:
			criteria = statesCriteria(m[1])
			continue
		case !isItem && strings.HasSuffix(text, ":"):
			criteria = statesCriteria(text)
		}
		if !criteria || strings.HasPrefix(text, "```") {
			kept = append(kept, line)
		}
	}
	return listItems(kept)
}

// definitionCauses returns what the Definitions part says broke, in order: its
// list items and the headings of its subsections. A subsection such as "What
// broke" names no defect itself, so its items count instead. Acceptance criteria
// and invariants say what should be true and are left out.
func (d retroDoc) definitionCauses() []string {
	var out []string
	defLevel, criteriaLevel := 0, 0 // 0 is outside
	parts := d.parts()
	for i := range d.sections {
		s := &d.sections[i]
		heading := unmarkedHeading(s.heading)
		if s.level <= criteriaLevel {
			criteriaLevel = 0
		}
		suppressed := criteriaLevel > 0
		switch inside := defLevel > 0 && s.level > defLevel; {
		case !inside && parts[i] != "definitions":
			defLevel = 0
		case !inside:
			defLevel = s.level
			if statesCriteria(heading) {
				criteriaLevel = s.level
			}
			out = append(out, causeItems(s.body, criteriaLevel > 0)...)
		case defectHeadingRe.MatchString(heading):
			out = append(out, causeItems(s.body, false)...)
		case suppressed || heading == cihealth.HeadingEscapePath || heading == cihealth.HeadingFilterSelection:
			// inside criteria, or an incident brief's own analysis heading
		case statesCriteria(heading):
			criteriaLevel = s.level
		default:
			out = append(out, strings.TrimSpace(s.heading))
		}
	}
	return out
}

// newAction builds an action. Its references are read from source, which for a
// table is the whole row: the link often sits in a column of its own.
func newAction(desc, source string) RemediationAction {
	return RemediationAction{Bead: firstMatch(beadRe, source), PR: firstPR(source), Description: desc}
}

// mdLinkRe and urlRe match a link's Markdown and a bare URL.
var (
	mdLinkRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	urlRe    = regexp.MustCompile(`https?://[^\s|)>]+`)
)

// tableActions returns one action per table row, with the row's references. The
// description is chosen by the text a reader sees, so a long URL does not win.
func tableActions(body []string) []RemediationAction {
	var out []RemediationAction
	for _, line := range body {
		visible := urlRe.ReplaceAllString(mdLinkRe.ReplaceAllString(line, "$1"), "")
		for _, desc := range tableActionRows([]string{visible}) {
			out = append(out, newAction(desc, line))
		}
	}
	return out
}

// auditFixes returns the entries of an Audit section that record a fix. The
// section also holds verification results, so only an entry that links a pull
// request or a bead counts.
func auditFixes(body []string) []RemediationAction {
	entries := tableActions(body)
	for _, item := range listItems(body) {
		entries = append(entries, newAction(item, item))
	}
	var out []RemediationAction
	for _, a := range entries {
		if a.PR != "" || a.Bead != "" {
			out = append(out, a)
		}
	}
	return out
}

// rootCauseLineRe matches a line labelled as a root cause, on its own or as a
// list item: "**Root cause:** the gate never ran".
var rootCauseLineRe = regexp.MustCompile(`(?i)^\s*(?:[-*]\s+|\d+\.\s+)?\*\*root[ -]cause[^*]*\*\*:?\s*(.*\S)\s*$`)

// labelledRootCauses returns the text of every line labelled as a root cause,
// including one stated up front, before the first section.
func (d retroDoc) labelledRootCauses() []string {
	lines := slices.Clone(d.preamble)
	for i := range d.sections {
		lines = append(lines, d.sections[i].body...)
	}
	var out []string
	for _, line := range lines {
		if m := rootCauseLineRe.FindStringSubmatch(line); m != nil {
			out = append(out, stripMarkdownEmphasis(m[1]))
		}
	}
	return slices.DeleteFunc(out, undecidedRe.MatchString)
}

// causeHeadingRe is a root-cause heading that states the cause itself.
var causeHeadingRe = regexp.MustCompile(`(?i)\broot[ -]causes?[^:]*:\s*(.+)$`)

// undecidedRe matches a statement that says the cause is still open, such as "TBD".
var undecidedRe = regexp.MustCompile(`(?i)^[^\p{L}\p{N}]*(?:(?:tbd|tba|todo|to be determined)\b.*|(?:pending|unknown|n/?a|none|none yet|not yet known)[^\p{L}\p{N}]*)?$`)

// sectionCauses returns what one root-cause section of a current retro states: the
// cause in its heading, then its subsection headings or its list items. When it has
// none of these, its first paragraph is the cause.
func (d retroDoc) sectionCauses(s *retroSection) []string {
	causes := subHeadingsAfter(d, s)
	if len(causes) == 0 {
		causes = listItems(s.body)
	}
	if m := causeHeadingRe.FindStringSubmatch(s.heading); m != nil {
		causes = append([]string{stripMarkdownEmphasis(m[1])}, causes...)
	}
	causes = slices.DeleteFunc(causes, undecidedRe.MatchString)
	if len(causes) > 0 {
		return causes
	}
	prose := firstParagraph(s.body)
	if m := rootCauseLineRe.FindStringSubmatch(prose); m != nil {
		prose = m[1]
	}
	if prose = stripMarkdownEmphasis(prose); undecidedRe.MatchString(prose) {
		return nil
	}
	return []string{prose}
}

// rootCauseHeadings name a section that holds the causal chain.
var rootCauseHeadings = []string{"root cause", "root-cause", "why this happened"}

// causeSections returns the sections of a current retro whose heading contains one
// of the keywords and that can hold a cause. Enforcement, Audit and Retro name
// checks, fixes and prevention even when their heading also mentions a cause or a
// failure. Of their subsections, only one headed as a root cause can hold one. A
// section nested in another match is read as part of it.
func (d retroDoc) causeSections(keywords ...string) []*retroSection {
	var out []*retroSection
	parts := d.parts()
	within := 0 // level of the last match while inside it, 0 outside
	for i := range d.sections {
		s := &d.sections[i]
		if within > 0 && s.level > within {
			continue
		}
		within = 0
		h := s.heading
		if isEnforcementHeading(h) || headingNames(h, "audit") || headingNames(h, "retro") || statesCriteria(h) {
			continue
		}
		if parts[i] != "" && parts[i] != "definitions" && !headingMatchesAny(h, rootCauseHeadings) {
			continue
		}
		if headingMatchesAny(h, keywords) {
			out = append(out, s)
			within = s.level
		}
	}
	return out
}

// currentCauses returns the causes of a current retro, in order of preference:
// from its root-cause sections, from lines labelled as a root cause, or from what
// Definitions says broke. Definitions can also list what should be true, so a
// labelled cause wins over its items.
func (d retroDoc) currentCauses() []string {
	var chain []string
	for _, s := range d.causeSections(rootCauseHeadings...) {
		chain = append(chain, d.sectionCauses(s)...)
	}
	if len(chain) == 0 {
		chain = d.labelledRootCauses()
	}
	if len(chain) == 0 {
		chain = d.definitionCauses()
	}
	if len(chain) == 0 {
		if s := d.causeSections("cause", "failure", "gap"); len(s) > 0 {
			chain = listItems(s[0].body)
		}
	}
	return chain
}

// analyzeRootCause mines the root-cause section for the failure chain.
func analyzeRootCause(doc retroDoc) *RootCauseLens {
	lens := &RootCauseLens{Chain: []string{}}

	// Summary: prefer the Definitions section's invariant/prose; fall back to a
	// Summary section or the document title.
	if s := doc.findSection("definitions", "define", "summary", "what happened", "central finding"); s != nil {
		lens.Summary = firstParagraph(s.body)
	}
	if lens.Summary == "" {
		lens.Summary = doc.title
	}

	if doc.usesCurrentHeadings() {
		lens.Chain = append(lens.Chain, doc.currentCauses()...)
		return lens
	}

	// Chain: prefer the Enforce / root-cause section. Collect its sub-headings
	// (### items) as the ordered chain of contributing factors; if there are
	// none, fall back to top-level numbered/bulleted list items.
	src := doc.findSection(append(slices.Clone(rootCauseHeadings), "enforce")...)
	if src != nil {
		lens.Chain = append(lens.Chain, subHeadingsAfter(doc, src)...)
		if len(lens.Chain) == 0 {
			lens.Chain = listItems(src.body)
		}
	}
	if len(lens.Chain) == 0 {
		// Last resort: any section mentioning "cause" contributes its list items.
		if s := doc.findSection("cause", "failure", "gap"); s != nil {
			lens.Chain = listItems(s.body)
		}
	}
	return lens
}

// subHeadingsAfter returns the heading texts of sections that are nested under
// the given section (deeper level) until a sibling/parent heading appears.
func subHeadingsAfter(doc retroDoc, parent *retroSection) []string {
	var out []string
	started := false
	for i := range doc.sections {
		s := &doc.sections[i]
		if s == parent {
			started = true
			continue
		}
		if !started {
			continue
		}
		if s.level <= parent.level {
			break
		}
		out = append(out, strings.TrimSpace(s.heading))
	}
	return out
}

// listItems extracts the text of numbered/bulleted list items from body lines,
// skipping code fences and nested table rows.
func listItems(body []string) []string {
	var out []string
	inFence := false
	for _, line := range body {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := listItemRe.FindStringSubmatch(line); m != nil {
			item := strings.TrimSpace(stripMarkdownEmphasis(m[1]))
			if item != "" {
				out = append(out, item)
			}
		}
	}
	return out
}

// stripMarkdownEmphasis removes surrounding ** and ` for cleaner extraction.
func stripMarkdownEmphasis(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(s)
}

// recurrenceKeywords are signals that a pattern has recurred. Each match adds
// weight toward a higher recurrence score.
var recurrenceKeywords = []string{
	"recur", "again", "still red", "still broken", "compounding", "consecutive",
	"keeps", "repeated", "repeatedly", "previous retro", "prior retro", "as before",
	"same root", "same pattern", "happened before", "the recurring", "third time",
	"second time", "every merge", "every pr", "yet again", "once more",
}

// priorReferenceRe marks a line or heading that points at an EARLIER
// occurrence. A retro also names its own bead and its follow-up beads; those
// are not prior incidents, so only bead IDs in this context count.
var priorReferenceRe = regexp.MustCompile(`(?i)\b(prior|previous|previously|earlier|last (time|week|month|quarter)|same root|happened before|again|duplicate of|regression of|recurrence of|see also incident)\b`)

// priorInstanceBeads returns the bead IDs that refer to earlier occurrences:
// those in a paragraph or list item that says so, or in a section whose
// heading does, or in a list introduced by such a line ending in a colon.
// A soft-wrapped paragraph is read as one block, so a citation
// split across lines still counts. A section runs until the next heading at
// its own level or above, so its subsections stay inside it. Follow-up and
// tracking beads elsewhere are not counted.
func priorInstanceBeads(content string) []string {
	var sc priorScanner
	for line := range strings.SplitSeq(content, "\n") {
		sc.line(line)
	}
	sc.flush()
	return uniqueSorted(sc.ids)
}

// priorScanner walks a retro line by line for priorInstanceBeads.
type priorScanner struct {
	ids        []string
	priorLevel int      // heading level of the open prior-incident section; 0 = none
	leadIn     bool     // a "Prior incidents:" line opens the list that follows it
	block      []string // the current paragraph or list item
}

func (sc *priorScanner) line(line string) {
	trimmed := strings.TrimSpace(line)
	if m := headingRe.FindStringSubmatch(trimmed); m != nil {
		sc.flush()
		sc.heading(trimmed, m[1])
		return
	}
	// A list item starts a new block even without a blank line before it.
	if trimmed == "" || listItemRe.MatchString(line) {
		sc.flush()
	}
	if trimmed != "" {
		sc.block = append(sc.block, line)
	}
}

func (sc *priorScanner) heading(trimmed, text string) {
	sc.leadIn = false
	level := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
	if sc.priorLevel == 0 || level <= sc.priorLevel {
		sc.priorLevel = 0
		if priorReferenceRe.MatchString(text) {
			sc.priorLevel = level
		}
	}
	if sc.priorLevel > 0 {
		sc.ids = append(sc.ids, beadRe.FindAllString(text, -1)...)
	}
}

func (sc *priorScanner) flush() {
	if len(sc.block) == 0 {
		return
	}
	text := strings.Join(sc.block, "\n")
	isList := listItemRe.MatchString(sc.block[0])
	prior := priorReferenceRe.MatchString(text)
	if sc.priorLevel > 0 || prior || (isList && sc.leadIn) {
		sc.ids = append(sc.ids, beadRe.FindAllString(text, -1)...)
	}
	if !isList {
		sc.leadIn = prior && strings.HasSuffix(strings.TrimSpace(text), ":")
	}
	sc.block = sc.block[:0]
}

// analyzeRecurrence scores how often this pattern has appeared. PriorInstances
// are bead IDs the retro cites as earlier occurrences (see priorInstanceBeads).
func analyzeRecurrence(content string) *RecurrenceLens {
	lens := &RecurrenceLens{PriorInstances: []string{}, Signals: []string{}}

	lower := strings.ToLower(content)
	seen := map[string]bool{}
	for _, kw := range recurrenceKeywords {
		if strings.Contains(lower, kw) && !seen[kw] {
			seen[kw] = true
			lens.Signals = append(lens.Signals, kw)
		}
	}

	lens.PriorInstances = priorInstanceBeads(content)

	// Scoring: 0 novel, 1 seen-once, 2 recurring.
	//   - Strong recurrence language OR ≥2 prior bead references → 2
	//   - Any recurrence signal OR ≥1 prior bead reference → 1
	//   - Otherwise → 0
	switch {
	case len(lens.Signals) >= 2 || len(lens.PriorInstances) >= 2:
		lens.Score = 2
	case len(lens.Signals) >= 1 || len(lens.PriorInstances) >= 1:
		lens.Score = 1
	default:
		lens.Score = 0
	}
	lens.Label = recurrenceLabel(lens.Score)
	return lens
}

func recurrenceLabel(score int) string {
	switch score {
	case 2:
		return "recurring"
	case 1:
		return "seen-once"
	default:
		return "novel"
	}
}

// remediationHeadings mark sections that hold follow-up actions.
var remediationHeadings = []string{
	"refine", "action item", "follow-up", "follow up", "followup", "next step",
	"remediation", "recommended", "prevention", "resolve", "open follow",
	"todo", "fixes", "execute",
}

// analyzeRemediation extracts concrete follow-up actions from the retro.
func analyzeRemediation(doc retroDoc) *RemediationLens {
	lens := &RemediationLens{Actions: []RemediationAction{}}
	seen := map[string]bool{}

	addAction := func(a RemediationAction) {
		a.Description = strings.TrimSpace(stripMarkdownEmphasis(a.Description))
		if a.Description == "" {
			return
		}
		key := strings.ToLower(a.Description) + "|" + a.PR + "|" + a.Bead
		if seen[key] {
			return
		}
		seen[key] = true
		lens.Actions = append(lens.Actions, a)
	}
	add := func(desc string) { addAction(newAction(desc, stripMarkdownEmphasis(desc))) }

	current := doc.usesCurrentHeadings()
	parts := make([]string, len(doc.sections))
	if current {
		parts = doc.parts()
	}
	followUp := -1 // the enclosing remediation-flavored section of a current retro
	for i := range doc.sections {
		s := &doc.sections[i]
		flavored := headingMatchesAny(s.heading, remediationHeadings)
		if followUp >= 0 && (s.level <= doc.sections[followUp].level || parts[i] != parts[followUp]) {
			followUp = -1
		}
		if current && flavored && followUp < 0 {
			followUp = i
		}
		// Current retros record what was fixed under Audit; older ones used
		// Execute, which remediationHeadings covers.
		if parts[i] == "audit" {
			for _, a := range auditFixes(s.body) {
				addAction(a)
			}
		}
		// Whole-section scan when the heading itself is remediation-flavored
		// (e.g. "## Refine", "## Follow-ups"). In a current retro that covers its
		// subsections too, as it does for Enforcement.
		if parts[i] == "enforcement" || flavored || followUp >= 0 {
			for _, item := range listItems(s.body) {
				add(item)
			}
			if current {
				for _, a := range tableActions(s.body) {
					addAction(a)
				}
			} else {
				for _, row := range tableActionRows(s.body) {
					add(row)
				}
			}
		} else {
			// Otherwise look for a remediation-flavored bold lead-in inside the
			// body (e.g. "**Proposed fixes (prioritized):**" under "## Retro")
			// and collect the list that follows it.
			for _, item := range leadInActionItems(s.body) {
				add(item)
			}
		}
		// Checklist items ("- [ ] ...") are actionable regardless of section.
		for _, item := range checklistItems(s.body) {
			add(item)
		}
	}
	return lens
}

// tableActionRows extracts a meaningful cell from markdown table rows. It skips
// header/separator rows and returns the longest descriptive cell per row.
func tableActionRows(body []string) []string {
	var out []string
	for _, line := range body {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "|") {
			continue
		}
		if strings.Contains(t, "---") {
			continue
		}
		cells := strings.Split(strings.Trim(t, "|"), "|")
		var best string
		headerish := false
		for _, c := range cells {
			c = strings.TrimSpace(c)
			lc := strings.ToLower(c)
			if lc == "action" || lc == "owner" || lc == "status" || lc == "#" {
				headerish = true
			}
			if len(c) > len(best) {
				best = c
			}
		}
		if headerish {
			continue
		}
		if best != "" {
			out = append(out, best)
		}
	}
	return out
}

// remediationLeadIns are bold lead-in phrases that introduce an action list
// inside an otherwise non-remediation section.
var remediationLeadIns = []string{
	"proposed fix", "proposed change", "fix", "action item", "follow-up",
	"follow up", "next step", "remediation", "recommended", "prevention",
	"todo", "to do", "what to do", "mitigation",
}

// leadInActionItems collects list items that immediately follow a bold
// remediation lead-in line within a section body. Collection stays active
// across blank lines (numbered lists are often spaced out) and stops at the
// next bold lead-in that is not remediation-flavored.
func leadInActionItems(body []string) []string {
	var out []string
	active := false
	inFence := false
	for _, line := range body {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if boldKVRe.MatchString(t) {
			active = headingMatchesAny(t, remediationLeadIns)
			continue
		}
		if active {
			if m := listItemRe.FindStringSubmatch(line); m != nil {
				if item := strings.TrimSpace(stripMarkdownEmphasis(m[1])); item != "" {
					out = append(out, item)
				}
			}
		}
	}
	return out
}

// checklistItems returns the text of GitHub-style task list items.
func checklistItems(body []string) []string {
	var out []string
	re := regexp.MustCompile(`^\s*[-*]\s+\[[ xX]\]\s+(.*\S)\s*$`)
	for _, line := range body {
		if m := re.FindStringSubmatch(line); m != nil {
			out = append(out, strings.TrimSpace(m[1]))
		}
	}
	return out
}

// systemicKeywords / oneOffKeywords drive the systemic-vs-one-off classifier.
var systemicKeywords = []string{
	"systemic", "structural", "will recur", "policy", "process gap", "process change",
	"by default", "every", "design flaw", "architectural", "compounding", "recurring",
	"class of", "whole class", "pattern", "guardrail", "invariant", "enforce",
}

var oneOffKeywords = []string{
	"one-off", "one off", "context-specific", "context specific", "specific to",
	"isolated", "emergency", "unlikely to repeat", "unlikely to recur", "edge case",
	"typo", "manual error", "fat-finger", "fat finger", "transient", "fluke",
}

// enforcementLabelRe matches the word Enforcement where it names the DEAR part:
// opening a heading, as a bold label, or quoted as code.
var enforcementLabelRe = regexp.MustCompile("(?im)^(#{1,6}\\s+(?:(?:\\d+[.)]|[a-z]\\s*[.):—–-])\\s*)?)enforcement\\b|\\*\\*enforcement:?\\*\\*|`enforcement`")

// analyzeSystemic classifies the retro as systemic or one-off via weighted
// keyword signals. The Enforcement label is part of the format, so it is dropped
// first: every current retro has it, and it would otherwise count as evidence.
func analyzeSystemic(content string) *SystemicLens {
	lower := strings.ToLower(enforcementLabelRe.ReplaceAllString(content, "$1"))
	lens := &SystemicLens{}

	var sysHits, oneHits []string
	for _, kw := range systemicKeywords {
		if strings.Contains(lower, kw) {
			lens.SystemicScore += strings.Count(lower, kw)
			sysHits = append(sysHits, kw)
		}
	}
	for _, kw := range oneOffKeywords {
		if strings.Contains(lower, kw) {
			lens.OneOffScore += strings.Count(lower, kw)
			oneHits = append(oneHits, kw)
		}
	}

	switch {
	case lens.SystemicScore == 0 && lens.OneOffScore == 0:
		lens.Classification = "indeterminate"
		lens.Reason = "no clear systemic or one-off signals found in the retro text"
	case lens.SystemicScore >= lens.OneOffScore:
		lens.Classification = "systemic"
		lens.Reason = "structural/process signals dominate: " + strings.Join(uniqueSorted(sysHits), ", ")
	default:
		lens.Classification = "one-off"
		lens.Reason = "context-specific signals dominate: " + strings.Join(uniqueSorted(oneHits), ", ")
	}
	return lens
}

// --- small helpers ---

func headingMatchesAny(heading string, keywords []string) bool {
	h := strings.ToLower(heading)
	for _, kw := range keywords {
		if strings.Contains(h, kw) {
			return true
		}
	}
	return false
}

func firstMatch(re *regexp.Regexp, s string) string {
	return re.FindString(s)
}

// firstPR returns a normalized "PR #N" string for the first PR reference, or "".
func firstPR(s string) string {
	m := prRe.FindStringSubmatch(s)
	if m == nil {
		m = prURLRe.FindStringSubmatch(s) // a link whose text has no number
	}
	if m == nil {
		return ""
	}
	for _, g := range m[1:] {
		if g != "" {
			return "#" + g
		}
	}
	return ""
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
