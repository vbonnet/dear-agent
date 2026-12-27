package validator

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// codeChangeAction is the phase text every code-change ValidationError carries.
const codeChangeAction = "complete BUILD"

// codeChangeSectionName is the heading BUILD evidence names its code under.
const codeChangeSectionName = "Code change"

const codeChangeFormat = `Add this section to BUILD-evidence.md:

## Code change

- Repo: <path to the worktree that holds the change; default: the Fail-first proof's Repo, then this session's repository>
- Base: <branch or commit the change starts from; default: origin's default branch>

Wayfinder builds and tests that worktree, and needs a committed change to
source, tests or a build file such as go.mod between the merge base of Base
and HEAD, and HEAD. Documentation alone is not a code change.
If this project changes no code, replace those lines with
- No code change: <why, in at least 8 words>`

var (
	codeChangeHeadingRe = regexp.MustCompile(`(?i)^(#{1,6})\s+code changes?\b`)
	codeChangeFieldRe   = regexp.MustCompile(`(?i)^\s*(?:[-*]\s+)?(repo|base|no code change)\s*:\s*(\S.*?)\s*$`)
)

// codeCheck is how much BUILD's code checks ask of a project type.
type codeCheck int

const (
	// codeNotChecked: BUILD delivers findings, not code, so the build and
	// test gates keep looking at the session folder and record their skips.
	codeNotChecked codeCheck = iota
	// codeChanged: a committed change must exist, and the build and test
	// gates run on it where they recognise its language. Infrastructure is
	// often OpenTofu, shell or CI files, which have no toolchain here, and
	// those gates record a skip that names what they looked at.
	codeChanged
	// codeBuilt: a committed change must exist and build and pass its tests.
	codeBuilt
)

// codeCheckFor says how much BUILD's code checks ask of a project type. An
// empty or unknown type keeps the checks that ran before there were any.
func codeCheckFor(projectType string) codeCheck {
	switch projectType {
	case status.ProjectTypeFeature, status.ProjectTypeBugfix, status.ProjectTypeRefactor:
		return codeBuilt
	case status.ProjectTypeInfrastructure:
		return codeChanged
	default:
		return codeNotChecked
	}
}

// codeChangeDeclaration is what a BUILD deliverable says about its code. It
// says where to look, never that anything was built.
type codeChangeDeclaration struct {
	code     declaredCode
	noChange string // why a code project changes no code
}

// codeChange is the committed change BUILD's code checks looked at.
type codeChange struct {
	dir   string // where the build and tests run
	root  string // the top of dir's worktree
	base  string // the merge base the change starts from
	head  string
	files []string // changed paths, from the top of the worktree
}

func (c codeChange) String() string {
	noun := "files"
	if len(c.files) == 1 {
		noun = "file"
	}
	return fmt.Sprintf("%s %.12s..%.12s, %d %s", c.dir, c.base, c.head, len(c.files), noun)
}

// validateCodeChange finds the repository that holds a code project's BUILD
// and requires a committed change there, and returns where the build, test
// and code-verification gates should run. Phase documents usually
// live in a research repository while the code lives in another, so checking
// the session folder alone let a Markdown file pass for an implementation.
func validateCodeChange(projectDir, phaseName string, st *status.StatusV2, ledger *GateLedger) (codeTarget, error) {
	if phaseName != status.PhaseV2Build || st == nil {
		return inDir(projectDir), nil
	}
	check := codeCheckFor(st.ProjectType)
	if check == codeNotChecked {
		return inDir(projectDir), nil
	}
	declaration, err := readCodeChangeDeclaration(projectDir)
	if err != nil {
		return codeTarget{}, err
	}
	// The repository is resolved before the waiver is read, so a session
	// that changes no code still builds and tests where its fail-first proof
	// runs: resolveBuildCode is the one place either is chosen.
	code, err := resolveBuildCode(projectDir, st.Repository)
	if err != nil {
		return codeTarget{}, err
	}
	if declaration.noChange != "" {
		fmt.Fprintf(os.Stderr, "⚠️  No code change: %s\n", declaration.noChange)
		ledger.skip(GateCodeChange, "no code change: "+declaration.noChange)
		return inDir(code.repo), nil
	}
	change, err := inspectCodeChange(context.Background(), code.repo, code.base, projectDir, code.where)
	if err != nil {
		return codeTarget{}, err
	}
	builds := buildDirs(change.root, code.repo, change.files)
	if err := requireRecognisedCode(builds, code.where, check); err != nil {
		return codeTarget{}, err
	}
	if err := requireCodeInChange(change, code.where, check); err != nil {
		return codeTarget{}, err
	}
	unbuilt, err := requireBuiltCode(change, builds, code.where, check)
	if err != nil {
		return codeTarget{}, err
	}
	note := change.String()
	if len(unbuilt) > 0 {
		note += "; not built or tested: " + listPaths(unbuilt)
		fmt.Fprintf(os.Stderr, "⚠️  Code change: no toolchain BUILD runs checks %s\n", listPaths(unbuilt))
	}
	fmt.Fprintf(os.Stderr, "✓ Code change: %s\n", change)
	ledger.pass(GateCodeChange, note)
	return codeTarget{dir: code.repo, builds: builds}, nil
}

