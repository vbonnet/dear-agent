package validator

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
)

// goEnvTimeout bounds the `go env GOFLAGS` probe. It reads configuration, so
// it is quick unless go.mod asks for a toolchain the go command must fetch.
const goEnvTimeout = 2 * time.Minute

// gateKeptGoFlags are the GOFLAGS entries a BUILD gate passes on to its go
// command. They say how to fetch modules and how to compile the commit's own
// files, which a project can need to build at all, and none of them can stop
// a test from running or make a failing one pass. -race, -msan and -asan only
// add checks. -tags can leave out a file whose build constraint excludes the
// tag; it stays because many projects do not build without their tags, and the
// files it chooses between are all in the commit.
//
// Every other entry is dropped, including ones Wayfinder does not know, so a
// future go flag is distrusted until it is listed here. Among the dropped ones
// are flags checked to let a failing suite pass: -run, -skip, -short, -list and
// -count=0 choose which tests run; -c and -n build or print without running,
// and -n also makes `go build` succeed on code that does not compile; -exec
// replaces the test binary with another program; -vet=off drops checks go test
// makes. -toolexec, -overlay and -modfile swap the tools or the files that are
// built, so the run would check something other than the commit.
var gateKeptGoFlags = map[string]bool{
	"mod":        true,
	"modcacherw": true,
	"buildvcs":   true,
	"tags":       true,
	"trimpath":   true,
	"p":          true,
	"race":       true,
	"msan":       true,
	"asan":       true,
}

// goGateEnv returns the environment settings for a go command that a BUILD
// gate runs in dir, or nil when lang is not Go. boundedexec applies them on top
// of the environment the command inherits, so it holds GOFLAGS alone: anything
// more, such as a copy of Wayfinder's environment, would also replace the PWD
// that follows the command's directory.
//
// BUILD asks whether the commit builds and its tests pass. GOFLAGS inherited
// from whoever started Wayfinder can ask a narrower question without anyone
// seeing it: GOFLAGS=-run=TestHello makes `go test ./...` run one test and
// report ok. So the go command gets GOFLAGS reduced to gateKeptGoFlags.
//
// The value is read with `go env`, because GOFLAGS can also come from the go
// env file that `go env -w` writes, and is always set to something non-empty:
// the go command treats an empty GOFLAGS as unset and would read that file.
// When the probe fails, the gate falls back to the variable alone and still
// overrides the file, so a failure can only drop flags, never add them.
func goGateEnv(dir, lang string) []string {
	if lang != "go" {
		return nil
	}
	flags := keptGoFlags(effectiveGoFlags(dir))
	if flags == "" {
		flags = " " // non-empty, so the go env file is not read; go ignores blanks
	}
	return []string{"GOFLAGS=" + flags}
}

// gateCacheKey names env, a goGateEnv result, for Gate 9's cache: for Go,
// "GOFLAGS=" and the kept entries, so -tags=integration or -race tell two runs
// apart, and "" for other languages, whose commands keep Wayfinder's own
// environment. Gate 9 stores it with a cached pass and reuses the pass only for
// the same value. It takes the settings rather than reading GOFLAGS again, so
// the key names exactly what the build and test commands got. The blank that
// stands in for no kept entries is trimmed, so that run's key is "GOFLAGS=".
func gateCacheKey(env []string) string {
	return strings.TrimSpace(strings.Join(env, "\n"))
}

// effectiveGoFlags returns the GOFLAGS the go command would use in dir.
//
// It asks for JSON because the value can span lines: the go command splits
// GOFLAGS on any white space, newlines included, so every line counts.
func effectiveGoFlags(dir string) string {
	res := boundedexec.Command{
		Dir:      dir,
		Label:    "BUILD go env",
		Name:     "go",
		Args:     []string{"env", "-json", "GOFLAGS"},
		Timeout:  goEnvTimeout,
		Progress: io.Discard,
		Quiet:    true,
	}.Run()
	if res.Err != nil || res.Truncated {
		return os.Getenv("GOFLAGS")
	}
	value, ok := goEnvJSONValue(res.Output, "GOFLAGS")
	if !ok {
		return os.Getenv("GOFLAGS")
	}
	return value
}

// goEnvJSONValue reads one variable from the output of `go env -json`. Output
// joins stdout and stderr, and go prints notes such as a toolchain download on
// stderr first, so the object is the one that opens on the last line holding
// only "{". JSON escapes any newline inside a value, so no value can put such
// a line in the output.
func goEnvJSONValue(output, name string) (string, bool) {
	start := strings.LastIndex("\n"+output, "\n{\n")
	if start < 0 {
		return "", false
	}
	var vars map[string]string
	if err := json.Unmarshal([]byte(output[start:]), &vars); err != nil {
		return "", false
	}
	value, ok := vars[name]
	return value, ok
}

// keptGoFlags returns the entries of a GOFLAGS value that gateKeptGoFlags
// names, in their order, quoted the way the go command reads them. A value the
// go command could not read either is dropped whole.
func keptGoFlags(goflags string) string {
	fields, err := splitGoFlags(goflags)
	if err != nil {
		return ""
	}
	var kept []string
	for _, field := range fields {
		name, ok := strings.CutPrefix(field, "-")
		if !ok {
			continue
		}
		name = strings.TrimPrefix(name, "-")
		name, _, _ = strings.Cut(name, "=")
		if gateKeptGoFlags[name] {
			kept = append(kept, quoteGoFlag(field))
		}
	}
	return strings.Join(kept, " ")
}

var errUnterminatedQuote = errors.New("unterminated quote in GOFLAGS")

// splitGoFlags splits GOFLAGS the way the go command does, with the rules of
// cmd/internal/quoted.Split: on spaces, tabs, carriage returns and newlines,
// except inside a field that starts with a single or double quote, which runs
// to the matching quote with nothing unescaped.
func splitGoFlags(s string) ([]string, error) {
	var fields []string
	for {
		s = strings.TrimLeft(s, " \t\n\r")
		if s == "" {
			return fields, nil
		}
		if quote := s[0]; quote == '"' || quote == '\'' {
			end := strings.IndexByte(s[1:], quote)
			if end < 0 {
				return nil, errUnterminatedQuote
			}
			fields = append(fields, s[1:1+end])
			s = s[2+end:]
			continue
		}
		end := strings.IndexAny(s, " \t\n\r")
		if end < 0 {
			end = len(s)
		}
		fields = append(fields, s[:end])
		s = s[end:]
	}
}

// quoteGoFlag quotes a field that holds white space, using whichever quote it
// does not contain. Such a field came from quotes, so it holds at most the
// other one.
func quoteGoFlag(field string) string {
	if !strings.ContainsAny(field, " \t\n\r") {
		return field
	}
	if !strings.Contains(field, "'") {
		return "'" + field + "'"
	}
	return `"` + field + `"`
}
