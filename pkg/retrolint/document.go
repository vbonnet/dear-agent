package retrolint

import (
	"regexp"
	"slices"
	"strings"
)

// Part is the part of a DEAR retrospective that a section belongs to.
type Part int

// The parts of a retro, plus a section headed as the root cause, which can stand
// on its own or inside any part.
const (
	PartNone Part = iota
	PartDefinitions
	PartRootCause
	PartEnforcement
	PartAudit
	PartRetro
)

// role says how the lines under a heading in Definitions or a root-cause section are
// read. Subsections inherit it.
type role int

const (
	// roleFindings: the lines say what broke, or why.
	roleFindings role = iota
	// roleCriteria: they say what should be true.
	roleCriteria
	// roleNamed: the heading itself is the finding, and they are its evidence.
	roleNamed
	// roleEvidence: they are evidence, background or a question.
	roleEvidence
)

// Section is one heading of a retro and the lines under it, up to the next heading.
type Section struct {
	Heading string // without its number or letter: "Audit" for "## 3. Audit"
	Level   int
	Part    Part
	Body    []string

	opens bool // the heading opens its part, rather than being a subsection of it
	role  role
	split bool // it has subsections
}

// Document is a retro in the current format: Definitions, Enforcement, Audit, Retro.
type Document struct {
	// Causes are stated as the root cause: on a labelled line such as
	// "**Root cause:** ...", or by a section headed "Root cause".
	Causes []string
	// Defects are what Definitions says broke. Acceptance criteria and invariants
	// say what should be true, so they are left out.
	Defects  []string
	Sections []Section
}

var (
	// hiddenRe matches what a reader does not see: comments and collapsed details.
	hiddenRe  = regexp.MustCompile(`(?s)<!--.*?-->|<details>.*?</details>`)
	headingRe = regexp.MustCompile(`^(#{1,6})\s+(.*\S)\s*$`)
	markerRe  = regexp.MustCompile(`^(?:\d+[.)]|[A-Za-z]\s*[.):—–-])\s*`)
	itemRe    = regexp.MustCompile(`^\s*(?:\d+[.)]|[-*+])\s+(.*\S)\s*$`)
	// labelRe matches a bold label, with its colon inside or outside the bold.
	labelRe = regexp.MustCompile(`^\*\*([^*]+)(?::\*\*|\*\*:)\s*(.*)$`)
	metaRe  = regexp.MustCompile(`(?i)^(?:date|severity|status|authors?|owners?)$`)

	partNames = map[string]Part{
		"definitions": PartDefinitions, "enforcement": PartEnforcement, "audit": PartAudit, "retro": PartRetro,
	}
	// partNameRe is a part's name with at most a gloss: "Audit" or "Audit (what was
	// fixed)", but not "Audit follow-ups".
	partNameRe = regexp.MustCompile(`(?i)^(definitions|enforcement|audit|retro)(?:\s*$|\s*[(:—–/,&+]|\s+-)`)
	// retroRe also opens the Retro part when no other part encloses it, as in "Retro
	// action items".
	retroRe = regexp.MustCompile(`(?i)^retro\b`)

	causeHeadingRe = regexp.MustCompile(`(?i)^(?:(?:the|our|main|primary|actual|likely|underlying)\s+)*root[ -]causes?\b|^why this happened\b`)
	causeFixRe     = regexp.MustCompile(`(?i)root[ -]causes?\s+(?:fix|remed|follow)`)
	// causeInHeadingRe captures a cause that its heading states after a colon, or
	// after a dash.
	causeInHeadingRe = regexp.MustCompile(`(?i)root[ -]causes?[^:—–]*?(?::\s*(.+)|\s[—–-]\s*(.+))$`)
	causeLabelRe     = regexp.MustCompile(`(?i)^\s*(?:[-*]\s+|\d+\.\s+)?\*\*root[ -]causes?[^*]*\*\*:?\s*(.*)$`)

	criteriaRe = regexp.MustCompile(`(?i)\b(?:criteria|criterion|invariants?|exit conditions?|requirements?|should be true)\b`)
	brokenRe   = regexp.MustCompile(`(?i)broke|violat|fail|miss`)
	// topicRe matches a heading that introduces defects or causes without naming one.
	topicRe = regexp.MustCompile(`(?i)^(?:what (?:broke|happened|failed|went wrong)\b.*|(?:the )?(?:defects?|failures?|problems?|issues?|findings?|seams?|causes?)\W*|.*\b(?:factors|causes|reasons)\W*)$`)
	// asideRe matches a heading over evidence, background or a question.
	asideRe = regexp.MustCompile(`(?i)^(?:evidence|timeline|background|context|details?|impact|detection|references?|links?|notes?|how)\b|\?$`)

	// undecidedRe matches a statement that is still open, such as "TBD".
	undecidedRe = regexp.MustCompile(`(?i)^[^\p{L}\p{N}]*(?:(?:tbd|tba|todo|to be determined|none yet|not yet known|(?:still|under) investigat)\w*\b.*|(?:pending|unknown|n/?a|none)[^\p{L}\p{N}]*)?$`)
	// templateRe matches a placeholder that a template left behind.
	templateRe = regexp.MustCompile(`^(?:\[[^\[\]]*\]|<[^<>]*>)$`)
)