// readCodeChangeDeclaration parses the Code change section of the BUILD
// deliverable. A deliverable without one asks for the defaults.
func readCodeChangeDeclaration(projectDir string) (codeChangeDeclaration, error) {
	declaration := codeChangeDeclaration{code: declaredCode{section: codeChangeSectionName}}
	lines, found, err := readBuildSection(projectDir, codeChangeHeadingRe)
	if err != nil || !found {
		return declaration, err
	}
	reject := func(reason string) (codeChangeDeclaration, error) {
		return codeChangeDeclaration{}, NewValidationError(codeChangeAction, reason, codeChangeFormat)
	}
	for _, line := range lines {
		field := codeChangeFieldRe.FindStringSubmatch(strings.NewReplacer("`", "", "**", "").Replace(line))
		if field == nil {
			continue
		}
		switch value := field[2]; strings.ToLower(field[1]) {
		case "repo":
			declaration.code.repo = value
		case "base":
			if !failFirstBaseRe.MatchString(value) {
				return reject(fmt.Sprintf("Code change Base %q is not a branch or commit", value))
			}
			declaration.code.base = value
		default:
			declaration.noChange = value
		}
	}
	words := len(strings.Fields(declaration.noChange))
	switch {
	case words > 0 && (declaration.code.repo != "" || declaration.code.base != ""):
		return reject("Code change section both names a Repo or Base and says no code changed")
	case words > 0 && words < minWaiverWords:
		return reject(fmt.Sprintf("Code change \"No code change\" reason is too thin (%d words < %d)", words, minWaiverWords))
	}
	return declaration, nil
}

// readFailFirstCode returns the Repo and Base of the Fail-first proof section,
// if there is one. The fail-first gate itself judges the rest of the section.
func readFailFirstCode(projectDir string) (declaredCode, error) {
	code := declaredCode{section: failFirstSectionName}
	lines, found, err := readBuildSection(projectDir, failFirstHeadingRe)
	if err != nil || !found {
		return code, err
	}
	for _, line := range lines {
		field := failFirstFieldRe.FindStringSubmatch(strings.NewReplacer("`", "", "**", "").Replace(line))
		if field == nil {
			continue
		}
		switch strings.ToLower(field[1]) {
		case "repo":
			code.repo = field[2]
		case "base":
			if !failFirstBaseRe.MatchString(field[2]) {
				return code, NewValidationError(codeChangeAction,
					fmt.Sprintf("Fail-first proof Base %q is not a branch or commit", field[2]), failFirstFormat)
			}
			code.base = field[2]
		}
	}
	return code, nil
}

// inspectCodeChange requires dir to be in a Git worktree with nothing
// uncommitted that a build could read, and at least one committed change in
// dir between the merge base of baseRef and HEAD, and HEAD. Wayfinder's own
// documents for the session in projectDir count as neither. where names dir
// for messages.
func inspectCodeChange(ctx context.Context, dir, baseRef, projectDir, where string) (codeChange, error) {
	change := codeChange{dir: dir}
	reject := func(reason, fix string) (codeChange, error) {
		return codeChange{}, NewValidationError(codeChangeAction, reason, fix+"\n\n"+codeChangeFormat)
	}
	root, err := failFirstGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return reject(fmt.Sprintf("BUILD checks the committed code change, and %s is not in a Git worktree: %v", where, err),
			"Set Repo to the local worktree that holds the change")
	}
	if change.root, err = canonicalPath(root); err != nil {
		return codeChange{}, fmt.Errorf("code change: locate %s: %w", root, err)
	}
	isSessionDocument := sessionDocuments(root, projectDir)
	// The whole worktree, not only dir: the build in dir reads an ancestor
	// go.mod or go.work, sibling packages, fixtures and assets, so a change
	// anywhere can make it build something the commit does not hold. Without
	// optional locks, git status leaves the user's index as it is.
	porcelain, err := failFirstGit(ctx, root, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return codeChange{}, fmt.Errorf("code change: git status in %s: %w", root, err)
	}
	if uncommitted := uncommittedBuildInputs(uncommittedPaths(porcelain), isSessionDocument); len(uncommitted) > 0 {
		return reject(fmt.Sprintf("BUILD checks committed code, and the worktree %s has uncommitted changes: %s", root, listPaths(uncommitted)),
			"Commit the change, or remove what the build should not read, then complete BUILD again")
	}
	if change.head, err = failFirstGit(ctx, root, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
		return reject(fmt.Sprintf("BUILD checks the committed code change, and %s has no commit: %v", where, err),
			"Commit the change, then complete BUILD again")
	}
	found := lookupChangeBase(ctx, root, baseRef, change.head)
	switch found.problem {
	case baseFound:
		change.base = found.commit
	case baseMissing:
		return reject(fmt.Sprintf("BUILD cannot find the commit the change in %s starts from (tried %s)", where, strings.Join(found.tried, ", ")),
			"Set Base to the branch or commit the change starts from")
	case baseUnrelated:
		return reject(fmt.Sprintf("BUILD found no common history between %s and HEAD in %s: %v", found.ref, where, found.err),
			"Fetch the missing history, or set Base to the commit the change starts from")
	case baseHasHead:
		return reject(fmt.Sprintf("%s has no committed change: %s already contains HEAD (%.12s)", where, found.ref, change.head),
			"Commit the change on a branch, or set Base to the commit it starts from")
	}
	// The pathspec keeps the change to dir; --no-relative keeps the names
	// from the top of the worktree even where diff.relative is set.
	listed, err := failFirstGit(ctx, dir, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-relative", change.base, change.head, "--", ".")
	if err != nil {
		return codeChange{}, fmt.Errorf("code change: git diff in %s: %w", dir, err)
	}
	for file := range strings.SplitSeq(listed, "\x00") {
		if file != "" && !isSessionDocument(file) {
			change.files = append(change.files, file)
		}
	}
	if len(change.files) == 0 {
		return reject(fmt.Sprintf("%s has no committed change between %.12s and HEAD (%.12s) apart from this session's Wayfinder documents", where, change.base, change.head),
			"Commit the change, or set Repo to the worktree that holds it")
	}
	return change, nil
}

