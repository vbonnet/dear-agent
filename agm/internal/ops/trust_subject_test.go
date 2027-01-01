package ops

import (
	"encoding/json"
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

func TestLookupTrustSubject_FailedNameLookupIsNotNotFound(t *testing.T) {
	store := resultStore(t, "worker")
	ctx := &OpContext{Storage: store}
	if got := lookupTrustSubject(ctx, "absent", ""); got.Attribution != TrustAttributionNotFound || got.Err != nil {
		t.Fatalf("missing session = %+v, want not_found", got)
	}
	// The worker exists, but its tags cannot be decoded. A UUID miss
	// cannot establish absence when the name lookup failed.
	if _, err := store.Conn().ExecContext(t.Context(), `UPDATE agm_sessions SET context_tags = '{}'`); err != nil {
		t.Fatal(err)
	}
	got := lookupTrustSubject(ctx, "worker", "")
	var decodeErr *json.UnmarshalTypeError
	if got.Attribution != TrustAttributionLookupFailed || !errors.As(got.Err, &decodeErr) ||
		got.Subject != (TrustSubject{}) || got.SessionID != "" {
		t.Fatalf("unreadable session = %+v, want lookup_failed with the decoding error", got)
	}
}

func TestLookupTrustSubject_IDLookupIsAuthoritative(t *testing.T) {
	privateStatusLineDir(t)
	store := resultStore(t, "other")
	ctx := &OpContext{Storage: store}
	// The target ID is also another worker's UUID. A generic lookup may
	// use that UUID only while the ID is genuinely absent.
	if _, err := store.Conn().ExecContext(t.Context(), `UPDATE agm_sessions SET claude_uuid = 'target-id' WHERE name = 'other'`); err != nil {
		t.Fatal(err)
	}
	if got := lookupTrustSubject(ctx, "target-id", ""); got.SessionID != "other-id" || got.Attribution != TrustAttributionResolved {
		t.Fatalf("UUID fallback = %+v, want other-id", got)
	}
	if err := store.CreateSession(newManifest("target-id", "target", t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Conn().ExecContext(t.Context(), `UPDATE agm_sessions SET context_tags = '{}' WHERE id = 'target-id'`); err != nil {
		t.Fatal(err)
	}
	// The unreadable row also breaks the name scan. A definite ID miss
	// needs no name or UUID lookup.
	if got := lookupTrustSubject(ctx, "other", "absent-id"); got != (trustLookup{Attribution: TrustAttributionNotFound}) {
		t.Errorf("missing ID = %+v, want not_found", got)
	}
	for _, id := range []string{"", "target-id"} {
		got := lookupTrustSubject(ctx, "target-id", id)
		var decodeErr *json.UnmarshalTypeError
		if got.Attribution != TrustAttributionLookupFailed || !errors.As(got.Err, &decodeErr) ||
			got.Subject != (TrustSubject{}) || got.SessionID != "" {
			t.Errorf("supplied ID %q = %+v, want lookup_failed with the decoding error", id, got)
		}
	}
}

func TestLookupTrustSubject_UnverifiedModel(t *testing.T) {
	store, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	worker := newManifest("worker-id", "worker", t.TempDir())
	worker.Model = "requested"
	worker.Claude.UUID = writeStatusLine(t, `{not json`)
	if err := store.CreateSession(worker); err != nil {
		t.Fatal(err)
	}

	got := lookupTrustSubject(&OpContext{Storage: store}, worker.Name, "")
	if got.Attribution != TrustAttributionModelUnverified || got.Err == nil ||
		got.Subject != (TrustSubject{Harness: worker.Harness}) || got.SessionID != worker.SessionID {
		t.Fatalf("malformed statusline = %+v, want model_unverified with an error, harness and session ID only", got)
	}
}
