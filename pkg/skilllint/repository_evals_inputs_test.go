package skilllint_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCheckEveryInputList(t *testing.T) {
	if os.Getenv("EVAL_PROBE_CHILD") == "1" {
		checkInputFiles(t, skillsDir+"/hill-climb-judgment/evals/drops-merges-that-were-not-the-owners", "Input files: prs.jsonl\nInput files: missing.json\n", "place-files.sh")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCheckEveryInputList$")
	cmd.Env = append(os.Environ(), "EVAL_PROBE_CHILD=1")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "missing.json") {
		t.Fatalf("missing input undetected: %s", out)
	}
}
