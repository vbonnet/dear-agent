package ops

import (
	"fmt"
	"io"
	"os"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

// CheckPlanQuota runs once per attempt, including a retry on another harness.
// The harness determines the subscription. An AGY partner model consumes its own
// budget in the Google plan, and none of the operator's direct Claude or ChatGPT
// subscription.
func CheckPlanQuota(harness, model string) error {
	return checkPlanQuota(harness, model, os.Stderr)
}

func checkPlanQuota(harness, model string, warnings io.Writer) error {
	harness = agent.NormalizeHarnessName(harness)
	if model == "" {
		model, _ = agent.DefaultModelForHarness(harness)
	}
	gate := quota.SpawnGate{
		MaxAge: quota.DefaultMaxSnapshotAge,
		Warn:   func(msg string) { fmt.Fprintln(warnings, msg) },
		FamilyForModel: func(string) string {
			switch harness {
			case "claude-code":
				return "anthropic"
			case "codex-cli":
				return "openai"
			case "agy":
				switch agent.ModelFamilyForHarnessModel(harness, model) {
				case "anthropic", "openai":
					return quota.PartnerFamily
				}
				return "gemini"
			case "gemini-cli":
				return "gemini"
			default:
				// Pi and OpenCode may use a proxy or an API key. An alias alone
				// cannot identify a subscription for these harnesses.
				return ""
			}
		},
	}
	return gate.AllowSpawn(model).RefusalError()
}
