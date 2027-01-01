package validator

import (
	"context"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
)

// A reviewer that answers twice may take back its approval in the second part.
// The gate must not read the first and stop there.
func TestPlanRejectsMultipleReviewObjects(t *testing.T) {
	r := reviewpersona.Runner{Backends: api(), CallAPI: func(context.Context, string, string, string) (string, error) {
		return `{"summary":"looks fine","findings":[]}
{"summary":"correction","findings":[{"severity":"HIGH","message":"cannot roll back"}]}`, nil
	}}
	withReview(t, api(), nil, reviewWith(r))
	l := &GateLedger{}
	if ValidateGate(writePlan(t), "PLAN", nil, l) == nil {
		t.Fatalf("two conflicting objects: %s", l.Stamp())
	}
}
