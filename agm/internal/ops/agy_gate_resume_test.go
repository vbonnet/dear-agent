package ops

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
	"github.com/vbonnet/dear-agent/agm/internal/rbac"
)

// A resumed AGY session must be held to the allowlist it was created with. Only
// a session with no recorded policy gets AGM's defaults: a recorded policy with
// no entries allows nothing, however it was stored.
func TestResumedAgySessionKeepsTheGateItWasCreatedWith(t *testing.T) {
	for name, tt := range map[string]struct {
		policy *manifest.PermissionPolicy
		want   []string
	}{
		"no-policy":     {nil, rbac.DefaultPermissions},
		"without-allow": {&manifest.PermissionPolicy{Profile: "reviewer"}, []string{}},
		"empty-allow":   {&manifest.PermissionPolicy{Allow: []string{}}, []string{}},
		"allow":         {&manifest.PermissionPolicy{Allow: []string{"Bash(make *)"}}, []string{"Bash(make *)"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("AGM_STATE_DIR", t.TempDir())
			assertGate := func(step string) {
				t.Helper()
				gate, err := agygate.LoadPolicy(os.Getenv("AGM_AGY_GATE_ROOT"), name)
				if err != nil {
					t.Fatal(err)
				}
				if !gate.Gated || !slices.Equal(gate.Allow, tt.want) {
					t.Fatalf("%s gate = %+v, want allowlist %v", step, gate, tt.want)
				}
			}

			workDir := t.TempDir()
			t.Setenv("AGM_AGY_GATE_ROOT", t.TempDir())
			created, err := PrepareHarnessLaunchCommand(HarnessLaunchSpec{
				Harness: "agy", SessionName: name, WorkDir: workDir, PermissionMode: "auto",
				PermissionAllow: tt.policy.AllowList(),
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = created.Cancel() })
			assertGate("created")

			adapter, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = adapter.Close() })
			now := time.Now()
			if err := adapter.CreateSession(&manifest.Manifest{
				SchemaVersion: manifest.SchemaVersion, SessionID: name, Name: name, Harness: "agy",
				CreatedAt: now, UpdatedAt: now, Tmux: manifest.Tmux{SessionName: name},
				PermissionMode: "auto", PermissionPolicy: tt.policy,
				Agy: &manifest.Agy{ConversationID: "agy-conversation", WorkspacePath: workDir},
			}); err != nil {
				t.Fatal(err)
			}
			stored, err := adapter.GetSession(name)
			if err != nil {
				t.Fatal(err)
			}
			// A root of its own, so this cannot pass on the gate written above.
			t.Setenv("AGM_AGY_GATE_ROOT", t.TempDir())
			resumed, _, _, err := prepareResumeLaunch(adapter, stored, "agy", ResumeSessionHealth{
				TmuxSessionName: name, WorktreePath: workDir,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = resumed.Cancel() })
			assertGate("resumed")
		})
	}
}
