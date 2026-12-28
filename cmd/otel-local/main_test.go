package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAssetName(t *testing.T) {
	cases := []struct {
		version, goos, goarch, want string
	}{
		{"v2.19.0", "darwin", "arm64", "jaeger-2.19.0-darwin-arm64.tar.gz"},
		{"2.19.0", "linux", "amd64", "jaeger-2.19.0-linux-amd64.tar.gz"},
	}
	for _, c := range cases {
		if got := assetName(c.version, c.goos, c.goarch); got != c.want {
			t.Errorf("assetName(%q,%q,%q) = %q, want %q", c.version, c.goos, c.goarch, got, c.want)
		}
	}
}

func TestParseChecksum(t *testing.T) {
	contents := "deadbeef  jaeger-2.19.0-darwin-arm64.tar.gz\ncafef00d  other-file.tar.gz\n"
	got, err := parseChecksum(contents, "jaeger-2.19.0-darwin-arm64.tar.gz")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "deadbeef" {
		t.Errorf("got %q, want deadbeef", got)
	}

	if _, err := parseChecksum(contents, "missing.tar.gz"); err == nil {
		t.Error("expected error for missing asset, got nil")
	}
}

func TestParseChecksumPathQualified(t *testing.T) {
	// Some checksum files list a path; we match on the basename.
	contents := "abc123  ./dist/jaeger-2.19.0-linux-amd64.tar.gz\n"
	got, err := parseChecksum(contents, "jaeger-2.19.0-linux-amd64.tar.gz")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "abc123" {
		t.Errorf("got %q, want abc123", got)
	}
}

