package retrolint

import (
	"slices"
	"strings"
	"testing"
)

const defect = "- A change was untested\n"

func TestRLINT14_CausesComeFromWhatTheRetroStates(t *testing.T) {
	broke := []string{"A change was untested"}
	for _, tc := range []struct {
		name, body      string
		causes, defects []string
	}{
		{"definitions only", defect, nil, broke},
		{"heading", defect + "## Root cause: the gate never ran\n", []string{"the gate never ran"}, broke},
		{"heading with a dash", defect + "## Root cause — the gate never ran\n", []string{"the gate never ran"}, broke},
		{"gloss after a dash", defect + "## Root cause — analysis\n- The gate never ran\n", []string{"The gate never ran"}, broke},
		{"statement heading over evidence", defect + "## Root cause\n### The gate never ran\n- Run 12 was skipped\n", []string{"The gate never ran"}, broke},
		{"topic heading over a cause", defect + "## Root cause\n### In CI\n- The gate never ran\n### Runner\nThe image was stale.\n", []string{"The gate never ran", "The image was stale."}, broke},
		{"short heading alone", defect + "## Root cause\n### Stale cache\n", []string{"Stale cache"}, broke},
		{"own prose over evidence", defect + "## Root cause\nThe gate never ran.\n### Timeline\n- 10:00 merged\n", []string{"The gate never ran."}, broke},
		{"introduction", defect + "## Root cause\nTwo things went wrong:\n- The gate never ran\n", []string{"The gate never ran"}, broke},
		{"label and section agree", "**Root cause:** the gate never ran\n" + defect + "## Root cause\n- The gate never ran\n", []string{"the gate never ran"}, broke},
		{"undecided", defect + "## Root cause: TBD\n### In CI\nUnder investigation.\n### Runner\n- TBD\n", nil, broke},
		{"evidence below evidence", defect + "## Root cause\nThe gate never ran.\n### Evidence\n#### CI logs\n- Run 12 finished\n", []string{"The gate never ran."}, broke},
		{"evidence below a statement", defect + "## Root cause\n### The gate never ran\n#### CI logs\n- Run 12 finished\n", []string{"The gate never ran"}, broke},
		{"nested cause headings", defect + "## Root causes\nWe found two.\n### Root cause: the gate never ran\n### Root cause: the image was stale\nIt was from May.\n", []string{"the gate never ran", "the image was stale"}, broke},
		{"plain label", defect + "Root cause: the gate never ran\n", []string{"the gate never ran"}, broke},
		{"plain label with a gloss", defect + "- Root cause (one line): the gate never ran\n", []string{"the gate never ran"}, broke},
		{"mention", "- Add root cause: field to the form\n" + defect + "The root cause: see below.\n", nil, []string{"Add root cause: field to the form", "A change was untested"}},
		{"last resort", "Main broke.\n## Failure modes\n- The gate never ran\n", nil, []string{"The gate never ran"}},
		{"last resort skips empty sections", "Main broke.\n## Failure modes\nSee below.\n## Causes\n- TBD\n## Gaps\n- The gate never ran\n## More gaps\n- Another\n", nil, []string{"The gate never ran"}},
		{"bold words are no label", defect + "## Retro\n- **Root cause** fix: pinned\n- **Root cause** analysis took a day\n", nil, broke},
		{"colon outside bold", defect + "**Root cause**: the gate never ran\n", []string{"the gate never ran"}, broke},
		{"dash after bold", defect + "**Root cause** — the gate never ran\n", []string{"the gate never ran"}, broke},
		{"no last resort from fixes", "Main broke.\n## Root cause remediation\n- Pin it\n## Root cause follow-ups\n- Pin it\n## Gaps closed\n- Pin it\n", nil, nil},
		{"template", defect + "## Root cause: [describe the failure]\n- <one line>\n", nil, broke},
		{"inside audit", defect + "## Audit\n### Root cause\n- The gate never ran\n### Checks\n- Ran it\n", []string{"The gate never ran"}, broke},
		{"labelled fix of a root cause", defect + "## Retro\n- **Root cause remediation:** pin it\n**Root cause fix:** pinned\n", nil, broke},
		{"fix of a root cause", defect + "## Audit\n### Root cause fixed\n- Ran it\n", nil, broke},
		{"code and comments", defect + "```sh\n# Root cause: a comment\n- not an item\n```\n<!-- ## Root cause: a hint -->\n", nil, broke},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := ReadDocument("# Retro\n\n## Definitions\n" + tc.body)
			if !slices.Equal(d.Causes, tc.causes) || !slices.Equal(d.Defects, tc.defects) {
				t.Errorf("causes %q, defects %q; want %q, %q", d.Causes, d.Defects, tc.causes, tc.defects)
			}
		})
	}
}

