package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leanovate/gopter"
	"github.com/leanovate/gopter/gen"
	"github.com/leanovate/gopter/prop"
)

// logFixture is one live log and its rotated history.
type logFixture struct {
	named bool // on the command line
	large bool // over the size limit
	fresh int  // rotated copies within --max-age
	stale int  // rotated copies past it
}

func (l logFixture) live(dir string, i int) string {
	return filepath.Join(dir, fmt.Sprintf("dir%d", i%2), fmt.Sprintf("app%d.log", i))
}

func (l logFixture) content() string {
	if l.large {
		return strings.Repeat("x", 200)
	}
	return "small"
}

// fixtureNow keeps the names of the rotated copies the same for a whole run.
var fixtureNow = time.Now()

// history returns the rotated copies, newest first.
func (l logFixture) history(live string) []string {
	var names []string
	for n := range l.fresh + l.stale {
		age := time.Duration(n+1) * 24 * time.Hour // --max-age is 7d below
		if n >= l.fresh {
			age += 30 * 24 * time.Hour
		}
		names = append(names, live+"."+fixtureNow.Add(-age).Format("20060102-150405")+".gz")
	}
	return names
}

func genLogs() gopter.Gen {
	return gen.SliceOfN(5, gopter.CombineGens(
		gen.Bool(), gen.Bool(), gen.IntRange(0, 3), gen.IntRange(0, 2),
	).Map(func(v []any) logFixture {
		return logFixture{v[0].(bool), v[1].(bool), v[2].(int), v[3].(int)}
	}))
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// This command deletes files, so the property checks the whole directory: what
// it should change is changed, and nothing else is.
func TestRunChangesExactlyTheNamedLogs(t *testing.T) {
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 150
	properties := gopter.NewProperties(params)

	properties.Property("LRC-03 LRC-04 LRC-05: named logs rotate by size, their stale history goes", prop.ForAll(
		func(logs []logFixture, dryRun, viaTargets bool) string {
			dir := t.TempDir()
			var named []string
			for i, l := range logs {
				live := l.live(dir, i)
				for _, name := range append([]string{live}, l.history(live)...) {
					putLog(t, name)
				}
				if err := os.WriteFile(live, []byte(l.content()), 0o600); err != nil {
					t.Fatal(err)
				}
				if l.named {
					named = append(named, live)
				}
			}
			if len(named) == 0 {
				return "" // no target means the default sweep, which other tests cover
			}
			args := []string{"--max-size", "100B", "--max-age", "7d"}
			if dryRun {
				args = append(args, "--dry-run")
			}
			if viaTargets {
				args = append(args, "--targets", strings.Join(named, ","))
			} else {
				args = append(args, named...)
			}

			before := snapshot(t, dir)
			var stdout, stderr bytes.Buffer
			code, err := run(args, &stdout, &stderr)
			if code != 0 || err != nil {
				return fmt.Sprintf("exit %d: %v: %s", code, err, stderr.String())
			}
			if want := fmt.Sprintf("processed %d file(s)", len(named)); !strings.Contains(stdout.String(), want) {
				return fmt.Sprintf("stdout = %q, want %q", stdout.String(), want)
			}

			after := snapshot(t, dir)
			for i, l := range logs {
				live := l.live(dir, i)
				acted := l.named && !dryRun
				want := before[live]
				if acted && l.large {
					want = ""
				}
				if got, exists := after[live]; !exists || got != want {
					return fmt.Sprintf("log %d %+v: exists = %t with %d bytes, want %d", i, l, exists, len(got), len(want))
				}
				delete(after, live)
				for n, old := range l.history(live) {
					_, kept := after[old]
					if wantKept := !acted || n < l.fresh; kept != wantKept {
						return fmt.Sprintf("log %d %+v: copy %d kept = %t", i, l, n, kept)
					}
					delete(after, old)
				}
				// What remains for this log is the copy that this run made.
				made := slices.DeleteFunc(slices.Collect(maps.Keys(after)), func(name string) bool {
					return !strings.HasPrefix(name, live+".")
				})
				if (len(made) == 1) != (acted && l.large) || len(made) > 1 {
					return fmt.Sprintf("log %d %+v: new copies %q", i, l, made)
				}
				for _, name := range made {
					delete(after, name)
				}
			}
			if len(after) > 0 {
				return fmt.Sprintf("left behind %q", slices.Collect(maps.Keys(after)))
			}
			return ""
		}, genLogs(), gen.Bool(), gen.Bool()))

	properties.TestingRun(t)
}

// LRC-08: a command line that can't be read changes nothing.
func TestRunRejectsBadLimitsBeforeTouchingLogs(t *testing.T) {
	live := filepath.Join(t.TempDir(), "app.log")
	putLog(t, live)
	for _, args := range [][]string{
		{"--max-size", "lots"}, {"--max-age", "soon"}, {"--max-files", "many"}, {"--nope"},
	} {
		var out bytes.Buffer
		if code, err := run(append(append([]string{"--max-size", "1B"}, args...), live), &out, &out); code != 2 || err == nil {
			t.Errorf("%q: exit %d, err %v", args, code, err)
		}
		wantLog(t, live, testLogContent)
	}
	var out bytes.Buffer
	if code, err := run([]string{"-h"}, &out, &out); code != 0 || err != nil || !strings.Contains(out.String(), "-max-size") {
		t.Errorf("-h: exit %d, err %v, output %q", code, err, out.String())
	}
}
