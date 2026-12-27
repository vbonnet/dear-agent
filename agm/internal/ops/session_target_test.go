package ops

import (
	"errors"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// Direct delivery and alert routing resolve a recipient through one
// definition, so every alias routing accepts reaches the same session when
// handed to SendMessage.
func TestSendMessageAcceptsTheRecipientFormsRoutingAccepts(t *testing.T) {
	m := newManifest("164eb3e7-0000-4000-8000-00000000000a", "Dispatch", "~/project")
	m.Tmux.SessionName = "agm-dispatch"

	for _, recipient := range []string{"Dispatch", "dispatch", "agm-dispatch", "164eb3e7"} {
		t.Run(recipient, func(t *testing.T) {
			ctx := testCtx([]*manifest.Manifest{m}, "agm-dispatch")
			result, err := SendMessage(ctx, &SendMessageRequest{Recipient: recipient, Message: "hello"})
			if err != nil || result == nil || !result.Delivered {
				t.Fatalf("SendMessage(%q) = (%#v, %v), want delivery", recipient, result, err)
			}

			got, err := matchSessionTarget(recipient, []*manifest.Manifest{m})
			if err != nil || got != m {
				t.Fatalf("matchSessionTarget(%q) = %v, %v; want the session SendMessage delivered to", recipient, got, err)
			}
		})
	}
}

// A recipient naming more than one live session is refused, not delivered
// to whichever the list ordered first.
func TestSendMessageRefusesAnAmbiguousRecipient(t *testing.T) {
	a := newManifest("164eb3e7-0000-4000-8000-00000000000a", "worker-a", "~/project")
	b := newManifest("164eb3e7-0000-4000-8000-00000000000b", "worker-b", "~/project")
	ctx := testCtx([]*manifest.Manifest{a, b}, "worker-a", "worker-b")

	result, err := SendMessage(ctx, &SendMessageRequest{Recipient: "164eb3e7", Message: "hello"})
	if result != nil && result.Delivered {
		t.Fatalf("result = %#v, want no delivery", result)
	}
	opErr := &OpError{}
	if !errors.As(err, &opErr) || opErr.Code != ErrCodeInvalidInput {
		t.Fatalf("error = %v, want %s for an ambiguous recipient", err, ErrCodeInvalidInput)
	}
}

// Routing now accepts a session's tmux name, as direct delivery always has.
func TestRoutingResolvesATmuxSessionNameTarget(t *testing.T) {
	m := testManifest("relay", manifest.StateReady, time.Now())
	m.Tmux.SessionName = "agm-relay"
	router, _ := testRouterIDOnly(t, m)

	if !router.sessionIsReachable("agm-relay") {
		t.Fatal("sessionIsReachable(agm-relay) = false, want the session named by its tmux name")
	}
}
