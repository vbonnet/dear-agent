package ops

import (
	"regexp"
	"strings"

	"github.com/vbonnet/dear-agent/pkg/retrolint"
)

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
		key := strings.ToLower(a.Description) + "|" + a.PR + "|" + a.Bead
		if a.Description == "" || seen[key] {
			return
		}
		seen[key] = true
		lens.Actions = append(lens.Actions, a)
	}
	add := func(desc string) { addAction(newAction(desc, stripMarkdownEmphasis(desc))) }

	if doc.current != nil {
		for _, a := range currentActions(doc.current.Sections) {
			addAction(a)
		}
		return lens
	}
	for i := range doc.sections {
		s := &doc.sections[i]
		// Whole-section scan when the heading itself is remediation-flavored
		// (e.g. "## Refine", "## Follow-ups").
		if headingMatchesAny(s.heading, remediationHeadings) {
			for _, item := range listItems(s.body) {
				add(item)
			}
			for _, row := range tableActionRows(s.body) {
				add(row)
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

// currentActions returns the actions of a retro in the current format: the checks
// under Enforcement, the linked fixes under Audit, and in any part the sections,
// lead-ins and checklists that hold follow-ups. Follow-up sections include their
// subsections.
func currentActions(sections []retrolint.Section) []RemediationAction {
	var out []RemediationAction
	followUp := retrolint.Section{} // the enclosing follow-up section, level 0 outside
	for _, s := range sections {
		if s.Level <= followUp.Level || s.Part != followUp.Part {
			followUp = retrolint.Section{}
		}
		if followUp.Level == 0 && headingMatchesAny(s.Heading, remediationHeadings) {
			followUp = s
		}
		switch {
		case s.Part == retrolint.PartAudit:
			// Audit also holds verification results, so only an entry that links a
			// pull request or a bead is a fix.
			for _, a := range sectionActions(s) {
				if a.PR != "" || a.Bead != "" {
					out = append(out, a)
				}
			}
			continue
		case s.Part == retrolint.PartEnforcement || followUp.Level > 0:
			out = append(out, sectionActions(s)...)
		default:
			for _, item := range leadInActionItems(s.Body) {
				out = append(out, newAction(item, item))
			}
		}
		if s.Part != retrolint.PartDefinitions { // a checklist there holds criteria
			for _, item := range checklistItems(s.Body) {
				out = append(out, newAction(item, item))
			}
		}
	}
	return out
}

// sectionActions returns one action per table row and list item of a section.
func sectionActions(s retrolint.Section) []RemediationAction {
	out := tableActions(s.Body)
	for _, item := range s.Items() {
		out = append(out, newAction(item, item))
	}
	return out
}

// newAction builds an action. Its references are read from source, which for a
// table is the whole row: the link often sits in a column of its own.
func newAction(desc, source string) RemediationAction {
	desc = strings.TrimSpace(stripMarkdownEmphasis(desc))
	return RemediationAction{Bead: firstMatch(beadRe, source), PR: firstPR(source), Description: desc}
}

var (
	// referenceRe matches a URL, or a shorthand such as "PR #12" or "#12".
	referenceRe = regexp.MustCompile(`(?i)https?://[^\s|()<>\]]+|\bPR[ -]?#?(\d{2,})\b|#(\d{2,})\b`)
	prURLRe     = regexp.MustCompile(`(?i)^https?://(?:www\.)?github\.com/[^/]+/[^/]+/pull/(\d+)(?:[/?#].*)?$`)
	// mdLinkRe and urlRe match a link's Markdown and a bare URL.
	mdLinkRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	urlRe    = regexp.MustCompile(`https?://[^\s|)>]+`)
	// tableRuleRe matches the line between a table's header and its rows.
	tableRuleRe = regexp.MustCompile(`^\s*\|?[\s:|-]*---[\s:|-]*$`)
)

// firstPR returns the first pull request reference in reading order as "#N", or
// "". A URL counts only when it is that of a GitHub pull request.
func firstPR(s string) string {
	for _, m := range referenceRe.FindAllStringSubmatch(s, -1) {
		if number := m[1] + m[2]; number != "" {
			return "#" + number
		}
		if u := prURLRe.FindStringSubmatch(strings.TrimRight(m[0], ".,;:*`")); u != nil {
			return "#" + u[1]
		}
	}
	return ""
}

// tableActions returns one action per table row, with the row's references. The
// description is chosen by the text a reader sees, so a long URL does not win.
func tableActions(body []string) []RemediationAction {
	var out []RemediationAction
	for i, line := range body {
		if i+1 < len(body) && strings.HasPrefix(strings.TrimSpace(line), "|") && tableRuleRe.MatchString(body[i+1]) {
			continue // the header
		}
		visible := urlRe.ReplaceAllString(mdLinkRe.ReplaceAllString(line, "$1"), "")
		for _, desc := range tableActionRows([]string{visible}) {
			out = append(out, newAction(desc, line))
		}
	}
	return out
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
