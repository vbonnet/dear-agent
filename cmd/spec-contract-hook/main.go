// Command spec-contract-hook translates staged SPEC checks into turn feedback.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/vbonnet/dear-agent/internal/specguard"
)

type input struct {
	Event   string `json:"hook_event_name"`
	Session string `json:"session_id"`
	Dir     string `json:"cwd"`
	Active  *bool  `json:"stop_hook_active"`
}

type response struct {
	Decision      string `json:"decision,omitempty"`
	Reason        string `json:"reason,omitempty"`
	SystemMessage string `json:"systemMessage,omitempty"`
}

func main() {
	project, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	out := review(project, os.Stdin, evaluateStaged)
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}

func evaluateStaged(root string) specguard.Result {
	return specguard.Evaluate(context.Background(), specguard.Request{Repository: root, Mode: specguard.ModeStaged})
}

func review(project string, r io.Reader, evaluate func(root string) specguard.Result) response {
	const limit = 1 << 20
	var in input
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	invalid := response{SystemMessage: "Skipped SPEC feedback because the hook input was invalid."}
	if err != nil || len(data) > limit || json.Unmarshal(data, &in) != nil || in.Session == "" || len(in.Session) > 4096 {
		return invalid
	}
	// A prompt and its stops may name the same checkout through different
	// symlinks. Use Git's worktree root for both reset and deduplication.
	shared, projectRoot, err := locate(project)
	if err != nil {
		projectRoot = project
	}
	session := fmt.Sprintf("%x", sha256.Sum256([]byte(projectRoot+"\x00"+in.Session)))
	if in.Event == "UserPromptSubmit" {
		if _, err := claim(session, ""); err != nil {
			return response{SystemMessage: "Could not reset SPEC feedback for this prompt."}
		}
		return response{}
	}
	if (in.Event != "Stop" && in.Event != "SubagentStop") || in.Active == nil {
		return invalid
	}
	root := workingRoot(shared, projectRoot, in.Dir)
	return feedback(session, root, *in.Active, evaluate(root))
}

// workingRoot finds the worktree where the session is working, which may not be
// the checkout where it started. Another repository's files are not ours to check.
func workingRoot(own, project, dir string) string {
	if own == "" || dir == "" {
		return project
	}
	shared, root, err := locate(dir)
	if err != nil || shared != own {
		return project
	}
	return root
}

func locate(dir string) (shared, root string, err error) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel").Output()
	if err != nil {
		return "", "", err
	}
	shared, root, _ = strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	return shared, root, nil
}

func feedback(session, root string, active bool, result specguard.Result) response {
	if result.Decision == specguard.DecisionAllow {
		return response{}
	}
	identity, err := json.Marshal(result)
	if err != nil {
		return response{SystemMessage: "Could not identify SPEC feedback."}
	}
	fresh, err := claim(session, fmt.Sprintf("%x", sha256.Sum256(append([]byte(root+"\x00"), identity...))))
	// Another hook can cause an active stop. Use that flag only if local
	// state is unavailable, so a sibling cannot suppress new feedback.
	if err != nil {
		fresh = !active
	}
	if !fresh {
		return response{SystemMessage: "Yielding to avoid repeated SPEC feedback. Review may still be required."}
	}
	reason := "Review staged contracts using docs/spec-authoring.md and spec-governance/skills/write-spec/SKILL.md."
	if len(result.Findings) > 0 {
		reason = describe(result.Findings) + "\n" + reason
	}
	return response{Decision: "block", Reason: reason}
}

// describe lists enough findings to fix a batch at once, without letting a
// long list fill the agent's context.
func describe(findings []specguard.Finding) string {
	const shown = 5
	var b strings.Builder
	b.WriteString("Fix these staged SPEC checks:")
	for _, f := range findings[:min(shown, len(findings))] {
		b.WriteString("\n-")
		if f.Path != "" {
			fmt.Fprintf(&b, " %.512s:", f.Path)
		}
		fmt.Fprintf(&b, " %.512s", f.Message)
		if f.Code != "" {
			fmt.Fprintf(&b, " (%.128s)", f.Code)
		}
	}
	if more := len(findings) - shown; more > 0 {
		fmt.Fprintf(&b, "\n%d more not shown.", more)
	}
	return b.String()
}

// An empty identity starts a new prompt. Atomic directory creation admits
// one caller per result, even when two stop events arrive together.
func claim(session, identity string) (bool, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return false, err
	}
	dir := filepath.Join(cache, "dear-agent-spec-feedback")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return false, errors.New("SPEC cache must be private")
	}
	state, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer state.Close()
	if identity == "" {
		return false, state.RemoveAll(session)
	}
	if err := state.Mkdir(session, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return false, err
	}
	err = state.Mkdir(filepath.Join(session, identity), 0o700)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	return err == nil, err
}
