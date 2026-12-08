package fsguard

import "strings"

// This file holds the shell forms that hide a push from a reading of the
// command word alone, or that leave its destination to be decided at run time.
// Each was a way to reach a protected branch with a force-push the scanner did
// not see or could not judge.

// reservedWords are Bash reserved words that can stand ahead of a simple
// command's own first word. `! git push -f origin main` runs the push and
// negates only its status; `then git push ...` runs it as an if-branch.
var reservedWords = map[string]bool{
	"!": true, "if": true, "then": true, "elif": true, "else": true,
	"do": true, "while": true, "until": true,
}

// stripReservedWords peels leading reserved words off a simple command.
// mayNotRun reports whether one of them makes the command conditional (every
// word but `!`, which runs the command and only inverts its status), so a `cd`
// behind it cannot be assumed to have moved the shell.
func stripReservedWords(tokens []string) (rest []string, mayNotRun bool) {
	for len(tokens) > 0 && reservedWords[tokens[0]] {
		if tokens[0] != "!" {
			mayNotRun = true
		}
		tokens = tokens[1:]
	}
	return tokens, mayNotRun
}

// shellScript returns the script a shell runs from its command line: the
// `-c SCRIPT` and `eval ...` forms shellWrapped recognizes, plus a `-c` folded
// into a short-option cluster (`bash -lc '...'`), which is how login shells
// are usually asked to run one command.
func shellScript(cmd string, rest []string) (script string, ok bool) {
	if script, ok := shellWrapped(cmd, rest); ok {
		return script, true
	}
	if !shellCmds[cmd] {
		return "", false
	}
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "-o" || a == "+o" || a == "-O" || a == "+O":
			i++ // shell option name
		case strings.HasPrefix(a, "--"):
			// long options (--login, --norc) take no separate value
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if strings.ContainsRune(a[1:], 'c') && i+1 < len(rest) {
				return rest[i+1], true
			}
		default:
			return "", false // a script file or its arguments
		}
	}
	return "", false
}

// shellExpansion reports a push whose operands Bash expands before git sees
// them. `git push -f origin "$branch"` reaches main when branch=main, yet read
// literally it names a branch called `$branch`. Single-quoted text is not
// expanded by Bash, but the tokenizer does not keep quoting, so any `$` or
// backquote is treated as an expansion: refusing a branch literally named with
// a dollar sign costs far less than force-pushing main.
func shellExpansion(args []string, cFlag string) string {
	for _, a := range args {
		if strings.ContainsAny(a, "$`") {
			return "a shell expansion in the push operands (" + a + ")"
		}
	}
	// Guard.expand resolves a leading $HOME itself, so only what follows it
	// is unknown.
	dir := cFlag
	for _, home := range []string{"${HOME}", "$HOME"} {
		if rest, found := strings.CutPrefix(dir, home); found {
			dir = rest
			break
		}
	}
	if strings.ContainsAny(dir, "$`") {
		return "a shell expansion in the repository directory (" + cFlag + ")"
	}
	return ""
}

// pushRedirectingConfig reports a git configuration key that can change where
// a push lands: the push and remote sections choose remote and refspec,
// branch.<name>.merge feeds push.default=upstream, and url.<base>.pushInsteadOf
// rewrites the remote itself.
func pushRedirectingConfig(assignment string) bool {
	key, _, _ := strings.Cut(assignment, "=")
	key = strings.ToLower(key)
	for _, section := range []string{"push.", "remote.", "branch.", "url."} {
		if strings.HasPrefix(key, section) {
			return true
		}
	}
	return false
}

// gitGlobalOverride inspects the global options of a git invocation (the
// arguments before the subcommand) for an override that redirects the push
// away from what the repository's own configuration says: a `-c` or
// `--config-env` in a push-routing section, or a --git-dir/--work-tree that
// points the push at another repository than the one the scanner resolved.
func gitGlobalOverride(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, value, glued := strings.Cut(a, "=")
		switch {
		case (a == "-c" || a == "--config-env") && i+1 < len(args):
			if pushRedirectingConfig(args[i+1]) {
				return "a git configuration override (" + a + " " + args[i+1] + ")"
			}
			i++
		case glued && name == "--config-env":
			if pushRedirectingConfig(value) {
				return "a git configuration override (" + a + ")"
			}
		case name == "--git-dir" || name == "--work-tree":
			return "a git repository override (" + name + ")"
		case gitGlobalOptsWithValue[a]:
			i++
		case strings.HasPrefix(a, "-"):
			// a flag without a value
		default:
			return "" // the subcommand: globals end here
		}
	}
	return ""
}

// envOverride inspects the assignments ahead of a push's command word
// (`GIT_DIR=... git push`, `env GIT_CONFIG_COUNT=1 ... git push`) for the
// environment forms of the same overrides gitGlobalOverride looks for.
func envOverride(prefix []string) string {
	for _, tok := range prefix {
		if !isEnvAssignment(tok) {
			continue
		}
		name, _, _ := strings.Cut(tok, "=")
		if strings.HasPrefix(name, "GIT_CONFIG") || name == "GIT_DIR" || name == "GIT_WORK_TREE" {
			return "a git environment override (" + name + ")"
		}
	}
	return ""
}
