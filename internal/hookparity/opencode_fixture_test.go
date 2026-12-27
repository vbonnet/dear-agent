package hookparity_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// adapterFixtureScript is a real Node subprocess that stands in for the
// trusted Go SPEC contract adapter (or a native pre-tool guard script) in
// tests. The plugin now spawns adapters through node:child_process.spawn
// directly rather than through a mockable globalThis.Bun indirection, so
// these tests drive real OS processes instead of intercepting the spawn
// call. Each invocation reads a JSON "plan" describing what to emit, and
// appends one record of its own argv/cwd/stdin to a shared NDJSON log so
// the JS test driver can observe what actually ran.
const adapterFixtureScript = `import {existsSync, readFileSync, writeFileSync, appendFileSync} from "node:fs";
import {setTimeout as delay} from "node:timers/promises";

const planPath = process.env.OPENCODE_FIXTURE_PLAN;
const recordPath = process.env.OPENCODE_FIXTURE_RECORD;
const forceExitPath = process.env.OPENCODE_FIXTURE_FORCE_EXIT;

const plan = JSON.parse(readFileSync(planPath, "utf8"));
let stdin = "";
try {
  stdin = readFileSync(0, "utf8");
} catch {
  // No payload descriptor was inherited for this call.
}
if (recordPath) {
  appendFileSync(recordPath, JSON.stringify({label: plan.label, argv: process.argv.slice(2), cwd: process.cwd(), stdin, pid: process.pid, ppid: process.ppid}) + "\n");
}
if (plan.selfDestructGroup) {
  const {execSync} = await import("node:child_process");
  try {
    execSync("kill -KILL 0");
  } catch {
    // The process group may already be gone.
  }
}
if (plan.stdout) process.stdout.write(plan.stdout);
if (plan.stderr) process.stderr.write(plan.stderr);
if (plan.wait) {
  while (!existsSync(plan.wait) && !(forceExitPath && existsSync(forceExitPath))) {
    await delay(20);
  }
}
process.exitCode = plan.exitCode ?? 0;
`

// writeAdapterFixture installs adapterFixtureScript plus a "go" wrapper on
// a fresh PATH-prepended fixture directory, and returns the plan/record
// file paths the JS driver uses to script and observe each real adapter
// invocation. t.Cleanup arranges for any process left blocked on plan.wait
// to unstick once the test ends.
func writeAdapterFixture(t *testing.T, node string) (fixtureDir, planFile, recordFile string, env []string) {
	t.Helper()
	fixtureDir = t.TempDir()
	planFile = filepath.Join(fixtureDir, "plan.json")
	recordFile = filepath.Join(fixtureDir, "calls.ndjson")
	forceExitFile := filepath.Join(fixtureDir, "force-exit")
	fixtureScript := filepath.Join(fixtureDir, "adapter-fixture.mjs")
	if err := os.WriteFile(fixtureScript, []byte(adapterFixtureScript), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeGo := filepath.Join(fixtureDir, "go")
	if err := os.WriteFile(fakeGo, []byte("#!/bin/sh\nexec \"$OPENCODE_NODE\" \"$OPENCODE_ADAPTER_FIXTURE\" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(forceExitFile, []byte("exit\n"), 0o600)
		time.Sleep(150 * time.Millisecond)
	})
	env = []string{
		"PATH=" + fixtureDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"OPENCODE_NODE=" + node,
		"OPENCODE_ADAPTER_FIXTURE=" + fixtureScript,
		"OPENCODE_FIXTURE_PLAN=" + planFile,
		"OPENCODE_FIXTURE_RECORD=" + recordFile,
		"OPENCODE_FIXTURE_FORCE_EXIT=" + forceExitFile,
	}
	return fixtureDir, planFile, recordFile, env
}

// writeGuardFixtures installs a real, controllable pre-tool guard script at
// each of the four fixed native guard paths under worktreeRoot/.opencode/hooks,
// each wrapping adapterFixtureScript with its own hardcoded plan-file path
// (guard scripts receive no argv from the plugin, so per-guard behavior must
// be selected by which wrapper file ran, not by an argument). It returns the
// plan file path for each guard name, keyed by the fixed relative guard path
// used in preToolGuards.
func writeGuardFixtures(t *testing.T, fixtureDir string, worktreeRoot string) map[string]string {
	t.Helper()
	hooksDir := filepath.Join(worktreeRoot, ".opencode", "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guardNames := []string{
		"pretool-spawn-routing",
		"pretool-bead-close-guard",
		"pretool-bypass-guard",
		"pretool-pr-guard",
	}
	plans := make(map[string]string, len(guardNames))
	for _, name := range guardNames {
		planPath := filepath.Join(fixtureDir, name+".plan.json")
		plans[".opencode/hooks/"+name] = planPath
		wrapper := "#!/bin/sh\nexec env OPENCODE_FIXTURE_PLAN=\"" + planPath + "\" \"$OPENCODE_NODE\" \"$OPENCODE_ADAPTER_FIXTURE\"\n"
		if err := os.WriteFile(filepath.Join(hooksDir, name), []byte(wrapper), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return plans
}

// runNodeFixtureScript runs a real Node process executing script (a
// --input-type=module -e body) against plugin with worktreeArg as its
// second CLI argument. It prepends fixtureDir to PATH, strips any
// inherited environment entries named in stripEnvKeys, and appends
// extraEnv. Several of the tests below drive a real supervisor and
// adapter/guard subprocess tree and share this exact plumbing.
func runNodeFixtureScript(t *testing.T, node, plugin, worktreeArg, script, fixtureDir string, stripEnvKeys, extraEnv []string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, "--input-type=module", "-e", script, plugin, worktreeArg)
	skip := append([]string{"PATH"}, stripEnvKeys...)
	for _, entry := range os.Environ() {
		keep := true
		for _, key := range skip {
			if strings.HasPrefix(entry, key+"=") {
				keep = false
				break
			}
		}
		if keep {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "PATH="+fixtureDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	command.Env = append(command.Env, extraEnv...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	return output
}

// newSupervisorFixtureBase skips this test on Windows or when node is
// unavailable, then returns the repo root, a fresh scratch directory, and
// the fixed "cleanup\n" trigger file path several real-supervisor tests
// below use to unstick their fakeGo script once the test is done. It
// registers that trigger via t.Cleanup so a test never has to repeat it.
func newSupervisorFixtureBase(t *testing.T) (node, root, fixtureDir, cleanupFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("OpenCode source transport deliberately requires POSIX process groups")
	}
	var err error
	node, err = exec.LookPath("node")
	if err != nil {
		t.Skip("node is required to exercise the OpenCode supervisor contract")
	}
	root = repoRoot(t)
	fixtureDir = t.TempDir()
	cleanupFile = filepath.Join(fixtureDir, "cleanup")
	t.Cleanup(func() {
		_ = os.WriteFile(cleanupFile, []byte("cleanup\n"), 0o600)
		time.Sleep(100 * time.Millisecond)
	})
	return node, root, fixtureDir, cleanupFile
}
