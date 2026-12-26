package main

import (
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

func TestRenderTrustSubjectsMarkdown(t *testing.T) {
	r := &ops.TrustBySubjectResult{
		By:    ops.TrustGroupHarnessModel,
		Since: time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC),
		Entries: []ops.TrustSubjectEntry{{
			Subject:     "claude-code/model-a",
			Sessions:    3,
			TotalEvents: 6,
			Counts: map[ops.TrustEventType]int{
				ops.TrustEventSuccess:        3,
				ops.TrustEventEscapedFailure: 1,
				ops.TrustEventGCArchived:     2,
			},
		}},
	}
	got := renderTrustSubjectsMarkdown(r)
	for _, want := range []string{
		"Trust evidence by harness-model (events since 2026-11-26):",
		"| harness-model | sessions | success | false_completion | quality_gate_failure | escaped_failure | other |",
		"| claude-code/model-a | 3 | 3 | 0 | 0 | 1 | 2 |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("markdown missing %q:\n%s", want, got)
		}
	}

	empty := renderTrustSubjectsMarkdown(&ops.TrustBySubjectResult{By: ops.TrustGroupModel})
	if !strings.Contains(empty, "(all recorded events)") || !strings.Contains(empty, "_No trust events in this window._") {
		t.Errorf("empty markdown = %q", empty)
	}
}
