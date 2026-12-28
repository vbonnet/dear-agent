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

// Section is one heading of a retro and the lines under it, up to the next heading.
type Section struct {
	Heading string // without its number or letter: "Audit" for "## 3. Audit"
	Level   int
	Part    Part
	Body    []string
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
	itemRe    = regexp.MustCompile(`^\s*(?:\d+\.|[-*])\s+(.*\S)\s*$`)
	// labelRe matches a bold label, with its colon inside or outside the bold.
	labelRe = regexp.MustCompile(`^\*\*([^*]+)(?::\*\*|\*\*:)\s*(.*)$`)
	metaRe  = regexp.MustCompile(`(?i)^(?:date|severity|status|authors?|owners?)$`)

	partNames = map[string]Part{
		"definitions": PartDefinitions, "enforcement": PartEnforcement, "audit": PartAudit, "retro": PartRetro,
	}
	partPrefixRe = regexp.MustCompile(`(?i)^(definitions|enforcement|audit|retro)`)
	// partNameRe is a part's name with at most a gloss: "Audit" or "Audit (what was
	// fixed)", but not "Audit follow-ups".
	partNameRe = regexp.MustCompile(`(?i)^(definitions|enforcement|audit|retro)(?:\s*$|\s*[(:—–]|\s+-)`)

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
// current format has a Definitions or an Enforcement heading.
func UsesCurrentFormat(content string) bool {
	return slices.ContainsFunc(readSections(content), func(s Section) bool {
		m := partPrefixRe.FindStringSubmatch(s.Heading)
		return s.Level > 1 && m != nil && (partNames[strings.ToLower(m[1])] == PartDefinitions || partNames[strings.ToLower(m[1])] == PartEnforcement)
	})
}

// ReadDocument reads a retro in the current format.
func ReadDocument(content string) *Document {
	d := &Document{Sections: readSections(content)}
	for i := 0; i < len(d.Sections); {
		n := 1 // the root-cause section and its subsections are read as one
		if s := d.Sections[i]; s.Part == PartRootCause {
			for i+n < len(d.Sections) && d.Sections[i+n].Part == PartRootCause && d.Sections[i+n].Level > s.Level {
				n++
			}
			d.Causes = append(d.Causes, sectionCauses(d.Sections[i:i+n])...)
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
	var open []Section // the enclosing headings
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
		s := Section{Heading: markerRe.ReplaceAllString(m[2], ""), Level: len(m[1])}
		for len(open) > 0 && open[len(open)-1].Level >= s.Level {
			open = open[:len(open)-1]
		}
		enclosing := PartNone
		if len(open) > 0 {
			enclosing = open[len(open)-1].Part
		}
		s.Part = partOf(enclosing, s.Heading)
		open = append(open, s)
		sections = append(sections, s)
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

func partOf(enclosing Part, heading string) Part {
	if m := partNameRe.FindStringSubmatch(heading); m != nil {
		return partNames[strings.ToLower(m[1])]
	}
	if causeHeadingRe.MatchString(heading) && !causeFixRe.MatchString(heading) {
		return PartRootCause
	}
	if enclosing != PartNone {
		return enclosing
	}
	if m := partPrefixRe.FindStringSubmatch(heading); m != nil {
		return partNames[strings.ToLower(m[1])]
	}
	return PartNone
}

// sectionCauses returns what a root-cause section and its subsections state. Its own
// first paragraph counts unless its heading or a list already names the cause.
func sectionCauses(sections []Section) []string {
	first := sections[0]
	var own []string
	if m := causeInHeadingRe.FindStringSubmatch(first.Heading); m != nil && (m[1] != "" || isStatement(m[2])) {
		own = append(own, m[1]+m[2])
	}
	own = append(own, labelledCauses(first.Body)...)
	own = decided(append(own, items(first.Body, false)...))
	if len(own) == 0 {
		own = decided([]string{firstParagraph(first.Body)})
	}
	prose := len(own) == 0
	for _, s := range sections[1:] {
		own = append(own, subsectionFindings(s, prose)...)
	}
	return own
}

// definitionDefects returns what the Definitions part says broke, in order.
func definitionDefects(sections []Section) []string {
	var out []string
	partLevel, criteriaLevel := 0, 0 // 0 is outside
	for _, s := range sections {
		if s.Level <= criteriaLevel {
			criteriaLevel = 0
		}
		if s.Level <= partLevel {
			partLevel = 0
		}
		if s.Part != PartDefinitions {
			continue
		}
		outer := partLevel == 0 || partNameRe.MatchString(s.Heading)
		if outer {
			partLevel = s.Level
		}
		if criteriaLevel == 0 && statesCriteria(s.Heading) {
			criteriaLevel = s.Level
		}
		switch {
		case outer:
			out = append(out, decided(items(s.Body, criteriaLevel > 0))...)
		case criteriaLevel == 0 || topicRe.MatchString(s.Heading):
			out = append(out, subsectionFindings(s, true)...)
		}
	}
	return out
}

// subsectionFindings returns the causes or defects that a subsection names. A heading
// of four words or more is the finding, and the lines under it are its evidence. A
// shorter one, such as "In CI", is a topic: its items are the findings, or failing
// that its first paragraph (if prose is set), or the heading itself.
func subsectionFindings(s Section, prose bool) []string {
	if asideRe.MatchString(s.Heading) {
		return nil
	}
	topic := topicRe.MatchString(s.Heading) || causeHeadingRe.MatchString(s.Heading)
	if !topic && isStatement(s.Heading) {
		return decided([]string{s.Heading})
	}
	if found := decided(append(labelledCauses(s.Body), items(s.Body, false)...)); len(found) > 0 {
		return found
	}
	if text := firstParagraph(s.Body); text != "" {
		if !prose {
			return nil
		}
		return decided([]string{text})
	}
	if topic || len(items(s.Body, false)) > 0 { // nothing decided under it
		return nil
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

func isStatement(text string) bool {
	return len(strings.Fields(text)) >= 4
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
		text, isItem := strings.TrimSpace(line), false
		if m := itemRe.FindStringSubmatch(line); m != nil {
			text, isItem = m[1], true
		}
		m := labelRe.FindStringSubmatch(text)
		switch {
		case m != nil && isItem && m[2] != "":
			if statesCriteria(m[1]) || isMetadata(text) {
				continue
			}
		case m != nil:
			criteria = statesCriteria(m[1])
			continue
		case !isItem && strings.HasSuffix(text, ":"):
			criteria = statesCriteria(text)
		}
		if isItem && !criteria {
			out = append(out, text)
		}
	}
	return out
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
