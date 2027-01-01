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

	opener int  // index of the section that opens its part
	intro  bool // it only introduces the root-cause headings nested in it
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
	// causeFixRe matches a heading or label about acting on a root cause.
	causeFixRe = regexp.MustCompile(`(?i)root[ -]causes?\s+(?:fix|remed|follow|prevent|mitigat|eliminat|resol|correct|action|address)`)
	// actionRe matches a heading about acting on a cause or a failure.
	actionRe = regexp.MustCompile(`(?i)\b(?:fix|remed|follow|prevent|mitigat|eliminat|resol|correct|action|address|clos)`)
	// causeInHeadingRe captures a cause that its heading states after a colon, or
	// after a dash.
	causeInHeadingRe = regexp.MustCompile(`(?i)root[ -]causes?[^:—–]*?(?::\s*(.+)|\s[—–-]\s*(.+))$`)
	// causeLabelRe matches a line that opens with the label, in bold or plain:
	// "Root cause: ...". A mention further on in a sentence is no label.
	causeLabelRe = regexp.MustCompile(`(?i)^\s*(?:(?:[-*+]|\d+[.)])\s+)?(?:\*\*root[ -]causes?[^*]*(?:[:.]\*\*|\*\*\s*(?:[:—–]|-\s|$))|[*_]?root[ -]causes?(?:\s*\([^)]*\)|\s+(?:of|for)\s[^:]*)?(?::[*_]?|[*_]:))\s*(.*)$`)

	criteriaRe = regexp.MustCompile(`(?i)\b(?:criteria|criterion|invariants?|exit conditions?|requirements?|should be true)\b`)
	brokenRe   = regexp.MustCompile(`(?i)broke|violat|fail|miss`)
	// topicRe matches a heading that introduces defects or causes without naming one.
	topicRe = regexp.MustCompile(`(?i)^(?:what (?:broke|happened|failed|went wrong)\b.*|(?:the )?(?:defects?|failures?|problems?|issues?|findings?|seams?|causes?)\W*|.*\b(?:factors|causes|reasons)\W*)$`)
	// asideRe matches a heading over evidence, background or a question: "Evidence
	// from CI" or "CI logs", but not "Detection gap".
	asideRe = regexp.MustCompile(`(?i)^(?:evidence|timeline|background|context|details?|impact|detection|references?|links?|notes?)(?:\s*$|\s*[(:—–/,&]|\s+(?:of|from|for|and|on|in)\b)|\b(?:evidence|timeline|logs|references)$|^how\b|\?$`)

	// undecidedRe matches a statement that is still open, such as "TBD".
	undecidedRe = regexp.MustCompile(`(?i)^[^\p{L}\p{N}]*(?:(?:tbd|tba|todo|to be determined|none yet|not yet known|(?:still|under) investigat)\w*\b.*|(?:pending|unknown|n/?a|none)[^\p{L}\p{N}]*)?$`)
	// emptyRe matches an action that is only a marker. "TODO: gate merges" is one.
	emptyRe = regexp.MustCompile(`(?i)^[^\p{L}\p{N}]*(?:tbd|tba|todo|to be determined|none yet|none|pending|unknown|n/?a)?[^\p{L}\p{N}]*$`)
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
	stated := map[int]bool{} // by opener: a root-cause section that states a cause itself
	for i, s := range d.Sections {
		var causes []string
		switch {
		case s.Part != PartRootCause:
			causes = labelledCauses(s.Body)
		case s.opens:
			causes = ownCauses(s)
			stated[i] = len(causes) > 0
		default:
			causes = append(labelledCauses(s.Body), subsectionFindings(s, !stated[s.opener])...)
		}
		d.Causes = append(d.Causes, causes...)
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
		fence = nextFence(fence, line)
		m := headingRe.FindStringSubmatch(line)
		if m == nil || fence != "" {
			cur := &sections[len(sections)-1]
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
		parent := Section{}
		if len(open) > 0 {
			parent = sections[open[len(open)-1]]
			sections[open[len(open)-1]].split = true
		}
		s.Part, s.opens = partOf(parent.Part, s.Heading)
		s.role = roleOf(parent, s)
		s.opener = parent.opener
		if s.opens {
			s.opener = len(sections)
			sections[parent.opener].intro = s.Part == PartRootCause && parent.Part == PartRootCause || sections[parent.opener].intro
		}
		open = append(open, len(sections))
		sections = append(sections, s)
	}
	return sections
}

