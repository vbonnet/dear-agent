package commands

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/coordinator"
)

func TestCoordStatusAndStopFailUntilImplemented(t *testing.T) {
	for name, run := range map[string]func() error{
		"status": func() error { return coordStatusCmd.RunE(coordStatusCmd, nil) },
		"stop":   func() error { return coordStopCmd.RunE(coordStopCmd, nil) },
	} {
		err := run()
		if err == nil {
			t.Errorf("coord %s returned nil; scripts would read an unimplemented command as success", name)
			continue
		}
		if !strings.Contains(err.Error(), "coord "+name+" is not implemented") {
			t.Errorf("coord %s error = %q, want it to say the command is not implemented", name, err)
		}
	}
}

// TestCoordFinalSummaryCountsInitializedApartFromCompleted runs a real
// coordinator against a stand-in `wayfinder` that fails only for the project
// named "broken", then reads the summary `coord start` prints at the end.
func TestCoordFinalSummaryCountsInitializedApartFromCompleted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stand-in wayfinder executable uses /bin/sh")
	}
	bin := t.TempDir()
	// Invoked as: wayfinder -C <dir> session start <name>
	script := "#!/bin/sh\n[ \"$5\" != broken ]\n"
	if err := os.WriteFile(filepath.Join(bin, "wayfinder"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	root := t.TempDir()
	dirs := make([]string, 0, 3)
	for _, name := range []string{"first", "second", "broken"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}

	cfg := coordinator.DefaultConfig()
	cfg.SandboxDir = t.TempDir()
	coord := coordinator.NewCoordinator(cfg, nil)
	if err := coord.Start(context.Background(), dirs); err == nil {
		t.Fatal("Start() error = nil, want the broken project reported")
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	displayFinalStatus(coord)
	os.Stdout = oldStdout
	w.Close()
	printed, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	out := string(printed)
	for _, want := range []string{"Initialized: 2 ", "Completed:   0\n", "Failed:      1\n", "Cancelled:   0\n", "Total:       3\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("final summary lacks %q:\n%s", want, out)
		}
	}
}