// UsesCurrentFormat reports whether a retro follows the current format. Only the
// current format has a part named Definitions or Enforcement.
func UsesCurrentFormat(content string) bool {
	return slices.ContainsFunc(readSections(content), func(s Section) bool {
		return s.Level > 1 && s.opens && (s.Part == PartDefinitions || s.Part == PartEnforcement)
	})
}

// ReadDocument reads a retro in the current format.
func ReadDocument(content string) *Document {
	d := &Document{Sections: readSections(content)}
	for i := 0; i < len(d.Sections); {
		n := 1 // the root-cause section and its subsections are read as one
		if s := d.Sections[i]; s.Part == PartRootCause {
			for i+n < len(d.Sections) && d.Sections[i+n].Part == PartRootCause && !d.Sections[i+n].opens {
				n++
			}
			// "Root causes" over one or more "Root cause: ..." only introduces them.
			intro := i+n < len(d.Sections) && d.Sections[i+n].Part == PartRootCause && d.Sections[i+n].Level > s.Level
			d.Causes = append(d.Causes, sectionCauses(d.Sections[i:i+n], !intro)...)
		} else {
			d.Causes = append(d.Causes, labelledCauses(s.Body)...)
		}
		i += n
	}
	d.Causes = distinct(d.Causes)
	d.Defects = definitionDefects(d.Sections)
	if len(d.Causes)+len(d.Defects) == 0 {
		d.Defects = otherCauses(d.Sections)
	}
	return d
}

// readSections splits a retro at its headings and assigns each section its part.
// The first section holds the lines before any heading, or under the title.
//
// A subsection stays in the part that encloses it, whatever it is called, unless it
// is headed as the root cause or names another part. A sibling or higher heading
// ends the part.
func readSections(content string) []Section {
	sections := []Section{{}}
	var open []int // indexes of the enclosing headings
	fence := ""
	titled := false
	for line := range strings.SplitSeq(hiddenRe.ReplaceAllString(content, ""), "\n") {
		cur := &sections[len(sections)-1]
		m := headingRe.FindStringSubmatch(line)
		if mark := fenceMark(line); mark != "" && (fence == "" || fence == mark) {
			if fence == "" {
				fence = mark
			} else {
				fence = ""
			}
		}
		if m == nil || fence != "" {
			cur.Body = append(cur.Body, line)
			continue
		}
		if len(m[1]) == 1 && !titled {
			titled = true
			continue
		}
		s := Section{Heading: markerRe.ReplaceAllString(plain(m[2]), ""), Level: len(m[1])}
		for len(open) > 0 && sections[open[len(open)-1]].Level >= s.Level {
			open = open[:len(open)-1]
		}
		var parent Section
		if len(open) > 0 {
			parent = sections[open[len(open)-1]]
			sections[open[len(open)-1]].split = true
		}
		s.Part, s.opens = partOf(parent.Part, s.Heading)
		s.role = roleOf(parent, s)
		sections = append(sections, s)
		open = append(open, len(sections)-1)
	}
	return sections
}

