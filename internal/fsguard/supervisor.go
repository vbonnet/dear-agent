package fsguard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// This file adds the second policy layer: role capability. The rest of the
// package answers "may this path be written?"; this answers "may this session
// perform implementation work at all?".
//
// A VROOM supervisor (Meta-Orchestrator, Orchestrator, Overseer) coordinates
// workers. It must never do the work itself, for two reasons that are both
// operational rather than stylistic:
//
//  1. A detached supervisor cannot answer a permission prompt. Any
//     tool call that raises a modal wedges the supervisor, and because the
//     Orchestrator is the only dispatcher, a wedged supervisor stalls the whole
//     pipeline until a human intervenes.
//  2. Implementation detail crowds out the supervisor's context window. The
//     coordination role degrades exactly as the mesh grows busiest.
//
// Prose in the role prompts already asked for this and did not achieve it, so
// the rule is enforced here where a supervisor cannot talk its way past it.
//
// Unlike the path policy, this layer never softens to warn/ask/defer: an "ask"
// would raise the very modal the rule exists to prevent. See CheckSupervisor*.

// Canonical VROOM supervisor session identities. They are duplicated from
// pkg/vroom/supervisor rather than imported so the PreToolUse hook binary stays
// small and fast, since it runs on every tool call. TestSupervisorIdentities-
// MatchCanonicalTopology imports the topology in the test binary only and fails
// if these ever drift.
const (
	supervisorIDMetaOrchestrator = "vroom-meta-orchestrator"
	supervisorIDOrchestrator     = "vroom-orchestrator"
	supervisorIDOverseer         = "vroom-overseer"
)

// EnvSupervisorID is set in the child environment by `agm supervisor run`.
const EnvSupervisorID = "AGM_SUPERVISOR_ID"

// EnvSessionName is exported into every AGM harness session. For supervisors
// spawned by vroom-dispatch (`agm session new <canonical-id>`) it is the only
// marker present, since that path does not set AGM_SUPERVISOR_ID.
const EnvSessionName = "AGM_SESSION_NAME"

// supervisorSessionNames is the set of AGM session names that identify a
// supervisor. A name outside this set is a worker and is never guarded.
var supervisorSessionNames = map[string]bool{
	supervisorIDMetaOrchestrator: true,
	supervisorIDOrchestrator:     true,
	supervisorIDOverseer:         true,
	// Compact aliases, accepted because heartbeat records and some CLI
	// surfaces address supervisors by them.
	"meta-o":   true,
	"orch":     true,
	"overseer": true,
}

// DetectSupervisor reports whether the current session is a VROOM supervisor,
// returning the identity that matched.
//
// Two spawn paths produce a supervisor and they mark the session differently:
// `agm supervisor run` sets AGM_SUPERVISOR_ID, while vroom-dispatch spawns
// through `agm session new` and sets only AGM_SESSION_NAME. Both are checked,
// because guarding one path would leave the production mesh unguarded.
//
// AGM_SUPERVISOR_ID is trusted when the session's own name corroborates it, or
// when the session has no name at all, including a value that is not
// canonical: that variable is only ever set for a supervisor, so an
// unrecognised value means an unknown supervisor rather than a worker. It is
// not trusted on its own when AGM_SESSION_NAME names some other session,
// because harnessexec.ClaudeEnvironment passes AGM_SUPERVISOR_ID through to
// every child: a worker a supervisor spawns with `agm session new` inherits the
// marker but carries its own worker session name. `agm supervisor run` sets
// AGM_SESSION_NAME to the supervisor id, so a real supervisor always
// corroborates.
//
// AGM_SESSION_NAME alone must match a known supervisor identity, because every
// worker session sets it too.
func DetectSupervisor(getenv func(string) string) (identity string, ok bool) {
	if getenv == nil {
		return "", false
	}
	name := strings.ToLower(strings.TrimSpace(getenv(EnvSessionName)))
	if id := strings.TrimSpace(getenv(EnvSupervisorID)); id != "" {
		if name == "" || strings.EqualFold(name, id) {
			return id, true
		}
	}
	if supervisorSessionNames[name] {
		return name, true
	}
	return "", false
}