func TestRLINT15_CriteriaAreNotDefects(t *testing.T) {
	const rule = "- Every change is tested\n"
	broke := []string{"A change was untested"}
	for _, tc := range []struct {
		name, content string
		want          []string
	}{
		{"criteria heading", "## Definitions — acceptance criteria\n" + rule, nil},
		{"criteria subsection", "## Definitions\n" + defect + "### Acceptance criteria\n#### For merges\n" + rule, broke},
		{"defects inside criteria", "## Definitions — invariants\n" + rule + "### What broke\n" + defect, broke},
		{"topic inside defects inside criteria", "## Definitions — invariants\n" + rule + "### What broke\n#### In CI\n" + defect, broke},
		{"definitions inside criteria", "## Definitions — invariants\n" + rule + "### Definitions — what broke\n" + defect, broke},
		{"evidence below evidence", "## Definitions\n" + defect + "### Evidence\n#### CI logs\n- Run 12 finished\n", broke},
		{"topic over a topic", "## Definitions\n### In CI\n#### Linux\n" + defect, broke},
		{"label with text", "## Definitions\n**Invariant:** every change is tested\n\n**What broke:** A change was untested\n", broke},
		{"inline code and a gap", "## Definitions\n```ls``` failed\n### Detection gap\n" + defect, broke},
		{"other headings", "## Definitions\n" + defect + "## Definitions of done\n" + rule, broke},
		{"label", "## Definitions\n**Acceptance criteria**:\n" + rule + "**What broke:**\n" + defect, broke},
		{"broken invariant", "## Definitions — the invariant violated\n" + defect, broke},
		{"question", "## Definitions\n" + defect + "### Can the filter be refined?\n- No\n", broke},
		{"metadata", "## Definitions\n- **Severity:** P1\n" + defect, broke},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if d := ReadDocument(tc.content); len(d.Causes) != 0 || !slices.Equal(d.Defects, tc.want) {
				t.Errorf("causes %q, defects %q; want none, %q", d.Causes, d.Defects, tc.want)
			}
		})
	}
}

// Adding a subsection heading must not move its lines to another part, and neither
// may a part nested under another one stay in it.
func TestRLINT16_SubsectionsKeepTheirPart(t *testing.T) {
	names := map[string]Part{"Definitions": PartDefinitions, "2. Enforcement": PartEnforcement, "A — Audit": PartAudit, "Retro (prevention)": PartRetro}
	for outer, part := range names {
		for _, sub := range []string{"Browser", "Audit follow-ups", "Enforcement gaps", "Retro of the rollout", "Fixes", "Failure modes"} {
			d := ReadDocument("## " + outer + "\n### " + sub + "\n#### Linux\n- x\n## Notes\n- y\n")
			if got := partsOf(d); !slices.Equal(got, []Part{PartNone, part, part, part, PartNone}) {
				t.Errorf("%s / %s: parts = %v", outer, sub, got)
			}
		}
		for inner, want := range names {
			d := ReadDocument("## " + outer + "\n### " + inner + "\n- x\n### Browser\n- y\n")
			if got := partsOf(d); !slices.Equal(got, []Part{PartNone, part, want, part}) {
				t.Errorf("%s / %s: parts = %v", outer, inner, got)
			}
		}
	}
}