func fenceMark(line string) string {
	line = strings.TrimSpace(line)
	for _, mark := range []string{"```", "~~~"} {
		if strings.HasPrefix(line, mark) {
			return mark
		}
	}
	return ""
}

// partOf returns the part of a section and whether its heading opens that part.
func partOf(enclosing Part, heading string) (part Part, opens bool) {
	if m := partNameRe.FindStringSubmatch(heading); m != nil {
		return partNames[strings.ToLower(m[1])], true
	}
	if causeHeadingRe.MatchString(heading) && !causeFixRe.MatchString(heading) {
		return PartRootCause, true
	}
	if enclosing == PartNone && retroRe.MatchString(heading) {
		return PartRetro, true
	}
	return enclosing, false
}

func roleOf(parent, s Section) role {
	switch topic := topicRe.MatchString(s.Heading); {
	case s.opens && statesCriteria(s.Heading):
		return roleCriteria
	case s.opens:
		return roleFindings
	case parent.role == roleNamed || parent.role == roleEvidence || asideRe.MatchString(s.Heading):
		return roleEvidence
	case topic:
		return roleFindings
	case parent.role == roleCriteria || statesCriteria(s.Heading):
		return roleCriteria
	case len(strings.Fields(s.Heading)) >= statementWords:
		return roleNamed
	}
	return roleFindings
}

// statementWords is the length from which a heading states a finding, such as "The
// gate never ran". A shorter one, such as "In CI", is a topic over its findings.
const statementWords = 4

// sectionCauses returns what a root-cause section and its subsections state. Its own
// first paragraph counts when prose is set, unless its heading or a list already
// names the cause.
func sectionCauses(sections []Section, prose bool) []string {
	first := sections[0]
	var own []string
	if m := causeInHeadingRe.FindStringSubmatch(first.Heading); m != nil && (m[1] != "" || len(strings.Fields(m[2])) >= statementWords) {
		own = append(own, m[1]+m[2])
	}
	own = append(own, labelledCauses(first.Body)...)
	own = decided(append(own, items(first.Body, false)...))
	if len(own) == 0 && prose {
		own = decided([]string{firstParagraph(first.Body)})
	}
	prose = len(own) == 0
	for _, s := range sections[1:] {
		own = append(own, labelledCauses(s.Body)...)
		own = append(own, subsectionFindings(s, prose)...)
	}
	return own
}

// definitionDefects returns what the Definitions part says broke, in order.
func definitionDefects(sections []Section) []string {
	var out []string
	for _, s := range sections {
		switch {
		case s.Part != PartDefinitions:
		case s.opens:
			out = append(out, decided(items(s.Body, s.role == roleCriteria))...)
		default:
			out = append(out, subsectionFindings(s, true)...)
		}
	}
	return out
}

// subsectionFindings returns the causes or defects that a subsection names: its
// heading, or under a topic its items, or failing that its first paragraph (if prose
// is set), or a topic that stands alone.
func subsectionFindings(s Section, prose bool) []string {
	switch s.role {
	case roleEvidence:
		return nil
	case roleNamed:
		return decided([]string{s.Heading})
	case roleCriteria:
		return decided(items(s.Body, true))
	case roleFindings:
	}
	listed := items(s.Body, false)
	if found := decided(listed); len(found) > 0 {
		return found
	}
	if text := firstParagraph(s.Body); text != "" {
		if !prose {
			return nil
		}
		return decided([]string{text})
	}
	if s.split || topicRe.MatchString(s.Heading) || len(listed) > 0 {
		return nil // its subsections say, or nothing is decided under it
	}
	return decided([]string{s.Heading})
}

// otherCauses is the last resort: the items of a section outside the DEAR parts
// whose heading mentions a cause, a failure or a gap.
func otherCauses(sections []Section) []string {
	for _, s := range sections {
		h := strings.ToLower(s.Heading)
		mentions := strings.Contains(h, "cause") || strings.Contains(h, "failure") || strings.Contains(h, "gap")
		if s.Part == PartNone && mentions && !statesCriteria(h) {
			return decided(items(s.Body, false))
		}
	}
	return nil
}