// supervisorWritableRoots are the only locations a supervisor may write. They
// are control-plane state, not repository content: heartbeats, the decision
// trail, session records, and scratch space for shaping typed command output.
// ~/beads is deliberately absent, because bead mutation goes through `bd`, and
// a raw write into the tracker store is never the intended path.
func supervisorWritableRoots(home string) []string {
	return []string{
		"/dev", os.TempDir(),
		"/tmp", "/private/tmp", "/var/tmp", "/private/var/tmp",
		"/var/folders", "/private/var/folders",
		filepath.Join(home, ".agm"),
	}
}

// supervisorProtectedAGMPaths are the parts of ~/.agm that are not runtime
// state, so a supervisor may not write them even though ~/.agm itself is
// writable. ~/.agm holds dozens of state files and directories that the mesh
// writes (heartbeats, trails, sessions, escalations, queues, locks), so the
// carveout is expressed as the few paths that govern or contain the work
// rather than as an allowlist that would hard-block any state path it missed:
//
//   - vroom/skills: the installed role instructions every tick rereads. A
//     supervisor that could write them could rewrite its own governing rules.
//   - sandboxes: session sandboxes hold repository checkouts, so writing there
//     is repository work by another path.
//   - bin, hooks, gemini-hooks, openai-hooks: executables and hook wiring that
//     enforce policy on every session.
//   - config.yaml: AGM's own configuration.
func supervisorProtectedAGMPaths(home string) []string {
	agm := filepath.Join(home, ".agm")
	return []string{
		filepath.Join(agm, "vroom", "skills"),
		filepath.Join(agm, "sandboxes"),
		filepath.Join(agm, "bin"),
		filepath.Join(agm, "hooks"),
		filepath.Join(agm, "gemini-hooks"),
		filepath.Join(agm, "openai-hooks"),
		filepath.Join(agm, "config.yaml"),
	}
}

// supervisorGitRead lists git subcommands that only observe a repository.
// Anything absent is treated as a mutation and refused, so an unfamiliar
// subcommand fails closed rather than through. Their arguments are still
// screened by supervisorGitReadArgsSafe, because a few options make even these
// write a file. Subcommands with both a read and a write mode (branch, remote,
// worktree, tag, config, stash) are handled by supervisorDualModeGit instead.
var supervisorGitRead = map[string]bool{
	"log": true, "diff": true, "status": true, "show": true, "blame": true,
	"cat-file": true, "ls-files": true, "ls-tree": true, "ls-remote": true,
	"rev-parse": true, "rev-list": true, "for-each-ref": true, "grep": true,
	"shortlog": true, "show-ref": true, "show-branch": true, "describe": true,
	"merge-base": true, "name-rev": true, "whatchanged": true,
	"diff-tree": true, "diff-index": true, "check-ignore": true,
	"count-objects": true, "verify-commit": true, "annotate": true,
	"var": true, "version": true, "help": true,
}

// gitReadGrammar describes the read mode of one dual-mode git subcommand. An
// invocation is a read only when every flag is one of these and every
// positional is licensed: by a leading read verb, or by a listing flag that
// turns positionals into patterns. Grammars are per subcommand because the
// same flag means different things across them: `--all` lists every branch
// for `git branch` but is an implicit `stash push` for `git stash`.
type gitReadGrammar struct {
	flags      map[string]bool // valueless flags that keep read mode
	valueFlags map[string]bool // read flags that consume the next token
	listFlags  map[string]bool // read flags after which positionals are patterns
	verbs      map[string]bool // read verbs, valid only as the first positional
	// bareMutates marks a subcommand whose no-argument form is a mutation.
	// `git stash` alone means `git stash push`, which saves local changes and
	// reverts the working tree; an empty argument list contains nothing
	// unrecognised, so the argument scan alone would read it as safe.
	bareMutates bool
}

