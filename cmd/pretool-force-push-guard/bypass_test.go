package main

import "testing"

// Each of these runs a force-push to main when Bash executes it, but reached
// the guard in a shape the scanner did not recognize as a push, or recognized
// with a destination it could not actually know. The guard must refuse all of
// them; a parse that cannot see the push is not evidence that there is none.
func TestForcePushToMainRefusedWhateverTheShellShape(t *testing.T) {
	repo := newRepo(t)
	refused := []string{
		// Git's value-taking global options precede the subcommand.
		"git -c push.default=current push -f origin main",
		"git -c color.ui=never push -f origin main",
		// A config override that changes where an implicit push lands.
		"git -c remote.origin.push=+HEAD:refs/heads/main push -f origin",
		"git --config-env=remote.origin.push=REFSPEC push -f origin",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=remote.origin.push GIT_CONFIG_VALUE_0=+HEAD:refs/heads/main git push -f origin",
		// Shell-wrapped pushes.
		"bash -c 'git push -f origin main'",
		"bash -lc 'git push -f origin main'",
		"sh -c \"cd /tmp && git -C '" + repo + "' push -f origin main\"",
		"eval git push -f origin main",
		// Reserved words ahead of the command word.
		"! git push -f origin main",
		"if true; then git push -f origin main; fi",
		"while false; do git push -f origin main; done",
		"until true; do safe-push -f origin main; done",
		// Destinations the shell computes at run time.
		`branch=main; git push -f origin "$branch"`,
		`git push -f origin "${BRANCH}"`,
		"git push -f origin $(echo main)",
		"git push -f origin `echo main`",
		`git push -f "$REMOTE" HEAD`,
		// Valid multi-line Bash whose quote spans a newline. The line-at-a-time
		// tokenizer cannot parse it, and an unparseable force-push is refused.
		"git push -f origin main; printf 'x\ny'",
	}
	for _, cmd := range refused {
		if code, msg := decide(t, cmd, repo); code != 2 {
			t.Errorf("%q: exit %d, want 2 (refused)\n%s", cmd, code, msg)
		}
	}
}

// The fixes above must not take back what this PR exists to allow: a
// feature-branch force-push in any of the same shapes, and non-force pushes
// whose operands the shell expands.
func TestFeatureBranchForcePushStillAllowedInTheSameShapes(t *testing.T) {
	repo := newRepo(t)
	allowed := []string{
		"git -c user.name=x push -f origin feature/x",
		"bash -c 'git push -f origin feature/x'",
		"! git push --force-with-lease origin feature/x",
		"if true; then git push -f origin feature/x; fi",
		`git push origin "$branch"`,
		"git push -u origin $(git branch --show-current)",
		// Unparseable, but not a force-push: still fails open.
		`echo "unterminated`,
		"printf 'a\nb'; git push origin feature/x",
	}
	for _, cmd := range allowed {
		if code, msg := decide(t, cmd, repo); code != 0 {
			t.Errorf("%q: exit %d, want 0 (allowed)\n%s", cmd, code, msg)
		}
	}
}
