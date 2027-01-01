package safegit

import (
	"strings"
	"testing"
)

func wantForced(t *testing.T, flag string, commands ...string) {
	t.Helper()
	for _, command := range commands {
		if got, forced := ForceFlag(strings.Fields(command)); !forced || (flag != "" && got != flag) {
			t.Errorf("git push %s: ForceFlag = %q, %v; want it refused", command, got, forced)
		}
	}
}

func TestJobForcedPushes(t *testing.T) {
	wantForced(t, "", "-f origin main", "--force origin main", "origin main --force", "--force-with-lease origin main",
		"--force-with-lease=main:abc origin", "--force-if-includes origin main", "--mirror origin", "origin +main", "origin main +dev")
	wantForced(t, "+main", "-- origin +main")
}

func TestJobShortOptionClusters(t *testing.T) {
	wantForced(t, "-uf", "-uf origin main", "origin main -uf", "-uf -- origin main")
	wantForced(t, "", "-fu origin main", "-vfq origin main", "-qnuf origin main")
}

func TestJobAbbreviatedLongOptions(t *testing.T) {
	wantForced(t, "--forc", "--forc origin main")
	wantForced(t, "", "--force-w origin main", "--force-w=main origin", "--force-if origin main", "--mirr origin", "--m origin")
}

func TestJobPushesThatAreNotForced(t *testing.T) {
	for _, command := range []string{
		"origin main", "-u origin main", "-uv origin main", "--set-upstream origin main", "--follow-tags origin main",
		"--no-force origin main", "--no-force-with-lease origin main", "--porcelain origin main", "--repo=fork main",
		"-oforce origin main", "-o force origin main", "-uoforce origin main", "origin -- -f", "-- origin -uf",
	} {
		if got, forced := ForceFlag(strings.Fields(command)); forced {
			t.Errorf("git push %s: refused for %q, but git does not force it", command, got)
		}
	}
}
