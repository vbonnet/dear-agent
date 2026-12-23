package auth

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeKeychain records every security(1) invocation and emulates the item, so
// Write can be exercised end to end without touching a real keychain.
type fakeKeychain struct {
	calls      [][]string
	stdins     [][]byte
	stored     []byte // decoded payload currently held by the item
	dropStdin  bool   // interactive upsert "succeeds" but writes nothing
	ctxSeen    []context.Context
	failStdin  error
	failVerify bool
}

func (f *fakeKeychain) run(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
	f.calls = append(f.calls, args)
	f.stdins = append(f.stdins, stdin)
	f.ctxSeen = append(f.ctxSeen, ctx)
	switch {
	case len(args) == 1 && args[0] == "-i":
		if f.failStdin != nil {
			return nil, f.failStdin
		}
		if !f.dropStdin {
			f.stored = decodeUpsertPayload(string(stdin))
		}
		return nil, nil
	case len(args) > 0 && args[0] == "find-generic-password":
		if f.stored == nil || f.failVerify {
			return nil, errors.New("exit status 44")
		}
		return append(append([]byte{}, f.stored...), '\n'), nil
	case len(args) > 0 && args[0] == "add-generic-password":
		f.stored = decodeUpsertPayload(strings.Join(args, " "))
		return nil, nil
	}
	return nil, errors.New("unexpected security invocation")
}

func decodeUpsertPayload(cmd string) []byte {
	_, rest, ok := strings.Cut(cmd, "-X ")
	if !ok {
		return nil
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return nil
	}
	h := strings.Trim(fields[0], `"`)
	b, err := hex.DecodeString(h)
	if err != nil {
		return nil
	}
	return b
}

func testCreds() fullCredentials {
	return credsWith("access-secret", "refresh-secret", 1234)
}

func payloadHex(t *testing.T, c fullCredentials) string {
	t.Helper()
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return hex.EncodeToString(data)
}

// CWE-214: the credential must never appear in the argument vector, where any
// local process can read it from the process list. It travels on stdin to
// `security -i`, in the CLI's own hex form.
func TestKeychainWriteKeepsCredentialOutOfArgv(t *testing.T) {
	fk := &fakeKeychain{}
	ks := KeychainStore{Identity: KeychainID{Service: "Claude Code-credentials", Account: "acct"}, Run: fk.run}
	creds := testCreds()
	if err := ks.Write(context.Background(), creds); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	h := payloadHex(t, creds)
	for _, args := range fk.calls {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, h) || strings.Contains(joined, "refresh-secret") {
			t.Fatalf("credential leaked into argv: %q", joined)
		}
		if strings.Contains(joined, "-w") && args[0] != "find-generic-password" {
			t.Fatalf("args %q used -w; the CLI expects hex via -X", joined)
		}
	}
	if got, want := strings.Join(fk.calls[0], " "), "-i"; got != want {
		t.Fatalf("first invocation = %q, want %q", got, want)
	}
	wantLine := `add-generic-password -U -a "acct" -s "Claude Code-credentials" -X "` + h + "\"\n"
	if got := string(fk.stdins[0]); got != wantLine {
		t.Fatalf("stdin = %q, want %q", got, wantLine)
	}
	if len(fk.calls) != 2 || fk.calls[1][0] != "find-generic-password" {
		t.Fatalf("calls = %q, want the upsert followed by a read-back", fk.calls)
	}
}

// Interactive mode can swallow a failed command, so an upsert that did not
// land must not be reported as converged: Write falls back to the argv form,
// which keeps the CLI's store current.
func TestKeychainWriteFallsBackWhenReadBackDisagrees(t *testing.T) {
	fk := &fakeKeychain{dropStdin: true}
	ks := KeychainStore{Identity: KeychainID{Service: "svc", Account: "acct"}, Run: fk.run}
	creds := testCreds()
	if err := ks.Write(context.Background(), creds); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	last := fk.calls[len(fk.calls)-1]
	if last[0] != "add-generic-password" {
		t.Fatalf("last invocation = %q, want the argv upsert fallback", last)
	}
	if string(fk.stored) != mustJSON(t, creds) {
		t.Fatalf("stored = %q, want the credential", fk.stored)
	}
}

// An identity that could break out of a quoted interactive argument must never
// be rendered onto stdin, where a newline would inject a second command.
func TestKeychainWriteNeverQuotesUnsafeIdentityOntoStdin(t *testing.T) {
	fk := &fakeKeychain{}
	ks := KeychainStore{Identity: KeychainID{Service: "svc\"\ndelete-generic-password -s x", Account: "acct"}, Run: fk.run}
	if err := ks.Write(context.Background(), testCreds()); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	for i, args := range fk.calls {
		if args[0] == "-i" {
			t.Fatalf("call %d fed an unsafe identity to security -i: %q", i, fk.stdins[i])
		}
	}
}

func TestKeychainWriteOversizedPayloadSkipsStdin(t *testing.T) {
	fk := &fakeKeychain{}
	ks := KeychainStore{Identity: KeychainID{Service: "svc", Account: "acct"}, Run: fk.run}
	creds := testCreds()
	creds.ClaudeAIOAuth.AccessToken = strings.Repeat("a", securityStdinLineLimit)
	if err := ks.Write(context.Background(), creds); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if len(fk.calls) != 1 || fk.calls[0][0] != "add-generic-password" {
		t.Fatalf("calls = %d, want a single argv upsert for an oversized line", len(fk.calls))
	}
}

// A cancelled caller must stop the keychain work rather than fall through to
// another subprocess.
func TestKeychainWriteStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fk := &fakeKeychain{}
	fk.failStdin = errors.New("signal: killed")
	ks := KeychainStore{Identity: KeychainID{Service: "svc", Account: "acct"}, Run: func(c context.Context, a []string, in []byte) ([]byte, error) {
		cancel()
		return fk.run(c, a, in)
	}}
	err := ks.Write(ctx, testCreds())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Write() error = %v, want context.Canceled", err)
	}
	if len(fk.calls) != 1 {
		t.Fatalf("calls = %d, want no further subprocess after cancellation", len(fk.calls))
	}
}

type ctxKey struct{}

// The caller's context, not context.Background, must reach every keychain
// subprocess on the read, status and refresh-mirror paths.
func TestKeychainCallsReceiveCallerContext(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey{}, "caller")
	fk := &fakeKeychain{}
	ks := KeychainStore{Identity: KeychainID{Service: "svc", Account: "acct"}, Run: fk.run}

	dir := t.TempDir()
	path := writeCredsFile(t, dir, credsWith("a", "r", time.Now().Add(time.Hour).UnixMilli()))
	r := OAuthResolver{CredentialsPath: path, keychainOverride: ks}

	_ = r.ResolveStores(ctx)
	_ = r.preferFreshestCredential(ctx, testCreds())
	if err := r.mirrorToSecondaryStores(ctx, testCreds()); err != nil {
		t.Fatalf("mirrorToSecondaryStores() error = %v", err)
	}
	if len(fk.ctxSeen) == 0 {
		t.Fatal("no keychain invocation observed")
	}
	for i, c := range fk.ctxSeen {
		if c.Value(ctxKey{}) != "caller" {
			t.Fatalf("invocation %d (%q) did not receive the caller's context", i, fk.calls[i])
		}
	}
}

func mustJSON(t *testing.T, c fullCredentials) string {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}