// nextFence returns the mark of the code block that is open after a line, or "".
func nextFence(fence, line string) string {
	switch mark := fenceMark(line); {
	case fence == "":
		return mark
	case mark == fence:
		return ""
	}
	return fence
}

func fenceMark(line string) string {
	line = strings.TrimSpace(line)
	for _, mark := range []string{"```", "~~~"} {
		if rest, ok := strings.CutPrefix(line, mark); ok && !strings.Contains(rest, mark) {
			return mark // not "```inline```"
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

// ownCauses returns what a root-cause section states before its subsections: in its
// heading, on labelled lines or in a list, or else in its first paragraph.
func ownCauses(s Section) []string {
	var own []string
	if m := causeInHeadingRe.FindStringSubmatch(s.Heading); m != nil && (m[1] != "" || len(strings.Fields(m[2])) >= statementWords) {
		own = append(own, m[1]+m[2])
	}
	own = append(own, labelledCauses(s.Body)...)
	own = decided(append(own, items(s.Body, false)...))
	if len(own) == 0 && !s.intro {
		own = decided([]string{firstParagraph(s.Body)})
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

// otherCauses is the last resort: the items of the first section outside the DEAR
// parts that lists any under a heading that mentions a cause, a failure or a gap.
func otherCauses(sections []Section) []string {
	for _, s := range sections {
		h := strings.ToLower(s.Heading)
		mentions := strings.Contains(h, "cause") || strings.Contains(h, "failure") || strings.Contains(h, "gap")
		if s.Part == PartNone && mentions && s.role != roleCriteria && s.role != roleEvidence && !actionRe.MatchString(h) {
			if found := decided(items(s.Body, false)); len(found) > 0 {
				return found
			}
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
		if text, ok := causeLabel(line); ok {
			out = append(out, text)
		}
	}
	return decided(out)
}

// causeLabel returns the text of a line labelled as a root cause, which can be empty.
func causeLabel(line string) (string, bool) {
	m := causeLabelRe.FindStringSubmatch(line)
	if m == nil || causeFixRe.MatchString(line[:len(line)-len(m[1])]) {
		return "", false
	}
	return m[1], true
}

// Items returns the list items of a section, without code blocks, metadata and empty
// placeholders.
func (s Section) Items() []string {
	var out []string
	for _, line := range visible(s.Body) {
		if m := itemRe.FindStringSubmatch(line); m != nil && !isMetadata(m[1]) {
			if text := plain(m[1]); !emptyRe.MatchString(text) && !templateRe.MatchString(text) {
				out = append(out, text)
			}
		}
	}
	return out
}

// items returns the list items that can be causes or defects. underCriteria says that
// the heading introduces what should be true.
func items(body []string, underCriteria bool) []string {
	r := itemReader{underCriteria: underCriteria, criteria: underCriteria}
	for _, line := range visible(body) {
		if text, ok := causeLabel(line); ok {
			if text == "" {
				r.label("causes", "")
			}
			continue // its text is read by labelledCauses
		}
		text := strings.TrimSpace(line)
		m := itemRe.FindStringSubmatch(line)
		if m != nil {
			text = m[1]
		}
		label := labelRe.FindStringSubmatch(text)
		switch {
		case label != nil && (m == nil || label[2] == ""):
			r.label(label[1], label[2])
		case m != nil:
			r.item(text, label)
		case strings.HasSuffix(text, ":"):
			r.label(strings.TrimSuffix(text, ":"), "")
		}
	}
	return r.found
}

// itemReader follows the labels between the items of a section. A label such as
// "**Acceptance criteria:**" covers the items up to the next label, or just the item
// it opens.
type itemReader struct {
	underCriteria bool
	criteria      bool
	found         []string
}

func (r *itemReader) label(name, text string) {
	if namesFindings(name) {
		r.underCriteria = false
		if text != "" {
			r.found = append(r.found, text) // "**What broke:** the gate never ran"
		}
	}
	r.criteria = r.underCriteria || statesCriteria(name)
}

func (r *itemReader) item(text string, label []string) {
	if r.criteria || label != nil && (statesCriteria(label[1]) || isMetadata(text) || causeFixRe.MatchString(label[1])) {
		return
	}
	r.found = append(r.found, text)
}

func namesFindings(label string) bool {
	return topicRe.MatchString(label) || (criteriaRe.MatchString(label) && brokenRe.MatchString(label))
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
		before := fence
		if fence = nextFence(fence, line); before == "" && fence == "" {
			out = append(out, line)
		}
	}
	return out
}
