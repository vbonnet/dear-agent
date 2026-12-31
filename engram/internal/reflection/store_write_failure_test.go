//go:build darwin || linux

package reflection

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestSaveWriteFailure(t *testing.T) {
	// A file size limit produces a real short write. Keep it in a child so
	// other tests and their output never inherit the limit.
	const child = "ENGRAM_REFLECTION_LIMIT_CHILD"
	if os.Getenv(child) != strconv.Itoa(os.Getppid()) {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), child+"="+strconv.Itoa(os.Getpid()))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}

	dir := t.TempDir()
	store := NewStore(dir)
	const original = "original lesson"
	if err := store.Save(&Reflection{SessionID: "existing", Learning: original}); err != nil {
		t.Fatal(err)
	}
	readLesson := func() []byte {
		t.Helper()
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 1 {
			t.Fatalf("expected only the original lesson, got %v, %v", files, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := readLesson()
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	var originalLimit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &originalLimit); err != nil {
		t.Fatal(err)
	}
	limit := originalLimit
	limit.Cur = 32
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &originalLimit); err != nil {
			t.Error(err)
		}
	}()
	for _, id := range []string{"new-entry", "existing"} {
		err := store.Save(&Reflection{SessionID: id, Learning: "interrupted lesson"})
		if !errors.Is(err, syscall.EFBIG) {
			t.Errorf("%s: expected a file size limit error, got %v", id, err)
		}
	}
	if !bytes.Equal(before, readLesson()) {
		t.Fatal("original lesson changed after a failed save")
	}
}
