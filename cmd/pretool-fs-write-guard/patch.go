package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/vbonnet/dear-agent/internal/fsguard"
)

const (
	updateFileHeader = "*** Update File: "
	moveToHeader     = "*** Move to: "
)

// checkPatch applies the policy to every file a Codex patch names and blocks
// the whole patch on the first one that isn't allowed.
func checkPatch(patch, cwd string, out, errOut io.Writer) int {
	targets := patchTargets(patch)
	if len(targets) == 0 {
		_, _ = fmt.Fprintln(errOut, "This apply_patch call names no file that the write "+
			"guard can read, so it was blocked. Send a patch with \"*** Add File:\", "+
			"\"*** Update File:\" or \"*** Delete File:\" lines.")
		return 2
	}

	itc, _ := fsguard.NewInterceptor() // see run: a bad config keeps enforcing
	for _, target := range targets {
		// Codex doesn't expand "~" or "$HOME" in a patch, so anchor a relative
		// path here, before the policy would read them as the home folder.
		if !filepath.IsAbs(target) {
			target = filepath.Join(cwd, target)
		}
		if d := itc.CheckWrite("apply_patch", target, cwd); !d.Allowed {
			return emitDecision(d, out, errOut)
		}
	}
	return 0
}

// patchTargets returns every path that a Codex patch adds, updates, deletes or
// moves to. It follows Codex's own parser: file headers may be indented, except
// inside an update, where an indented line is context.
func patchTargets(patch string) []string {
	var targets []string
	inUpdate := false
	for line := range strings.Lines(patch) {
		if inUpdate {
			line = strings.TrimRightFunc(line, unicode.IsSpace)
		} else {
			line = strings.TrimSpace(line)
		}
		for _, header := range []string{"*** Add File: ", "*** Delete File: ", updateFileHeader, moveToHeader} {
			path, ok := strings.CutPrefix(line, header)
			if !ok {
				continue
			}
			targets = append(targets, path)
			if header != moveToHeader {
				inUpdate = header == updateFileHeader
			}
		}
	}
	return targets
}
