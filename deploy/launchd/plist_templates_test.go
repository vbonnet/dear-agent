package launchd_test

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// downloadedPrograms names launchd programs that are downloads of third-party
// releases rather than binaries built from this repository's source. Add an
// entry here when a new plist runs such a binary.
var downloadedPrograms = map[string]bool{
	"jaeger": true,
}

// plistTemplates returns every launchd template in this directory.
func plistTemplates(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("*.plist")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no launchd templates found in deploy/launchd")
	}
	return paths
}

// TestJaegerPlistIsWellFormedXML rejects a Jaeger template that is not
// well-formed XML (for example a "--" inside an XML comment, which the XML
// specification forbids). dear-deploy stages and reports such a file as in
// sync, so nothing else would catch it before launchctl or plutil reads it.
func TestJaegerPlistIsWellFormedXML(t *testing.T) {
	const path = "com.jaegertracing.jaeger.plist"
	dec := xml.NewDecoder(strings.NewReader(readFile(t, path)))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("%s is not well-formed XML: %v", path, err)
		}
	}
}

// xmlComment matches an XML comment. Comments carry no launchd semantics, and
// some older templates put "--" inside them, which encoding/xml rejects.
var xmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)

// programPath returns the executable a launchd plist runs: the Program key, or
// else the first ProgramArguments entry.
func programPath(t *testing.T, raw string) string {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(xmlComment.ReplaceAllString(raw, "")))
	var lastKey, program string
	inArgs := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return program
		}
		if err != nil {
			t.Fatalf("parsing plist: %v", err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			if end, ok := tok.(xml.EndElement); ok && end.Name.Local == "array" {
				inArgs = false
			}
			continue
		}
		switch start.Name.Local {
		case "key":
			var key string
			if err := dec.DecodeElement(&key, &start); err != nil {
				t.Fatal(err)
			}
			lastKey = key
		case "array":
			inArgs = lastKey == "ProgramArguments"
		case "string":
			var value string
			if err := dec.DecodeElement(&value, &start); err != nil {
				t.Fatal(err)
			}
			if lastKey == "Program" {
				return value
			}
			if inArgs && program == "" {
				program = value
			}
		}
	}
}

// TestDownloadedProgramsRunOutsideGOBIN covers DECL-LAUNCHD-05. A download
// under GOBIN cannot be restored by rebuilding GOBIN from source, so a GOBIN
// sweep would silently leave its launch agent unrunnable.
func TestDownloadedProgramsRunOutsideGOBIN(t *testing.T) {
	checked := 0
	for _, path := range plistTemplates(t) {
		program := programPath(t, readFile(t, path))
		if !downloadedPrograms[filepath.Base(program)] {
			continue
		}
		checked++
		if strings.Contains(filepath.ToSlash(program), "/go/bin/") {
			t.Errorf("%s runs the downloaded binary %s from GOBIN (DECL-LAUNCHD-05)", path, program)
		}
	}
	if checked == 0 {
		t.Fatal("no plist runs a known downloaded program; update downloadedPrograms or this check is vacuous")
	}
}

func TestProgramPathReadsProgramArguments(t *testing.T) {
	raw := `<plist><dict><key>Label</key><string>x</string>` +
		`<key>ProgramArguments</key><array><string>__HOME__/go/bin/jaeger</string>` +
		`<string>--config</string></array></dict></plist>`
	if got := programPath(t, raw); got != "__HOME__/go/bin/jaeger" {
		t.Fatalf("programPath = %q", got)
	}
	if _, err := os.Stat("com.jaegertracing.jaeger.plist"); err != nil {
		t.Fatalf("jaeger launch agent template missing: %v", err)
	}
}