func stringSet(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// refFilterValueFlags are the value-taking ref filters `git branch` and
// `git tag` share. Their value is consumed so it is not mistaken for a name.
var refFilterValueFlags = stringSet(
	"--contains", "--no-contains", "--merged", "--no-merged",
	"--points-at", "--format", "--sort",
)

// supervisorDualModeGit are subcommands whose read mode is useful to a
// supervisor but whose write mode is not.
var supervisorDualModeGit = map[string]gitReadGrammar{
	"branch": {
		flags:      stringSet("-v", "-vv", "-avv", "--verbose", "-a", "--all", "-r", "--remotes", "--show-current"),
		valueFlags: refFilterValueFlags,
		listFlags:  stringSet("-l", "--list"),
	},
	"tag": {
		valueFlags: refFilterValueFlags,
		listFlags:  stringSet("-l", "--list"),
	},
	"remote": {
		flags: stringSet("-v", "--verbose"),
		verbs: stringSet("show", "get-url"),
	},
	"worktree": {
		flags: stringSet("-v", "--verbose", "--porcelain", "-z"),
		verbs: stringSet("list"),
	},
	"config": {
		// --get and friends consume the key, so the `user.email` of
		// `git config --get user.email` is not mistaken for the key of a
		// `git config <key> <value>` write.
		flags:      stringSet("-l", "--list", "--local"),
		valueFlags: stringSet("--get", "--get-all", "--get-regexp"),
		verbs:      stringSet("list", "get"),
	},
	"stash": {
		verbs:       stringSet("list", "show"),
		bareMutates: true,
	},
}

// supervisorGuidance is the block message. It states what was attempted, the
// delegation path to take instead, and why the rule exists, matching the
// package's positive-guidance contract.
func supervisorGuidance(identity, attempt string) string {
	return "Supervisor " + identity + " tried to " + attempt + ". " +
		"Supervisors coordinate; they never perform the work. Delegate it " +
		"instead: file or update the bead with the acceptance criteria " +
		"(`bd --db ~/beads/context-engine/.beads --dolt-auto-commit on ...`) " +
		"and let the Orchestrator dispatch a worker for it through " +
		"`vroom-dispatch-direct`, which owns worker spawning. If the work is " +
		"already dispatched, follow it on the bead and the PR.\n\n" +
		"Why this is blocked rather than confirmed: a detached supervisor " +
		"cannot answer a permission prompt, so a modal here stalls dispatch " +
		"for the whole mesh, and implementation detail spends the context " +
		"window the coordination role depends on."
}

// CheckSupervisorWrite applies the role policy to a file-tool call (Edit,
// Write, MultiEdit, NotebookEdit) made by supervisor identity. Writes under the
// control-plane roots are allowed; every other path is refused with delegation
// guidance.
//
// Unlike Classify, this fails CLOSED: a path that cannot be expanded is refused
// rather than allowed, because a supervisor has no legitimate write outside the
// narrow control-plane set and the cost of a wrong allow is a wedged mesh.
func (g *Guard) CheckSupervisorWrite(identity, tool, path, cwd string) (allowed bool, message string) {
	attempt := "edit " + path + " with the " + tool + " tool"
	if strings.TrimSpace(path) == "" {
		return false, supervisorGuidance(identity, "use "+tool)
	}
	resolved := g.Resolve(path, cwd)
	if !filepath.IsAbs(resolved) {
		return false, supervisorGuidance(identity, attempt)
	}
	if g.supervisorWritable(resolved) {
		return true, ""
	}
	return false, supervisorGuidance(identity, attempt)
}

// supervisorWritable reports whether an already-resolved absolute path lies
// under a control-plane root and outside every protected AGM path.
func (g *Guard) supervisorWritable(resolved string) bool {
	return !g.underAny(resolved, supervisorProtectedAGMPaths(g.Home)) &&
		g.underAny(resolved, supervisorWritableRoots(g.Home))
}

// underAny reports whether an already-resolved path lies under one of roots.
// Each root counts as written and as resolved, because the target has been
// followed through symlinks: AGM's centralized storage makes ~/.agm a link to
// the workspace's storage directory, and macOS links /tmp to /private/tmp.
func (g *Guard) underAny(resolved string, roots []string) bool {
	return slices.ContainsFunc(roots, func(root string) bool {
		return under(resolved, root) || under(resolved, g.resolve(root))
	})
}

// CheckSupervisorCommand applies the role policy to a Bash command run by
// supervisor identity. It reuses the shared segment walker, so runner
// stripping, shell nesting, redirections, and `cd` tracking behave exactly as
// they do for the path policy; only the two judgements differ.
//
// Tokenisation still fails open, matching InspectCommand: an unparseable
// command is left to the native deny rules rather than blocked on a guess.
func (g *Guard) CheckSupervisorCommand(identity, command, cwd string) (allowed bool, message string) {
	return g.inspect(command, cwd, 0, g.supervisorCommandPolicy(identity))
}

// Enter the shared walker before any worker-specific shell guidance. In
// particular, switching to a file tool is never a remedy for a supervisor.
func (g *Guard) inspectSupervisor(command, cwd string, depth int, pol commandPolicy) (bool, string) {
	// A quoted substitution hides a command from the segment walker. A
	// patch body can also contain unmatched quotes that defeat tokenisation.
	if strings.Contains(command, "$(") || strings.Contains(command, "`") ||
		strings.Contains(command, "*** Begin Patch") {
		return false, supervisorGuidance(pol.supervisor, "run a command substitution or inline patch")
	}
	tokens, ok := tokenize(command)
	if !ok {
		return true, ""
	}
	for i, tok := range tokens {
		if tok == "|&" {
			tokens[i] = "|"
		}
	}
	if name := gitVariableSet(tokens); name != "" {
		return false, supervisorGuidance(pol.supervisor, "set "+name+" for a command")
	}
	return g.checkSegments(tokens, cwd, depth, pol)
}

// gitVariableSet returns the first GIT_ variable that a command sets in front
// of its command word, directly or through a runner such as env. Many of them
// name a program for git to run (GIT_EXTERNAL_DIFF, GIT_SSH_COMMAND) or add
// configuration that does (GIT_CONFIG_COUNT), so only the harmless ones pass.
func gitVariableSet(tokens []string) string {
	leading := true
	for _, tok := range tokens {
		switch {
		case separators[tok]:
			leading = true
		case !leading:
		case isEnvAssignment(tok) && !isOption(tok):
			name, value, _ := strings.Cut(tok, "=")
			harmless := name == "GIT_OPTIONAL_LOCKS" || name == "GIT_TERMINAL_PROMPT" ||
				name == "GIT_PAGER" && value == "cat"
			if strings.HasPrefix(name, "GIT_") && !harmless {
				return name
			}
		default:
			leading = isOption(tok) || commandRunners[filepath.Base(tok)]
		}
	}
	return ""
}

func (g *Guard) supervisorCommandPolicy(identity string) commandPolicy {
	return commandPolicy{
		supervisor: identity,
		classify: func(target, dir string) (bool, string) {
			if tmp := os.Getenv("TMPDIR"); filepath.IsAbs(tmp) {
				target = strings.NewReplacer("$TMPDIR/", tmp+"/", "${TMPDIR}/", tmp+"/").Replace(target)
			}
			resolved := g.Resolve(target, dir)
			if !filepath.IsAbs(resolved) || !g.supervisorWritable(resolved) {
				return false, supervisorGuidance(identity, "write "+target+" from a shell command")
			}
			return true, ""
		},
		git: func(args []string, _ string) (bool, string) {
			return supervisorGitAllowed(identity, args)
		},
	}
}

// Typed coordination tools own their state changes. Keep the path checks
// for mkdir and tee. Unknown programs (including formatters) require a worker.
var supervisorCommands = stringSet(
	"agm", "wayfinder", "bd", "vroom-dispatch-direct", "pr-blockers",
	"ls", "cat", "head", "tail", "wc", "grep", "jq", "cut", "tr", "stat",
	"pwd", "date", "echo", "printf", "true", "false", "mkdir", "tee",
	"diff", "cmp", "comm", "basename", "dirname", "realpath", "readlink",
	"which", "type", "test", "[", "sleep", "du", "df", "ps",
)

var supervisorGH = stringSet(
	"pr view", "pr list", "pr checks", "pr diff", "pr status", "pr review", "pr comment",
	"run view", "run list", "run watch", "issue view", "issue list", "repo view",
)

// Restrict sed to printing lines or ranges. Even -n permits w and e scripts.
var sedPrint = regexp.MustCompile(`^([0-9]+|\$|/[^/]+/)?(,([0-9]+|\$|/[^/]+/))?p$`)

func supervisorSedRead(args []string) bool {
	if len(args) < 2 || args[0] != "-n" {
		return false
	}
	if args[1] == "-e" {
		args = args[1:]
	}
	return len(args) >= 2 && sedPrint.MatchString(args[1]) && !slices.ContainsFunc(args[2:], isOption)
}

// sortOption matches the sort options that only order or compare. Left out are
// -o, which writes a file, and --compress-program, which runs one.
var sortOption = regexp.MustCompile(`^-([bcCdfghiMnRrsuVz]+|[bdfghiMnRrsuVz]*[kt].*)$`)

// findAction matches the find actions that run a program or change a file.
var findAction = regexp.MustCompile(`^-(exec|ok|delete|fprint|fls)`)

// supervisorGHAPIRead reports whether a gh api call only reads. Sending a field
// or a body turns the request into a POST unless it names GET.
func supervisorGHAPIRead(args []string) bool {
	method, sends := "", false
	for i, a := range args {
		switch {
		case a == "graphql":
			return false
		case a == "--method" && i+1 < len(args):
			method = args[i+1]
		case strings.HasPrefix(a, "--method="):
			method = strings.TrimPrefix(a, "--method=")
		case strings.HasPrefix(a, "--field"), strings.HasPrefix(a, "--raw-field"), strings.HasPrefix(a, "--input"):
			sends = true
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
			j := strings.IndexAny(a, "XfF")
			if j < 0 {
				continue
			}
			if a[j] != 'X' {
				sends = true
			} else if method = strings.TrimPrefix(a[j+1:], "="); method == "" && i+1 < len(args) {
				method = args[i+1]
			}
		}
	}
	return strings.EqualFold(method, "GET") || method == "" && !sends
}

// supervisorReadForms judges the programs that only read in some of their forms.
var supervisorReadForms = map[string]func(args []string) bool{
	"gh":  supervisorGHAllowed,
	"sed": supervisorSedRead,
	"dear-deploy": func(args []string) bool {
		return len(args) >= 1 && args[0] == "status"
	},
	"find": func(args []string) bool {
		return !slices.ContainsFunc(args, findAction.MatchString)
	},
	"sort": func(args []string) bool {
		return !slices.ContainsFunc(args, func(a string) bool { return isOption(a) && !sortOption.MatchString(a) })
	},
	"uniq": func(args []string) bool {
		// A second operand is the file uniq writes to.
		return len(slices.DeleteFunc(slices.Clone(args), isOption)) <= 1
	},
	"rg": func(args []string) bool {
		return !slices.ContainsFunc(args, func(a string) bool { return a == "--pre" || strings.HasPrefix(a, "--pre=") })
	},
}

func supervisorGHAllowed(args []string) bool {
	if len(args) >= 2 && (args[0] == "-R" || args[0] == "--repo") {
		args = args[2:]
	}
	if len(args) >= 1 && args[0] == "api" {
		return supervisorGHAPIRead(args[1:])
	}
	return len(args) >= 2 && supervisorGH[args[0]+" "+args[1]]
}

func supervisorCommandAllowed(cmd string, args []string) bool {
	if reads, ok := supervisorReadForms[cmd]; ok {
		return reads(args)
	}
	if shellCmds[cmd] {
		_, ok := shellWrapped(cmd, args)
		return ok
	}
	return supervisorCommands[cmd]
}

// supervisorGitAllowed judges one git invocation for a supervisor. Read
// subcommands pass; every mutation is refused wherever it runs, including
// inside a worktree, because creating the commit is the worker's job.
func supervisorGitAllowed(identity string, args []string) (allowed bool, message string) {
	_, sub, subArgs := parseGit(args)
	if sub == "" {
		return true, "" // bare `git` or flags only: nothing to judge
	}
	if !supervisorGitGlobalsSafe(args[:len(args)-len(subArgs)-1]) {
		return false, supervisorGuidance(identity, "run git with configuration that can start a program")
	}
	if sub == "fetch" && supervisorFetchSafe(subArgs) {
		return true, ""
	}
	if supervisorGitRead[sub] {
		if supervisorGitReadArgsSafe(sub, subArgs) {
			return true, ""
		}
		return false, supervisorGuidance(identity, "run `git "+sub+"` with an option that writes a file or runs a program")
	}
	if grammar, ok := supervisorDualModeGit[sub]; ok {
		if len(subArgs) == 0 && grammar.bareMutates {
			return false, supervisorGuidance(identity, "run `git "+sub+"`")
		}
		if grammar.isRead(subArgs) {
			return true, ""
		}
	}
	return false, supervisorGuidance(identity, "run `git "+sub+"`")
}

// displayConfig matches the git configuration that only changes how output looks.
var displayConfig = regexp.MustCompile(`(?i)^(color\.[a-z.]+|core\.(quotepath|abbrev)|log\.date)(=|$)`)

// supervisorGitGlobalsSafe screens the options in front of the subcommand. A
// configuration value given there can name a program that even a read runs
// (diff.external, core.pager, core.fsmonitor), so only display settings pass.
func supervisorGitGlobalsSafe(globals []string) bool {
	for i := 0; i < len(globals); i++ {
		a := globals[i]
		switch {
		case a == "-c":
			if i++; i >= len(globals) || !displayConfig.MatchString(globals[i]) {
				return false
			}
		case strings.HasPrefix(a, "-c"):
			if !displayConfig.MatchString(a[len("-c"):]) {
				return false
			}
		case strings.HasPrefix(a, "--config-env"), strings.HasPrefix(a, "--exec-path="):
			return false
		case gitGlobalValueOptions[a]:
			i++
		}
	}
	return true
}

// Permit plain fetch and source refs, never a destination, a ref map, or
// options such as -u and --stdin that change or hide the refs being updated.
func supervisorFetchSafe(args []string) bool {
	for _, a := range args {
		switch a {
		case "--all", "--prune", "-p", "--no-tags", "--quiet", "-q", "--verbose", "-v", "--dry-run", "--":
			continue
		}
		if strings.HasPrefix(a, "-") || strings.Contains(a, ":") || a == "tag" {
			return false
		}
	}
	return true
}

// supervisorGitReadArgsSafe screens a read subcommand's arguments for the
// options that make it write or run a program after all: the diff family's
// --output=<file> writes its output to a path, --ext-diff, --textconv and
// --filters run the configured helper, and grep's -O / --open-files-in-pager
// runs an arbitrary program on the matches. Long options are matched by
// unambiguous prefix too, since git's option parser accepts abbreviations.
// Everything after `--` is a pathspec, not an option.
//
// A helper that the owner's own git configuration sets for every diff still
// runs. The guard limits what a supervisor asks for, not how git is set up.
func supervisorGitReadArgsSafe(sub string, args []string) bool {
	for _, a := range args {
		if a == "--" {
			return true
		}
		if strings.HasPrefix(a, "--") {
			flag, _, _ := strings.Cut(a, "=")
			if abbreviates(flag, "--output", len("--out")) || abbreviates(flag, "--ext-diff", len("--ext")) ||
				abbreviates(flag, "--textconv", len("--textc")) || flag == "--filters" {
				return false
			}
			if sub == "grep" && abbreviates(flag, "--open-files-in-pager", len("--open")) {
				return false
			}
			continue
		}
		// A short-option cluster such as -nO carries -O too.
		if sub == "grep" && strings.HasPrefix(a, "-") && strings.Contains(a, "O") {
			return false
		}
	}
	return true
}

// abbreviates reports whether flag is option itself or an abbreviation of it
// at least minLen characters long.
func abbreviates(flag, option string, minLen int) bool {
	return len(flag) >= minLen && strings.HasPrefix(option, flag)
}

// isRead reports whether a dual-mode subcommand's arguments keep it in read
// mode. Every flag must be one of the grammar's read flags; a positional is
// allowed only as the leading read verb, after a read verb (`git remote show
// origin`), or anywhere once a listing flag has made positionals patterns
// (`git branch --list 'release/*'`, `git tag -l 'v1.*'`). Otherwise a
// positional names something being created or set (`git branch newbranch`,
// `git config key value`), so the check fails closed on whatever it does not
// recognise.
func (gr gitReadGrammar) isRead(args []string) bool {
	positionals := 0
	sawVerb, listing := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if positionals == 0 && gr.verbs[a] {
				sawVerb = true
			}
			positionals++
			continue
		}
		// Split --flag=value so the flag is matched on its own; the glued
		// value needs no separate handling.
		flag, _, glued := strings.Cut(a, "=")
		switch {
		case gr.listFlags[flag]:
			listing = true
		case gr.flags[flag]:
		case gr.valueFlags[flag]:
			if !glued {
				i++ // consume the separate value
			}
		default:
			return false
		}
	}
	return positionals == 0 || sawVerb || listing
}
