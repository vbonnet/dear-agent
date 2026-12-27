package main

import "regexp"

// prCoversBead reports whether pr is this bead's PR: its title names the
// bead, its branch is the bead's branch, or its body carries the "Closes <id>"
// line safe-pr stamps. Worker branches use the session-normalized id
// (ce-6as.10 -> workers/ce-6as-10/change), so the branch is matched on both
// spellings, and a parent never matches a child's branch.
func prCoversBead(pr pullRequest, id string) bool {
	return mentionsID(pr.Title, id) || branchCoversBead(pr.HeadRefName, id) || bodyClosesBead(pr.Body, id)
}

func branchCoversBead(branch, id string) bool {
	for _, form := range uniqueForms(id, normalizeSessionID(id)) {
		if branchIDRe(form).MatchString(branch) {
			return true
		}
	}
	return false
}

func uniqueForms(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

// branchIDRe matches id as a whole segment of a branch name. Unlike
// mentionsID, a following "-<digit>" is rejected too: in a normalized branch
// that is a child bead (ce-6as-10 is ce-6as.10), not this bead.
func branchIDRe(id string) *regexp.Regexp {
	return cachedRe("branch:"+id, `(^|[^A-Za-z0-9])`+regexp.QuoteMeta(id)+`([^A-Za-z0-9.-]|-[^0-9]|$)`)
}

func bodyClosesBead(body, id string) bool {
	return body != "" && cachedRe("closes:"+id, `(?mi)^\s*closes\s+`+regexp.QuoteMeta(id)+`\s*$`).MatchString(body)
}

func cachedRe(key, pattern string) *regexp.Regexp {
	mentionsIDMu.Lock()
	defer mentionsIDMu.Unlock()
	if re, ok := mentionsIDCache[key]; ok {
		return re
	}
	re := regexp.MustCompile(pattern)
	mentionsIDCache[key] = re
	return re
}
