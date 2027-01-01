package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeLessonsSection replaces the fixture's Prior lessons section.
func writeLessonsSection(t *testing.T, section string) string {
	t.Helper()
	dir := writeResearch(t, "Decision: build")
	path := filepath.Join(dir, researchDeliverable)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before, rest, found := strings.Cut(string(data), "## Prior lessons")
	_, after, next := strings.Cut(rest, "\n## ")
	if !found || !next {
		t.Fatal("fixture has no Prior lessons section followed by another")
	}
	if err := os.WriteFile(path, []byte(before+section+"\n\n## "+after), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestResearchCompletion_AcceptsPriorLessons(t *testing.T) {
	cases := map[string]string{
		"escaped labels":       "## Prior lessons\nSearched\\: archive for locks\nFound\\: none",
		"escaped entity text":  "## Prior lessons\nSearched: archive for \\&lt;terms\\&gt;\nFound: none",
		"leading comparison":   "## Prior lessons\nSearched: archive for locks\nFound: < 5ms delay per RETRO-1",
		"leading percentage":   "## Prior lessons\nSearched: archive for timeouts\nFound: <10% overhead per RETRO-1",
		"comment before text":  "## Prior lessons\nSearched: archive\nFound:\n\n<!-- note -->\n\nnone",
		"soft wrap":            "## Prior lessons\nSearched: archive for\nqueue locks\nFound: adopt\nretry deadlines",
		"metadata boundary":    "## Prior lessons\nSearched: archive\nOverlap: <percent>\nFound: none",
		"section boundary":     "## Prior lessons\nSearched: archive\nFound: none\n\n### Notes\nSee &lt;other&gt;",
		"block boundary":       "## Prior lessons\nSearched: archive\nFound: none\n\n---\n\nSee &lt;other&gt;",
		"numeric comparison":   "## Prior lessons\nSearched: latency < 1 second and > 2 ms\nFound: none",
		"inline code entities": "## Prior lessons\nSearched: literal `&lt;terms&gt;`\nFound: none",
		"HTML link label":      "## Prior lessons\nSearched: archive for locks\nFound: [<em>RETRO-1</em>](https://example.org/RETRO-1.md)",
		"HTML with attributes": "## Prior lessons\nSearched: <span class=\"source\">archive for locks</span>\nFound: <strong><em>none</em></strong>",
		"HTML continuation":    "## Prior lessons\nSearched: archive for locks\nFound:\n\n<span>None</span>",
		"link alone":           "## Prior lessons\nSearched: archive for locks\nFound: [RETRO-1](https://example.org/RETRO-1.md)",
		"autolink alone":       "## Prior lessons\nSearched: archive for locks  \nFound: <https://example.org/RETRO-1.md>",
		"labeled after empty":  "## Prior lessons\nSearched: archive for locks\nFound: [](https://example.org) adopt timeouts",
		"indented section":     "   ## Prior lessons\nSearched: archive for locks\nFound: none",
		"reference link":       "## Prior lessons\nSearched: archive for locks\nFound:\n\n[retro]: https://example.org/RETRO-1.md\n\n[RETRO-1][retro] calls for timeouts",
		"inline link":          "## Prior lessons\nSearched: archive for locks\nFound:\n\n[the lock retro](https://example.org/RETRO-1.md) suggests timeouts",
		"autolinks":            "## Prior lessons\nSearched: <https://example.org/retrospectives> for locks\nFound: <https://example.org/RETRO-1.md> so set an expiry",
		"continuation URL":     "## Prior lessons\nSearched:\nhttps://example.org/retrospectives for locks\nFound: none",
		"prose with colon":     "## Prior lessons\nSearched:\nChecked two locations: RETRO-*.md and retrospectives/ for locks\nFound: none",
		"labeled lesson":       "## Prior lessons\nSearched: archive for gates\n- **Found:**\n  - **Gate bypass:** require the hook (retrospectives/gate.md)",
		"lesson identifier":    "## Prior lessons\nSearched: archive for locks\nFound:\n  - RETRO-1: locks expire, so set a deadline",
		"nothing found":        "## Prior lessons\n\nSearched: the archive for \"lock\"; 0 matched\nFound: none",
		"bold labels":          "## Prior lessons\n**Searched**: the archive for lock\n__Found__: none",
		"bold":                 "## Prior lessons\n\n**Searched:** the archive for lock\n\n**Found:** none",
		"nested list":          "### Prior Lessons and incidents\n\n- Searched: the archive for lock\n- Found:\n  - RETRO-a.md: locks go stale, so this one expires",
		"subsections":          "## Prior lessons\n\n### How\n\nSearched: the archive for lock\n\n### What\n\nFound: none",
	}
	for name, section := range cases {
		if err := validateResearchCompletion(writeLessonsSection(t, section)); err != nil {
			t.Errorf("%s: rejected: %v", name, err)
		}
	}
}

func TestPriorLessonsAtEndOfDocument(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		for _, ending := range []string{"", newline} {
			dir := t.TempDir()
			body := strings.Join([]string{
				"# Research", "An earlier note <!-- with a hidden comment --> on locks.",
				"", "## Prior lessons", "Searched: archive for locks", "Found: none",
			}, newline) + ending
			if err := os.WriteFile(filepath.Join(dir, researchDeliverable), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := validatePriorLessons(dir, "complete RESEARCH"); err != nil {
				t.Errorf("newline %q, ending %q: %v", newline, ending, err)
			}
		}
	}
}

func TestResearchCompletion_RejectsMissingPriorLessons(t *testing.T) {
	const noSection, noSearch, noFinding = "no Prior lessons section", "after 'Searched:'", "after 'Found:'"
	cases := map[string]struct{ section, want string }{
		"template after an answer":      {"## Prior lessons\nSearched: archive\nFound: none\nFound: <lesson>", noFinding},
		"answer after a template":       {"## Prior lessons\nSearched: <where>\nSearched: archive\nFound: none", noSearch},
		"template in a later part":      {"## Prior lessons\nSearched: archive\nFound: none\n\n### More\nFound: <lesson>", noFinding},
		"placeholder with words":        {"## Prior lessons\nSearched: <where> for <terms>\nFound: none", noSearch},
		"placeholder with punctuation":  {"## Prior lessons\nSearched: archive for locks\nFound: <lesson> - <change>", noFinding},
		"placeholder before prose":      {"## Prior lessons\nSearched: archive for locks\nFound: <lessons or none>\n\nThis is a separate note.", noFinding},
		"placeholder in link text":      {"## Prior lessons\nSearched: archive for locks\nFound: [<lesson>](https://example.org)\n\nA later note.", noFinding},
		"empty link":                    {"## Prior lessons\nSearched: archive for locks\nFound: [](https://example.org/RETRO-1.md)", noFinding},
		"empty continuation link":       {"## Prior lessons\nSearched: archive for locks\nFound:\n\n[ ](https://example.org \"retro\")", noFinding},
		"empty reference link":          {"## Prior lessons\nSearched: [][retro]\nFound: none\n\n[retro]: https://example.org/archive", noSearch},
		"nonbreaking space":             {"## Prior lessons\nSearched: archive for locks\nFound: [&nbsp;](https://example.org)", noFinding},
		"HTML blank label":              {"## Prior lessons\nSearched: archive for locks\nFound: [<em>&nbsp;</em>](https://example.org)", noFinding},
		"HTML wrapped placeholder":      {"## Prior lessons\nSearched: archive for locks\nFound: <em><lesson></em>\n\nMore prose.", noFinding},
		"partial template":              {"## Prior lessons\nSearched: the archive for <terms>\nFound: none", noSearch},
		"empty markup":                  {"## Prior lessons\nSearched: archive for locks\nFound: <span></span>", noFinding},
		"comment only link":             {"## Prior lessons\nSearched: archive for locks\nFound: [<!-- source -->](https://example.org)", noFinding},
		"escaped metadata":              {"## Prior lessons\nSearched:\nOverlap\\: 20%\nFound: none", noSearch},
		"doubled escape":                {"## Prior lessons\nSearched\\\\: archive\nFound: none", noSearch},
		"escaped code label":            {"## Prior lessons\nSearched: archive\n`Found\\: none`", noFinding},
		"encoded template after prose":  {"## Prior lessons\nSearched: archive for &lt;terms&gt;\nFound: none", noSearch},
		"numeric template after prose":  {"## Prior lessons\nSearched: archive for &#60;terms&#62;\nFound: none", noSearch},
		"escaped template after prose":  {"## Prior lessons\nSearched: archive for \\<terms\\>\nFound: none", noSearch},
		"inline template after prose":   {"## Prior lessons\nSearched: archive\nFound: see `<lesson or none>`", noFinding},
		"formatted inline template":     {"## Prior lessons\nSearched: archive\nFound: see [&lt;**lesson**&gt;](https://example.org)", noFinding},
		"HTML block placeholder":        {"## Prior lessons\nSearched: archive\nFound:\n\n<lesson>\n\nThis is a separate note.", noFinding},
		"fenced answer":                 {"## Prior lessons\nSearched: archive\nFound:\n\n```md\n<lesson>\n```\n\nThis is a separate note.", noFinding},
		"indented code answer":          {"## Prior lessons\nSearched: archive\nFound:\n\n    <lesson>\n\nThis is a separate note.", noFinding},
		"quote answer":                  {"## Prior lessons\nSearched: archive\nFound:\n\n> example\n\nUnrelated.", noFinding},
		"rule after blank":              {"## Prior lessons\nSearched: archive\nFound:\n\n---\n\nUnrelated.", noFinding},
		"wrapped entity template":       {"## Prior lessons\nSearched: archive for\n&lt;terms&gt;\nFound: none", noSearch},
		"continuation template":         {"## Prior lessons\nSearched:\narchive for\n`<terms>`\nFound: none", noSearch},
		"wrapped name":                  {"## Prior lessons\nSearched: archive\nFound: apply &lt;lesson\nor none&gt;", noFinding},
		"wrapped inline HTML":           {"## Prior lessons\nSearched: archive for\n<terms>\nFound: none", noSearch},
		"wrapped list":                  {"## Prior lessons\n- Searched: archive\n- Found:\n  - RETRO-1\n  - &lt;change&gt;", noFinding},
		"inline example":                {"## Prior lessons\nSearched: archive for locks\n`Found: none`", noFinding},
		"multiline code example":        {"## Prior lessons\nSearched: archive for locks\nExample: `Searched: x\nFound: none`", noFinding},
		"multiline code example CRLF":   {"## Prior lessons\r\nSearched: archive for locks\r\nExample: `Searched: x\r\nFound: none`", noFinding},
		"encoded line break":            {"## Prior lessons\nSearched: archive for locks&#10;Found: none", noFinding},
		"named line break":              {"## Prior lessons\nSearched: archive for locks&NewLine;Found: none", noFinding},
		"quoted section":                {"> ## Prior lessons\n> Searched: archive for locks\n> Found: none", noSection},
		"quoted fields":                 {"## Prior lessons\n> Searched: archive for locks\n> Found: none", noSearch},
		"indented sibling heading":      {"## Prior lessons\nSearched: archive for locks\n  ## Other\nFound: none", noFinding},
		"indented subsection":           {"## Prior lessons\nSearched: archive for locks\nFound:\n   ### Other\nSome unrelated text", noFinding},
		"invisible definition":          {"## Prior lessons\nSearched: archive for locks\nFound:\n\n[retro]: https://example.org/RETRO-1.md", noFinding},
		"multiline definition":          {"## Prior lessons\nSearched: archive for locks\nFound:\n\n  [retro]:\n   https://example.org/RETRO-1.md\n   \"Past work\"", noFinding},
		"setext sibling":                {"## Prior lessons\nSearched: archive for locks\n\nOther\n-----\nFound: none", noFinding},
		"metadata as search":            {"## Prior lessons\nSearched:\nOverlap: 87%\nFound: none", noSearch},
		"bold metadata as result":       {"## Prior lessons\nSearched: archive for queue\nFound:\n- **Reuse Strategy:** adapt", noFinding},
		"nested fenced template":        {"## Prior lessons\n- Example:\n    ```md\n    Searched: archive for queue\n    Found: none\n    ```", noSearch},
		"hidden template":               {"## Prior lessons\n<!--\nSearched: sample\nFound: none\n-->", noSearch},
		"no section":                    {"", noSection},
		"heading in a fence":            {"```\n## Prior lessons\nSearched: x\nFound: none\n```", noSection},
		"heading after blank":           {"## Prior lessons\nSearched:\n### Findings\nFound: none", noSearch},
		"fenced template":               {"## Prior lessons\n```md\nSearched: our archive for queue\nFound: none\n```", noSearch},
		"blank before routing decision": {"## Prior lessons\nSearched: archive for queue\nFound:\nDecision: build", noFinding},
		"wrapped placeholder":           {"## Prior lessons\nSearched: archive for queue\nFound: `<lesson or none>`", noFinding},
		"empty section":                 {"## Prior lessons", noSearch},
		"no search":                     {"## Prior lessons\n\nFound: none", noSearch},
		"CRLF blank line":               {"## Prior lessons\r\nSearched:\r\n\r\nFound: none", noSearch},
		"empty search":                  {"## Prior lessons\n\nSearched:\nFound: none", noSearch},
		"no finding":                    {"## Prior lessons\n\nSearched: the archive for lock", noFinding},
		"placeholder":                   {"## Prior lessons\n\nSearched: the archive for lock\nFound: <lessons or none>", noFinding},
		"answer elsewhere":              {"## Prior lessons\n\nSearched: the archive for lock\n\n## Other\n\nFound: none", noFinding},
	}
	for name, tc := range cases {
		err := validateResearchCompletion(writeLessonsSection(t, tc.section))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want %q, got %v", name, tc.want, err)
			continue
		}
		if !strings.Contains(err.Error(), "Search the past retrospectives") {
			t.Errorf("%s: error should say how to fix it, got %v", name, err)
		}
	}
}

// TestDesignStart_IgnoresMissingPriorLessons pins that a session which
// completed RESEARCH before this requirement existed can still start DESIGN.
func TestDesignStart_IgnoresMissingPriorLessons(t *testing.T) {
	if err := validateResearchContent(writeLessonsSection(t, "")); err != nil {
		t.Errorf("DESIGN start re-checked Prior lessons: %v", err)
	}
}

// An answer that shows nothing on the page is no answer.
func TestPriorLessonsRejectInvisibleAnswers(t *testing.T) {
	for _, s := range []string{"&#8203;", "&ZeroWidthSpace;", "\u200b"} {
		d := writeLessonsSection(t, "## Prior lessons\nSearched: archive for locks\nFound: "+s)
		if validateResearchCompletion(d) == nil {
			t.Errorf("accepted invisible answer %q", s)
		}
	}
}