func TestSectionItems(t *testing.T) {
	d := ReadDocument("## Enforcement\n- TODO\n- TODO: gate merges (ce-abc1)\n- **Owner:** me\n- None yet.\n- [name it]\n- Run preflight\n")
	if got := d.Sections[1].Items(); !slices.Equal(got, []string{"TODO: gate merges (ce-abc1)", "Run preflight"}) {
		t.Errorf("items = %q", got)
	}
}

func partsOf(d *Document) []Part {
	var out []Part
	for _, s := range d.Sections {
		out = append(out, s.Part)
	}
	return out
}

func TestUsesCurrentFormat(t *testing.T) {
	for content, want := range map[string]bool{
		"## Definitions\n": true, "### E — Enforcement: none yet\n": true,
		"## Define\n## Enforce\n## Audit\n": false, "# Definitions of done\n": false, "## Audit\n## Definitions of done\n## Enforcement gaps\n": false, "```\n## Enforcement\n```\n": false,
	} {
		if got := UsesCurrentFormat(content); got != want {
			t.Errorf("UsesCurrentFormat(%q) = %v", content, got)
		}
	}
}

// Every way to lay out one defect, one cause and what is neither, combined. Lines
// marked X or E are other parts and evidence, and must never be reported.
func TestDocumentLayouts(t *testing.T) {
	definitions := []string{"Definitions", "Definitions — what broke", "D — Definitions"}
	wrappers := []string{
		"", "### In CI\n", "### What broke\n", "### In CI\n#### Linux\n", "### What broke\n#### In CI\n", "**What broke:**\n",
		"### Acceptance criteria\n- C must hold\n### What broke\n#### In CI\n", "### Evidence\n- E one\n### In CI\n",
	}
	others := []string{
		"", "### Evidence\n- E one\n#### Logs\n- E two\n", "### Timeline\n1. E one\n", "### Can it recur?\n- E no\n",
		"### Acceptance criteria\n- C must hold\n**CI:**\n- C ci\n\nLocally:\n- C local\n#### For merges\n- C two\n", "### Enforcement\n- X check\n#### Runner\n- X two\n",
		"### Audit\n- **Root cause fix:** X (PR #12)\n- X fix (PR #12)\n", "### Retro — next time\n- X prevent\n", "```\n- X code\n## Root cause: X\n```\n",
	}
	causes := []struct{ text, want string }{
		{"", ""}, {"## Root cause\nTBD\n", ""}, {"## Root cause: [describe it]\n", ""},
		{"## Root cause: K one\n", "K one"}, {"## Root cause\n- K one\n", "K one"}, {"### Root cause\n1) K one\n", "K one"},
		{"## Root cause\nK one is it.\n", "K one is it."}, {"## Root cause\n### In CI\n- K one\n", "K one"},
		{"## Root causes\n### Root cause: K one\n", "K one"}, {"**Root cause:** K one\n", "K one"}, {"Root cause: K one\n", "K one"},
		{"## Root causes\nTwo things.\n### Root cause: K one\n### Runner\nK two is it.\n", "K one|K two is it."},
		{"## Root causes\n### Root cause: K one\n#### Logs\nE log.\n### Runner\n- K two\n", "K one|K two"},
		{"## Root cause\n### K never ran on forks\n- E run\n#### Logs\n- E log\n", "K never ran on forks"},
	}
	for _, def := range definitions {
		for _, wrapper := range wrappers {
			for _, other := range others {
				for _, cause := range causes {
					content := "# R\n\n## " + def + "\n" + wrapper + "- D one\n" + other + cause.text + "## Enforcement\n- X check\n## Audit\n- X ran\n"
					d := ReadDocument(content)
					if strings.Join(d.Causes, "|") != cause.want || strings.Join(d.Defects, "|") != "D one" {
						t.Fatalf("causes %q, defects %q; want %q, \"D one\" in:\n%s", d.Causes, d.Defects, cause.want, content)
					}
				}
			}
		}
	}
}
