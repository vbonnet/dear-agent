package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/internal/safepr"
)

// riskBranch commits one identical line in every supplied path. An in-repo
// origin/main ref exercises the CLI's actual three-dot comparison offline.
func riskBranch(t *testing.T, paths ...string) string {
	t.Helper()
	t.Setenv("GH_REPO", "")
	t.Setenv("GH_HOST", "")
	dir := t.TempDir()
	gittest.Run(t, dir, "init", "-q", "-b", "topic")
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/vbonnet/example.git")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	gittest.Run(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	for _, path := range paths {
		if !filepath.IsLocal(path) {
			t.Fatalf("nonlocal example path %q", path)
		}
		name := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("one changed line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "small change")
	return dir
}

// A ready refusal must name the actual critical file. An unrelated problem
// listing paths must not make the mixed-change example pass.
func checkPublishedExample(t *testing.T, path, tier, level string, humanOnly bool) {
	t.Helper()
	dir := riskBranch(t, path)
	request := safepr.Request{
		Verb:    "create",
		Session: &safepr.Session{ID: "example", RiskLevel: level},
		GhArgs:  []string{"--title", "example"},
	}
	if humanOnly {
		err := applyRiskTier(t.Context(), dir, &request)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("want a refusal naming %s, got %v", path, err)
		}
		request.GhArgs = append(request.GhArgs, "--draft")
	}
	if err := applyRiskTier(t.Context(), dir, &request); err != nil {
		t.Fatal(err)
	}
	body := strings.Join(request.StampedArgs(), "\n")
	if !strings.Contains(body, "Risk-Tier: "+tier) || !strings.Contains(body, "Wayfinder-Risk-Level: "+level) {
		t.Errorf("guidance and publication disagree for %s: %s", path, body)
	}
}

// Run the examples published to agents through Git and the real risk gate.
func TestWayfinderPublishedRiskExamples(t *testing.T) {
	skill, err := os.ReadFile("../../wayfinder/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	var routine, critical string
	for row := range strings.SplitSeq(string(skill), "\n") {
		c := strings.Split(row, "|")
		if len(c) != 6 {
			continue
		}
		path := strings.Trim(strings.TrimSpace(c[1]), "`")
		tier, level := strings.TrimSpace(c[2]), strings.TrimSpace(c[3])
		humanOnly := strings.TrimSpace(c[4]) == "a human"
		switch tier {
		case "routine":
			if (level != "XS" && level != "S") || humanOnly {
				t.Fatalf("routine example: %s", row)
			}
			routine = path
		case "critical":
			if (level != "L" && level != "XL") || !humanOnly {
				t.Fatalf("critical example: %s", row)
			}
			critical = path
		default:
			continue
		}
		checkPublishedExample(t, path, tier, level, humanOnly)
	}
	if routine == "" || critical == "" {
		t.Fatal("Wayfinder must show both a routine and a critical one-line change")
	}

	// Remove only the critical file from the mixed change and try again.
	req := safepr.Request{Verb: "create", Session: &safepr.Session{ID: "ablation", RiskLevel: "S"}}
	err = applyRiskTier(t.Context(), riskBranch(t, routine, critical), &req)
	if err == nil || !strings.Contains(err.Error(), critical) {
		t.Errorf("mixed change should be held for %q, got %v", critical, err)
	}
	if err := applyRiskTier(t.Context(), riskBranch(t, routine), &req); err != nil {
		t.Errorf("removing %q should permit the routine change: %v", critical, err)
	}
}
