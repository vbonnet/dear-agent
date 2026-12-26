package fsguard

import "testing"

func TestJobBashGuard(t *testing.T) {
	guard := &Guard{Home: "/home/tester"}
	for command, want := range map[string]bool{
		"git -C ~/src/project push -u origin main":       true,
		"git -C ~/src/project push -f origin main":       false,
		"git -C ~/src/project push -uf origin main":      false,
		"git -C ~/src/project push --forc origin main":   false,
		"git -C ~/src/project push --mirror origin":      false,
		"git -C ~/src/project push origin +main":         false,
		"cd ~/src/project && git push origin main -vf":   false,
		"git -C ~/src/project push --no-force origin ma": true,
	} {
		if allowed, message := guard.InspectCommand(command, "/home/tester/worktrees/project"); allowed != want {
			t.Errorf("%s: allowed = %v (%s), want %v", command, allowed, message, want)
		}
	}
}