// sessionDocuments reports whether a changed path, from the top of the
// worktree at root, is one of the Wayfinder documents of the session in
// projectDir. Those change in every session, so they never show that code did.
func sessionDocuments(root, projectDir string) func(string) bool {
	never := func(string) bool { return false }
	// Both sides are compared as absolute paths with their links followed:
	// a relative session folder, or one reached through a link, is still the
	// session folder.
	project, err := canonicalPath(projectDir)
	if err != nil {
		return never
	}
	top, err := canonicalPath(root)
	if err != nil {
		return never
	}
	relative, err := filepath.Rel(top, project)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return never
	}
	session := filepath.ToSlash(relative)
	return func(file string) bool {
		dir := path.Dir(file)
		if session != "." && dir != session && !strings.HasPrefix(dir, session+"/") {
			return false
		}
		if dir == session && isWayfinderDocument(path.Base(file)) {
			return true
		}
		inside := strings.TrimPrefix(file, session+"/")
		return isWayfinderInternalPath(inside) || strings.HasPrefix(inside, ".wayfinder-cache/")
	}
}

// isWayfinderDocument reports whether a file name is one Wayfinder writes or
// commits in a session folder: its status and history, a phase deliverable,
// and the architecture and decision records DESIGN commits.
func isWayfinderDocument(name string) bool {
	if strings.HasPrefix(name, "WAYFINDER-") || name == "ARCHITECTURE.md" {
		return true
	}
	prefix, _, found := strings.Cut(name, "-")
	return found && strings.HasSuffix(name, ".md") && (prefix == "ADR" || slices.Contains(status.AllPhases(), prefix))
}

// requireRecognisedCode requires one of the build directories dirs to hold
// code the build and test gates can run, unless the project type only needs a
// change to exist. A Go directory with no go.mod, such as a workspace root,
// is no such directory: the go command builds only inside a module.
func requireRecognisedCode(dirs []string, where string, check codeCheck) error {
	if check == codeChanged {
		return nil
	}
	var noModule string
	for _, dir := range dirs {
		files, err := findCodeFiles(dir)
		if err != nil {
			return NewValidationError(codeChangeAction, fmt.Sprintf("failed to find code files in %s: %v", dir, err),
				"Check the directory's permissions")
		}
		language, langErr := detectProjectLanguage(dir)
		switch {
		case langErr != nil || len(files) == 0:
		case language == "go" && goWithoutModule(dir) != "":
			noModule = goWithoutModule(dir)
		default:
			return nil
		}
	}
	if noModule != "" {
		return NewValidationError(codeChangeAction,
			fmt.Sprintf("BUILD has nowhere to build the change in %s: %s, and the change touches none of its modules", where, noModule),
			"Commit the change in one of the modules, set Repo to the module that holds it, or, if this project changes no code BUILD must build, say why on a No code change line\n\n"+codeChangeFormat)
	}
	return NewValidationError(codeChangeAction,
		fmt.Sprintf("BUILD builds and tests the change, and %s has no code it recognises", where),
		"Set Repo to the directory that holds the project's go.mod, go.work, package.json, Cargo.toml, pom.xml, build.gradle, requirements.txt or setup.py\n\n"+codeChangeFormat)
}
