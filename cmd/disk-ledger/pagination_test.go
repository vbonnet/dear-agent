package main

import (
	"encoding/json"
	"fmt"
	"github.com/vbonnet/dear-agent/pkg/diskledger"
	"os"
	"path/filepath"
	"testing"
)

func TestOwnerEvidenceBeyondTheFirstPage(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("PAGES", bin)
	// The CLI reports a per-page total. Serve a full page and a final partial page.
	rows := make([]map[string]string, 1000)
	for i := range rows {
		rows[i] = map[string]string{"id": fmt.Sprintf("row-%d", i), "status": "active"}
	}
	rows[0] = map[string]string{"id": "early", "status": "stopped"}
	first, err := json.Marshal(map[string]any{"sessions": rows, "total": len(rows)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "0"), first, 0600); err != nil {
		t.Fatal(err)
	}
	command := `#!/bin/sh
offset=0
while [ "$#" -gt 0 ]; do
 case "$1" in
 --offset) shift; offset=$1 ;;
 --offset=*) offset=${1#*=} ;;
 esac
 shift
done
exec /bin/cat "$PAGES/$offset"
`
	if err := os.WriteFile(filepath.Join(bin, "agm"), []byte(command), 0700); err != nil {
		t.Fatal(err)
	}
	run := t.TempDir()
	if err := os.WriteFile(filepath.Join(run, "growth"), make([]byte, 32768), 0600); err != nil {
		t.Fatal(err)
	}
	records := []diskledger.Record{
		{Op: diskledger.OpOpen, RunID: "old", Owner: "late", Path: run},
		{Op: diskledger.OpOpen, RunID: "other", Owner: "early", Path: run},
	}
	if got, n := reconcileRuns(records, 0); len(got) != 0 || n != 2 {
		t.Errorf("incomplete inventory: leaks %v, unknown %d", got, n)
	}
	if err := os.WriteFile(filepath.Join(bin, "1000"), []byte(`{"sessions":[{"id":"late","status":"archived"},{"id":"early","status":"active"}],"total":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got, n := reconcileRuns(records, 0); len(got) != 1 || got[0].RunID != "old" || n != 1 {
		t.Errorf("paged inventory: leaks %v, unknown %d", got, n)
	}
}
