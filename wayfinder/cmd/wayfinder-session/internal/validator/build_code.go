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

// buildCode is the one repository and base BUILD's code checks use. The
// code-change check and the fail-first proof both get it from resolveBuildCode,
// so they cannot build one change and prove another.
type buildCode struct {
	repo  string // absolute path the checks run in, with links followed
	base  string // the declared Base, or "" for origin's default branch
	where string // repo, as messages name it
}

// resolveBuildCode reads the Repo and Base of the Code change and Fail-first
// proof sections and picks where BUILD's code checks run: the declared Repo,
// else the session's repository when that is a local directory, else the
// project directory. Wayfinder run artifacts usually live outside the
// repository being changed, so the project directory is only the last resort.
// When both sections name a Repo, or both name a Base, they must agree.
func resolveBuildCode(projectDir, sessionRepository string) (buildCode, error) {
	codeChange, err := readCodeChangeDeclaration(projectDir)
	if err != nil {
		return buildCode{}, err
	}
	failFirst, err := readFailFirstCode(projectDir)
	if err != nil {
		return buildCode{}, err
	}
	var code buildCode
	var repoFrom, baseFrom declaredCode
	for _, d := range []declaredCode{codeChange.code, failFirst} {
		if d.repo != "" {
			repo, err := resolveDeclaredRepo(projectDir, d)
			if err != nil {
				return buildCode{}, err
			}
			if code.repo == "" {
				code.repo, repoFrom = repo, d
			} else if !samePath(code.repo, repo) {
				return buildCode{}, disagreement(fmt.Sprintf("%s names Repo %s and %s names Repo %s", repoFrom.section, code.repo, d.section, repo))
			}
		}
		if d.base != "" {
			if code.base == "" {
				code.base, baseFrom = d.base, d
			} else if code.base != d.base {
				return buildCode{}, disagreement(fmt.Sprintf("%s names Base %q and %s names Base %q", baseFrom.section, code.base, d.section, d.base))
			}
		}
	}
	if code.repo, code.where, err = buildCodeRepo(projectDir, sessionRepository, code.repo); err != nil {
		return buildCode{}, err
	}
	return code, nil
}

// buildCodeRepo is where BUILD's code checks run, given the Repo the BUILD
// evidence declares, if any, and how messages name it. The checks run in the
// directory a link names, not in the link: the code search does not follow a
// link it is handed as its root, and would find no code in a worktree reached
// through one. Messages keep the path as given.
func buildCodeRepo(projectDir, sessionRepository, declared string) (repo, where string, err error) {
	switch {
	case declared != "":
		repo, where = declared, declared
	case isLocalRepository(projectDir, sessionRepository):
		if repo, err = resolvePhaseEngramPath(projectDir, sessionRepository); err != nil {
			return "", "", err
		}
		where = repo
	default:
		if repo, err = filepath.Abs(projectDir); err != nil {
			return "", "", err
		}
		where = "the session folder " + repo + " (BUILD evidence names no Repo, and the status names no local repository)"
	}
	if repo, err = canonicalPath(repo); err != nil {
		return "", "", err
	}
	return repo, where, nil
}

// resolveDeclaredRepo is the directory one section's Repo names.
func resolveDeclaredRepo(projectDir string, d declaredCode) (string, error) {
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

// disagreement rejects BUILD evidence whose sections name two places for the
// code. Which one a check used would decide what it checked.
func disagreement(reason string) error {
	return NewValidationError("complete "+status.PhaseV2Build, reason+"; BUILD checks one change",
		"Name Repo and Base once, under ## Code change, or give both sections the same values")
}

// samePath reports whether two paths name one directory, however written.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ca, errA := canonicalPath(a)
	cb, errB := canonicalPath(b)
	return errA == nil && errB == nil && ca == cb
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

// gateCheckout returns the commit Gate 9 verifies in dir, or "" outside Git,
// and whether a pass there may be cached. Gate 9's cache hashes only the source
// files and manifests it finds, so a commit that changes a fixture or an asset
// and no source would reuse an earlier pass; the commit pins those too, but
// only while the worktree holds them as committed. So a worktree with an
// uncommitted path a build could read, by the rule the code-change check
// uses, is not cacheable, and neither is a repository with no commit. Outside
// Git the input hash is all there is, as before Gate 9 knew about commits.
func gateCheckout(dir, projectDir string) (head string, cacheable bool) {
	ctx := context.Background()
	root, err := failFirstGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", true
	}
	if head, err = failFirstGit(ctx, root, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
		return "", false
	}
	porcelain, err := failFirstGit(ctx, root, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil || len(uncommittedBuildInputs(uncommittedPaths(porcelain), sessionDocuments(root, projectDir))) > 0 {
		return "", false
	}
	return head, true
}

// gateEvidence is what a cached Gate 9 pass stands for: the directory it
// verified, with links followed, the commit, and the toolchain it ran. A pass
// for one directory of a commit does not stand for another whose source files
// hash the same.
func gateEvidence(dir, head, language string) string {
	if canonical, err := canonicalPath(dir); err == nil {
		dir = canonical
	}
	return dir + "@" + head + " " + language
}
