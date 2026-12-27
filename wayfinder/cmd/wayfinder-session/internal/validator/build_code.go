package validator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vbonnet/dear-agent/internal/markdownvisible"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// This file holds what BUILD's code checks share: reading one section of the
// BUILD deliverable, finding the repository that holds the code, and finding
// the commit a change starts from. The fail-first proof and the code-change
// check both use it, so a session names its code repository once and both
// checks look at the same place.

// defaultBaseRefs are tried in order when BUILD evidence names no Base.
var defaultBaseRefs = []string{"origin/HEAD", "origin/main", "origin/master"}

// readBuildSection returns the visible lines under the first heading that
// heading matches, in the first BUILD-*.md that has one.
func readBuildSection(projectDir string, heading *regexp.Regexp) ([]string, bool, error) {
	matches, err := filepath.Glob(filepath.Join(projectDir, status.PhaseV2Build+"-*.md"))
	if err != nil {
		return nil, false, fmt.Errorf("failed to search for BUILD deliverable: %w", err)
	}
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, false, NewValidationError("complete "+status.PhaseV2Build,
				fmt.Sprintf("failed to read %s: %v", filepath.Base(path), err),
				"Check file permissions and try again")
		}
		if section, found := markdownSection(data, heading); found {
			return section, true, nil
		}
	}
	return nil, false, nil
}

// markdownSection returns the visible lines under the first heading that
// heading matches, up to the next heading of the same or a higher level.
// Comments and code blocks are not visible, so a template or an example is
// not a claim.
func markdownSection(content []byte, heading *regexp.Regexp) ([]string, bool) {
	var section []string
	level := 0
	for _, line := range markdownvisible.Lines(content) {
		if !line.Visible {
			continue
		}
		if level == 0 {
			if match := heading.FindStringSubmatch(line.Text); match != nil {
				level = len(match[1])
			}
			continue
		}
		if match := anyHeadingRe.FindStringSubmatch(line.Text); match != nil && len(match[1]) <= level {
			break
		}
		section = append(section, line.Text)
	}
	return section, level > 0
}

// declaredCode is the Repo and Base one section of BUILD evidence names.
type declaredCode struct {
	section string // the heading that names them, for messages
	repo    string
	base    string
}

// resolveCodeRepo picks the directory BUILD's code checks run in: the first
// declared Repo, else the session's repository when that is a local
// directory, else the project directory. Wayfinder run artifacts usually live
// outside the repository being changed, so the project directory is only the
// last resort.
func resolveCodeRepo(projectDir, sessionRepository string, declared ...declaredCode) (string, error) {
	for _, d := range declared {
		if d.repo == "" {
			continue
		}
		// The value becomes a working directory; one that reads as an option
		// is never a path an agent meant.
		if strings.HasPrefix(d.repo, "-") {
			return "", NewValidationError("complete "+status.PhaseV2Build,
				fmt.Sprintf("%s Repo %q starts with a dash", d.section, d.repo),
				"Point Repo at the local worktree, for example ./code or ~/worktrees/repo")
		}
		path, err := resolvePhaseEngramPath(projectDir, d.repo)
		if err == nil && isDirectory(path) {
			return path, nil
		}
		return "", NewValidationError("complete "+status.PhaseV2Build,
			fmt.Sprintf("%s Repo %q is not a directory", d.section, d.repo),
			"Point Repo at the local worktree that holds the "+codeNoun(d.section))
	}
	if isLocalRepository(projectDir, sessionRepository) {
		return resolvePhaseEngramPath(projectDir, sessionRepository)
	}
	return filepath.Abs(projectDir)
}

// canonicalPath is path made absolute with its symbolic links followed, so two
// spellings of one directory compare equal.
func canonicalPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

// isLocalRepository reports whether the status's repository field names a
// local directory. It may also hold a remote name such as owner/repo.
func isLocalRepository(projectDir, sessionRepository string) bool {
	if sessionRepository == "" {
		return false
	}
	path, err := resolvePhaseEngramPath(projectDir, sessionRepository)
	return err == nil && isDirectory(path)
}

// codeNoun names what the section's repository holds, for its messages.
func codeNoun(section string) string {
	if section == failFirstSectionName {
		return "fix"
	}
	return "change"
}

// baseProblem says why no commit could be found for a change to start from.
type baseProblem int

const (
	baseFound     baseProblem = iota
	baseMissing               // no ref resolved
	baseUnrelated             // the ref shares no history with HEAD
	baseHasHead               // the ref already contains HEAD
)

// baseLookup is where a change on HEAD starts: the merge base of HEAD and the
// first ref that resolves.
type baseLookup struct {
	commit  string
	ref     string   // the ref that resolved
	tried   []string // every ref tried, for a lookup that found none
	problem baseProblem
	err     error // why merge-base failed, for baseUnrelated
}

// lookupChangeBase resolves the merge base of HEAD and ref, or of HEAD and
// origin's default branch when ref is empty. Every value comes from a ref the
// caller has already checked or from defaultBaseRefs, and each is passed after
// --end-of-options, so none can be read as an option.
func lookupChangeBase(ctx context.Context, root, ref, head string) baseLookup {
	refs := []string{ref}
	if ref == "" {
		refs = defaultBaseRefs
	}
	for _, candidate := range refs {
		commit, err := failFirstGit(ctx, root, "rev-parse", "--verify", "--quiet", "--end-of-options", candidate+"^{commit}")
		if err != nil {
			continue
		}
		base, err := failFirstGit(ctx, root, "merge-base", commit, head)
		switch {
		case err != nil:
			return baseLookup{ref: candidate, problem: baseUnrelated, err: err}
		case base == head:
			return baseLookup{commit: base, ref: candidate, problem: baseHasHead}
		}
		return baseLookup{commit: base, ref: candidate}
	}
	return baseLookup{tried: refs, problem: baseMissing}
}
