package mergeloop

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// leanGlobcheckEnv names the built `globcheck` executable from
// verify/mergeloop. CI sets it after `lake build`; locally the test skips.
const leanGlobcheckEnv = "MERGELOOP_LEAN_GLOBCHECK"

// TestLeanGlobVectors checks matchGlob against the Lean reference semantics,
// the definition the proofs in verify/mergeloop are about. A disagreement
// means the Go matcher and the proved model have drifted apart, so the proofs
// no longer describe the code that runs.
func TestLeanGlobVectors(t *testing.T) {
	bin := os.Getenv(leanGlobcheckEnv)
	if bin == "" {
		t.Skipf("%s not set; the lean-proofs workflow runs this test", leanGlobcheckEnv)
	}
	type tc struct{ pattern, path string }
	var cases []tc
	patSegs := []string{"a", "b", "ab", "*", "a*", "*b", "a*b", "**", ""}
	pathSegs := []string{"a", "b", "ab", "ba", "aab", ""}
	for _, pattern := range joinAll(patSegs, 3) {
		for _, path := range joinAll(pathSegs, 3) {
			cases = append(cases, tc{pattern, path})
		}
	}
	for _, g := range DefaultSensitiveGlobs {
		for _, p := range carveOutSamplePaths {
			cases = append(cases, tc{g, p})
		}
	}
	var in bytes.Buffer
	for _, c := range cases {
		if strings.ContainsAny(c.pattern+c.path, "\t\n") {
			t.Fatalf("case %q %q contains a separator", c.pattern, c.path)
		}
		fmt.Fprintf(&in, "%s\t%s\n", c.pattern, c.path)
	}
	cmd := exec.Command(bin)
	cmd.Stdin = &in
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v: %s", bin, err, stderr.String())
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	i, mismatches := 0, 0
	for scanner.Scan() {
		if i >= len(cases) {
			t.Fatalf("globcheck printed more than %d answers", len(cases))
		}
		want := scanner.Text() == "true"
		if got := matchGlob(cases[i].pattern, cases[i].path); got != want {
			mismatches++
			if mismatches <= 20 {
				t.Errorf("matchGlob(%q, %q) = %v, Lean reference says %v", cases[i].pattern, cases[i].path, got, want)
			}
		}
		i++
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("reading globcheck output: %v", err)
	}
	if i != len(cases) {
		t.Fatalf("globcheck answered %d of %d cases", i, len(cases))
	}
	if mismatches > 0 {
		t.Fatalf("%d of %d cases disagree with the Lean reference", mismatches, len(cases))
	}
	t.Logf("%d cases agree with the Lean reference", len(cases))
}

// joinAll returns every "/"-joined sequence of 1 to n segments.
func joinAll(segs []string, n int) []string {
	var out []string
	level := []string{""}
	for depth := 1; depth <= n; depth++ {
		var next []string
		for _, prefix := range level {
			for _, s := range segs {
				p := s
				if depth > 1 {
					p = prefix + "/" + s
				}
				next = append(next, p)
			}
		}
		out = append(out, next...)
		level = next
	}
	return out
}