func TestExtractBinary(t *testing.T) {
	// Build a gzip-compressed tar with a nested `jaeger` binary and a decoy.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	want := []byte("#!/bin/sh\necho jaeger\n")
	files := []struct {
		name string
		body []byte
	}{
		{"jaeger-2.19.0-darwin-arm64/README.md", []byte("docs")},
		{"jaeger-2.19.0-darwin-arm64/jaeger", want},
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "jaeger")
	if err := extractBinary(buf.Bytes(), "jaeger", dst); err != nil {
		t.Fatalf("extractBinary: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("extracted body = %q, want %q", got, want)
	}
}

func TestExtractBinaryNotFound(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "only-docs.txt", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	_ = gz.Close()

	dst := filepath.Join(t.TempDir(), "jaeger")
	if err := extractBinary(buf.Bytes(), "jaeger", dst); err == nil {
		t.Error("expected error when binary missing, got nil")
	}
}

// TestChecksumAssetName pins the published checksum asset name. Jaeger names it
// after the platform tuple WITHOUT the archive extension
// (jaeger-2.19.0-darwin-arm64.sha256sum.txt), not as "<tarball>.sha256sum.txt".
// Requesting the latter returns 404 and breaks `otel-local up --fetch`.
func TestChecksumAssetName(t *testing.T) {
	got := checksumAssetName("v2.19.0", "darwin", "arm64")
	want := "jaeger-2.19.0-darwin-arm64.sha256sum.txt"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got == assetName("v2.19.0", "darwin", "arm64")+".sha256sum.txt" {
		t.Error("checksum asset must not be the tarball name with a suffix appended")
	}
}

// TestParseChecksumRealJaegerFormat uses the verbatim body of the published
// jaeger-2.19.0-darwin-arm64.sha256sum.txt. The file digests the files INSIDE
// the archive, so there is no entry for the tarball itself; verification must
// target the extracted "jaeger" binary.
func TestParseChecksumRealJaegerFormat(t *testing.T) {
	contents := "06e03f4aeec5fc0fbee9632383550ef520aec51274e5893eaae61cfd48422dc6 *jaeger-2.19.0-darwin-arm64/example-hotrod\n" +
		"c8888ba69550490b69c0a545ea9b3e07a349fd99feba226eaba764e62ebcbebf *jaeger-2.19.0-darwin-arm64/jaeger\n"

	got, err := parseChecksum(contents, "jaeger")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "c8888ba69550490b69c0a545ea9b3e07a349fd99feba226eaba764e62ebcbebf"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// The archive itself is deliberately absent from the file.
	if _, err := parseChecksum(contents, "jaeger-2.19.0-darwin-arm64.tar.gz"); err == nil {
		t.Error("expected no checksum entry for the tarball, got one")
	}
}

// TestParseChecksumBinaryModeMarker covers a flat entry carrying sha256sum's
// binary-mode "*" marker, where the marker is not absorbed by a path component.
func TestParseChecksumBinaryModeMarker(t *testing.T) {
	got, err := parseChecksum("abc123 *jaeger\n", "jaeger")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "abc123" {
		t.Errorf("got %q, want abc123", got)
	}
}

// tarWithJaeger builds a gzip-compressed tar carrying body as the nested
// `jaeger` binary, mirroring the layout of a real Jaeger release archive.
func tarWithJaeger(t *testing.T, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{
		Name: fmt.Sprintf("jaeger-2.19.0-%s-%s/jaeger", runtime.GOOS, runtime.GOARCH),
		Mode: 0o644,
		Size: int64(len(body)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// releaseFiles serves only the supplied release assets. The actual downloader,
// archive reader, checksum verification, and cache publication run offline.
type releaseFiles map[string][]byte

func (files releaseFiles) RoundTrip(req *http.Request) (*http.Response, error) {
	body, ok := files[req.URL.String()]
	if !ok || req.Method != http.MethodGet {
		return nil, fmt.Errorf("unexpected release request: %s %s", req.Method, req.URL)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func TestFetchJaegerVerifiesTheExtractedBinary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("JAEGER_BINARY", "")
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	const base = "https://github.com/jaegertracing/jaeger/releases/download/v2.19.0/"
	name := fmt.Sprintf("jaeger-2.19.0-%s-%s", runtime.GOOS, runtime.GOARCH)
	body := []byte("verified release")
	files := releaseFiles{
		base + name + ".tar.gz":        tarWithJaeger(t, body),
		base + name + ".sha256sum.txt": fmt.Appendf(nil, "%x *%s/jaeger\n", sha256.Sum256(body), name),
	}
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = files

	dst, err := fetchJaeger(t.Context(), "v2.19.0")
	if err != nil {
		t.Fatal(err)
	}
	if path, ok := locateJaeger(); !ok || path != dst || dst != filepath.Join(cache, "dear-agent", "jaeger", "jaeger") {
		t.Fatalf("installed at %q, resolved %q, user cache %q", dst, path, cache)
	}
	files[base+name+".tar.gz"] = tarWithJaeger(t, []byte("damaged update"))
	if _, err := fetchJaeger(t.Context(), "v2.19.0"); err == nil {
		t.Fatal("accepted a replacement that disagrees with the release manifest")
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, body) || !isExecutable(dst) {
		t.Fatalf("failed fetch changed the previous executable: got %q (%v)", got, err)
	}
}

// TestInstallVerifiedRejectsBadChecksum covers OTEL-LOCAL-12: a mismatch must
// leave neither a launchable binary nor any staging files in a fresh cache.
func TestInstallVerifiedRejectsBadChecksum(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "cache", "jaeger")
	tarball := tarWithJaeger(t, []byte("malicious payload"))

	err := installVerified(tarball, "00000000000000000000000000000000000000000000000000000000deadbeef", dst)
	if err == nil {
		t.Fatal("expected checksum mismatch error, got nil")
	}
	entries, err := os.ReadDir(filepath.Dir(dst))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("checksum mismatch left files in the download cache: %v", entries)
	}
}

// Pause one fetch at publication and complete a second fetch into the same
// cache before resuming it. Both renames are real. This forces overlapping
// verified downloads without relying on goroutine scheduling (OTEL-LOCAL-13).
func TestInstallVerifiedPublishesAnExecutable(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "cache", "jaeger")
	first := []byte("first verified release")
	second := []byte("a different verified release")
	install := func(body []byte) {
		t.Helper()
		sum := sha256.Sum256(body)
		if err := installVerified(tarWithJaeger(t, body), hex.EncodeToString(sum[:]), dst); err != nil {
			t.Fatal(err)
		}
	}
	checkExecutable := func(path string, want []byte) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) || !isExecutable(path) {
			t.Fatalf("want an executable containing %q at %s, got %q", want, path, got)
		}
	}

	rename := publishFile
	t.Cleanup(func() { publishFile = rename })
	overlapped := false
	publishFile = func(src, target string) error {
		publishFile = rename
		checkExecutable(src, first)
		install(second)
		checkExecutable(dst, second)
		overlapped = true
		return rename(src, target)
	}
	install(first)
	if !overlapped {
		t.Fatal("second fetch never ran before the first published")
	}
	checkExecutable(dst, first)
}
