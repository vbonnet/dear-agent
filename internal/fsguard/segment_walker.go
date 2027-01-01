package fsguard

// segmentWalker carries the directory state that `cd` and subshell tracking
// mutate while checkSegments walks a command. Holding it in one place keeps the
// walk itself short enough to read, and to stay inside the repository's
// cyclomatic-complexity budget.
type segmentWalker struct {
	g   *Guard
	pol commandPolicy

	// currentDir is the directory the shell has reached at this point.
	currentDir string
	// alsoCheck holds directories a relative target might *also* resolve
	// against, because a `cd` that would have moved the shell there may not
	// have run. `false && cd /tmp; rm AGENTS.md` leaves the shell in the
	// original directory, and tracking only the post-`cd` path would classify
	// the removal against /tmp and miss the protected file. A `cd` in a
	// pipeline has the same mismatch: it runs in a subshell.
	alsoCheck []string
	// subshellDirs saves the enclosing cwd per open `(`.
	subshellDirs []string
}

// classify judges a write target against every directory the shell may be in.
func (w *segmentWalker) classify(target string) (bool, string) {
	if ok, msg := w.pol.classify(target, w.currentDir); !ok {
		return false, msg
	}
	for _, dir := range w.alsoCheck {
		if ok, msg := w.pol.classify(target, dir); !ok {
			return false, msg
		}
	}
	return true, ""
}

// trackSubshell consumes a lone `(` or `)` segment, reporting whether it did.
// A `cd` inside `( … )` is undone when the subshell exits, so the enclosing
// directory is restored on `)`; otherwise `(cd /tmp); rm AGENTS.md` would
// classify the removal against /tmp while it really runs in cwd.
func (w *segmentWalker) trackSubshell(seg segment) bool {
	if len(seg.tokens) != 1 {
		return false
	}
	switch seg.tokens[0] {
	case "(":
		w.subshellDirs = append(w.subshellDirs, w.currentDir)
		return true
	case ")":
		if n := len(w.subshellDirs); n > 0 {
			w.currentDir = w.subshellDirs[n-1]
			w.subshellDirs = w.subshellDirs[:n-1]
			w.alsoCheck = nil
		}
		return true
	}
	return false
}

// trackCD consumes a `cd` segment, reporting whether it did.
//
// `cd` is matched on the literal command word, not the basename: only the shell
// builtin changes the shell's directory. An external program that merely
// happens to be named `cd` (`/tmp/cd /tmp`) cannot change its parent's cwd, so
// tracking it would move the guard's idea of the directory away from where the
// following commands actually run.
func (w *segmentWalker) trackCD(seg segment, args []string) bool {
	if args[0] != "cd" || len(args) < 2 {
		return false
	}
	next := w.g.expand(args[1], w.currentDir)
	if seg.conditional() {
		// The shell may still be in the previous directory, so keep it as a
		// candidate rather than replacing it.
		w.alsoCheck = append(w.alsoCheck, w.currentDir)
	} else {
		// An unconditional `cd` definitely ran; earlier uncertainty is
		// resolved and the candidate set collapses.
		w.alsoCheck = nil
	}
	w.currentDir = next
	return true
}
