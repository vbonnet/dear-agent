package quota_test

import (
	"testing"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func TestPaceRequiresAnExplicitResetForecast(t *testing.T) {
	pace, err := quota.ParseCodexBarPace([]byte(`[
		{"provider":"missing","pace":{"week":{"deltaPercent":90}}},
		{"provider":"null","pace":{"week":{"willLastToReset":null}}},
		{"provider":"mixed","pace":{"day":{"willLastToReset":true},"week":{"deltaPercent":90}}},
		{"provider":"warning","pace":{"week":{"willLastToReset":false}}}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range []string{"missing", "null"} {
		if _, ok := pace[family]; ok {
			t.Errorf("%s: incomplete forecast published as evidence", family)
		}
	}
	if p := pace["mixed"]; p == nil || p.Overspending() {
		t.Error("incomplete forecast displaced the usable window")
	}
	if !pace["warning"].Overspending() {
		t.Error("an explicit negative forecast must still warn")
	}
}