func statesCriteria(label string) bool {
	return criteriaRe.MatchString(label) && !brokenRe.MatchString(label)
}

// decided drops the statements that say nothing yet, and Markdown emphasis.
func decided(statements []string) []string {
	var out []string
	for _, s := range statements {
		if s = plain(s); !undecidedRe.MatchString(s) && !templateRe.MatchString(s) {
			out = append(out, s)
		}
	}
	return out
}

func distinct(statements []string) []string {
	seen := map[string]bool{}
	return slices.DeleteFunc(statements, func(s string) bool {
		key := strings.ToLower(s)
		dup := seen[key]
		seen[key] = true
		return dup
	})
}

func plain(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "**", ""), "`", "")
	return strings.TrimSpace(s)
}

func labelledCauses(body []string) []string {
	var out []string
	for _, line := range visible(body) {
		if m := causeLabelRe.FindStringSubmatch(line); m != nil {
			out = append(out, m[1])
		}
	}
	return decided(out)
}

// Items returns the list items of a section, without code blocks and placeholders.
func (s Section) Items() []string {
	var out []string
	for _, line := range visible(s.Body) {
		if m := itemRe.FindStringSubmatch(line); m != nil && !isMetadata(m[1]) {
			out = append(out, m[1])
		}
	}
	return decided(out)
}

// items returns the list items that can be causes. Those under a label such as
// "**Acceptance criteria:**" are left out, and so is an item with such a label of
// its own. criteria says how the section starts.
func items(body []string, criteria bool) []string {
	var out []string
	for _, line := range visible(body) {
		if causeLabelRe.MatchString(line) {
			criteria = false // read by labelledCauses, items after it are causes
			continue
		}
		m := itemRe.FindStringSubmatch(line)
		if m == nil {
			var finding string
			if finding, criteria = readLabel(strings.TrimSpace(line), criteria); finding != "" {
				out = append(out, finding)
			}
			continue
		}
		switch label := labelRe.FindStringSubmatch(m[1]); {
		case label != nil && label[2] == "":
			criteria = statesCriteria(label[1])
		case label != nil && (statesCriteria(label[1]) || isMetadata(m[1])):
			// its own label says it is not a finding
		case !criteria:
			out = append(out, m[1])
		}
	}
	return out
}

// readLabel reads a line that is not a list item. It returns the finding of a line
// such as "**What broke:** the gate never ran", and whether the items after the line
// are criteria.
func readLabel(text string, criteria bool) (finding string, after bool) {
	if m := labelRe.FindStringSubmatch(text); m != nil {
		if topicRe.MatchString(m[1]) {
			finding = m[2]
		}
		return finding, statesCriteria(m[1])
	}
	if strings.HasSuffix(text, ":") {
		return "", statesCriteria(text)
	}
	return "", criteria
}

func isMetadata(item string) bool {
	m := labelRe.FindStringSubmatch(item)
	return m != nil && metaRe.MatchString(m[1])
}

// firstParagraph returns the first paragraph of prose. Lists, tables, quotes and
// lines that only introduce something are not prose.
func firstParagraph(body []string) string {
	var para []string
	for _, line := range visible(body) {
		t := strings.TrimSpace(line)
		m := labelRe.FindStringSubmatch(t)
		skip := t == "" || t == "---" || strings.ContainsAny(t[:1], "|>") || itemRe.MatchString(line) || (m != nil && m[2] == "")
		if !skip {
			para = append(para, t)
			continue
		}
		if len(para) > 0 {
			if text := strings.Join(para, " "); !strings.HasSuffix(text, ":") {
				return text
			}
			para = nil
		}
	}
	if text := strings.Join(para, " "); !strings.HasSuffix(text, ":") {
		return text
	}
	return ""
}

// visible returns the lines outside code blocks.
func visible(body []string) []string {
	var out []string
	fence := ""
	for _, line := range body {
		mark := fenceMark(line)
		switch {
		case fence == "" && mark != "":
			fence = mark
		case fence != "" && mark == fence:
			fence = ""
		case fence == "":
			out = append(out, line)
		}
	}
	return out
}
