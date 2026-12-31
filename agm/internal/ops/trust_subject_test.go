package ops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

// privateStatusLineDir points session.ReadStatusLineFile at a directory of
// this test's own, so no fixture touches the shared statusline directory that
// live sessions and other checkouts use.
func privateStatusLineDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(session.UseStatusLineDir(dir))
	return dir
}

// writeStatusLine writes a statusline file into the test's private directory
// and returns the session UUID that reads it.
func writeStatusLine(t *testing.T, content string) string {
	t.Helper()
	const uuid = "trust-test-session"
	if err := os.WriteFile(filepath.Join(privateStatusLineDir(t), uuid+".json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return uuid
}

// TestTrustSubjectFromManifest reads real statusline files through the same
// reader the status line collector uses.
func TestTrustSubjectFromManifest(t *testing.T) {
	if got, err := trustSubjectFromManifest(nil); err != nil || got != (TrustSubject{}) {
		t.Errorf("nil manifest = %+v, %v", got, err)
	}
	if got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "codex-cli", Model: "gpt-x"}); err != nil || got != (TrustSubject{Harness: "codex-cli", Model: "gpt-x"}) {
		t.Errorf("requested model = %+v, %v", got, err)
	}
	t.Run("an alias pools with its full ID", func(t *testing.T) {
		privateStatusLineDir(t)
		alias, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "codex-cli", Model: "5.5"})
		if err != nil {
			t.Fatal(err)
		}
		full, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "codex-cli", Model: "gpt-5.5"})
		if err != nil {
			t.Fatal(err)
		}
		if alias != full || alias.Model != agent.ResolveModelFullName("codex-cli", "5.5") {
			t.Errorf("alias %+v and full ID %+v should be one subject", alias, full)
		}
	})
	t.Run("reported model wins", func(t *testing.T) {
		uuid := writeStatusLine(t, `{"model":{"id":"reported-id","display_name":"Reported"}}`)
		got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "claude-code", Model: "requested", Claude: manifest.Claude{UUID: uuid}})
		if err != nil || got.Model != "reported-id" {
			t.Errorf("got %+v, %v; want reported-id", got, err)
		}
	})
	t.Run("no statusline file is the normal fallback", func(t *testing.T) {
		privateStatusLineDir(t)
		got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "claude-code", Model: "requested", Claude: manifest.Claude{UUID: "trust-test-no-such-file"}})
		if err != nil || got.Model != "requested" {
			t.Errorf("got %+v, %v; want requested and no error", got, err)
		}
	})
	t.Run("a statusline path that cannot be read is an error", func(t *testing.T) {
		const uuid = "trust-test-session"
		// A directory where the file should be: present, but not readable as one.
		if err := os.Mkdir(filepath.Join(privateStatusLineDir(t), uuid+".json"), 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "claude-code", Model: "requested", Claude: manifest.Claude{UUID: uuid}})
		if err == nil || got != (TrustSubject{Harness: "claude-code"}) {
			t.Errorf("got %+v, %v; want the harness, no model and an error", got, err)
		}
	})
	t.Run("an unreadable statusline is an error", func(t *testing.T) {
		uuid := writeStatusLine(t, `{not json`)
		got, err := trustSubjectFromManifest(&manifest.Manifest{Harness: "claude-code", Model: "requested", Claude: manifest.Claude{UUID: uuid}})
		if err == nil || got != (TrustSubject{Harness: "claude-code"}) {
			t.Errorf("got %+v, %v; want the harness, no model and an error", got, err)
		}
	})
}

func TestLookupTrustSubject_NoStorage(t *testing.T) {
	if got := lookupTrustSubject(nil, "s", ""); got.Subject != (TrustSubject{}) || got.Attribution != TrustAttributionNoStorage {
		t.Errorf("lookupTrustSubject(nil) = %+v, want empty", got)
	}
	if got := lookupTrustSubject(&OpContext{}, "s", ""); got.Subject != (TrustSubject{}) || got.Attribution != TrustAttributionNoStorage {
		t.Errorf("lookupTrustSubject(no storage) = %+v, want empty", got)
	}
}

func TestLookupTrustSubject_ResolvesByName(t *testing.T) {
	m := newManifest("sess-id-1", "worker-by-name", "/tmp/project")
	m.Model = "model-a"
	ctx := testCtx([]*manifest.Manifest{m})

	got := lookupTrustSubject(ctx, "worker-by-name", "")
	if got.Subject != (TrustSubject{Harness: "claude-code", Model: "model-a"}) || got.SessionID != "sess-id-1" || got.Attribution != TrustAttributionResolved {
		t.Fatalf("lookup by name = %+v, want claude-code/model-a, sess-id-1, resolved", got)
	}
	if got := lookupTrustSubject(ctx, "no-such-session", ""); got.Subject != (TrustSubject{}) || got.Attribution != TrustAttributionNotFound || got.Err != nil {
		t.Errorf("unknown session = %+v, want empty and not_found", got)
	}
}

// TestLookupTrustSubject_SuppliedIDPicksTheSession: a caller that holds the
// session's ID gets that session, even when another session's name is that ID.
func TestLookupTrustSubject_SuppliedIDPicksTheSession(t *testing.T) {
	held := newManifest("sess-id-1", "worker", "/tmp/project")
	held.Model = "model-a"
	namesake := newManifest("sess-id-2", "sess-id-9", "/tmp/project")
	namesake.Model = "model-b"
	ctx := testCtx([]*manifest.Manifest{held, namesake})

	if got := lookupTrustSubject(ctx, "worker", "sess-id-1"); got.SessionID != "sess-id-1" || got.Subject.Model != "model-a" || got.Attribution != TrustAttributionResolved {
		t.Errorf("lookup by ID = %+v, want sess-id-1 with model-a", got)
	}
	if got := lookupTrustSubject(ctx, "worker", "sess-id-9"); got.Subject != (TrustSubject{}) || got.Attribution != TrustAttributionNotFound {
		t.Errorf("ID that is only another session's name = %+v, want empty and not_found", got)
	}
}

// listFailStorage cannot list sessions, so a lookup by name cannot tell
// whether the session exists.
type listFailStorage struct{ *dolt.MockAdapter }

func (listFailStorage) ListSessions(*dolt.SessionFilter) ([]*manifest.Manifest, error) {
	return nil, errors.New("storage unavailable")
}

// TestLookupTrustSubject_FailedNameLookupIsNotNotFound: when sessions can't
// be listed and no UUID matches, the lookup reports a failure, not a missing
// session.
func TestLookupTrustSubject_FailedNameLookupIsNotNotFound(t *testing.T) {
	ctx := &OpContext{Storage: listFailStorage{dolt.NewMockAdapter()}}
	got := lookupTrustSubject(ctx, "worker-by-name", "")
	if got.Attribution != TrustAttributionLookupFailed || got.Err == nil {
		t.Fatalf("lookup with listing down = %+v, want lookup_failed with an error", got)
	}
}
