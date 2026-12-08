package ops

import (
	"errors"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// Mutation paths share GetSession's rule: name fallback is allowed only after
// storage positively reports the exact ID absent. A transient backend failure
// must not redirect a send, archive, or kill to a same-named unrelated session.
func TestMutationsDoNotRedirectExactIDBackendFailureToNameCollision(t *testing.T) {
	const identifier = "requested-exact-id"
	wantErr := errors.New("exact ID backend unavailable")
	cases := map[string]struct {
		operation string
		run       func(*OpContext) error
	}{
		"send": {"send_message", func(ctx *OpContext) error {
			_, err := SendMessage(ctx, &SendMessageRequest{Recipient: identifier, Message: "hello"})
			return err
		}},
		"archive": {"archive_session", func(ctx *OpContext) error {
			_, err := ArchiveSession(ctx, &ArchiveSessionRequest{Identifier: identifier})
			return err
		}},
		"kill": {"kill_session", func(ctx *OpContext) error {
			_, err := KillSession(ctx, &KillSessionRequest{Identifier: identifier})
			return err
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			base := dolt.NewMockAdapter()
			t.Cleanup(func() { _ = base.Close() })
			if err := base.CreateSession(newManifest("different-stable-id", identifier, "~/project")); err != nil {
				t.Fatalf("create same-name collision: %v", err)
			}
			storage := &exactIDFailureStorage{exactGetFailureStorage{Storage: base, err: wantErr}, identifier}
			tmuxMock := newMockTmux(identifier)
			ctx := &OpContext{Storage: storage, Tmux: tmuxMock}

			err := tc.run(ctx)
			problem, ok := errors.AsType[*OpError](err)
			if !ok || problem.Code != ErrCodeStorageError || problem.Instance != tc.operation {
				t.Fatalf("%s error = %T %v, want typed %s %s", name, err, err, ErrCodeStorageError, tc.operation)
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("%s error = %v, want backend cause %v", name, err, wantErr)
			}
			if storage.listCalls != 0 || storage.uuidCalls != 0 {
				t.Fatalf("%s redirected a backend failure to fallbacks: ListSessions=%d GetSessionByUUID=%d", name, storage.listCalls, storage.uuidCalls)
			}
			if len(tmuxMock.hasSessionChecks) != 0 {
				t.Fatalf("%s reached tmux after an exact-ID backend failure: %v", name, tmuxMock.hasSessionChecks)
			}
		})
	}
}

// exactIDFailureStorage fails only the exact lookup of one identifier, so a
// wrongly redirected mutation would otherwise proceed against the collision.
type exactIDFailureStorage struct {
	exactGetFailureStorage
	identifier string
}

func (s *exactIDFailureStorage) GetSession(identifier string) (*manifest.Manifest, error) {
	if identifier == s.identifier {
		return nil, s.err
	}
	return s.Storage.GetSession(identifier)
}
