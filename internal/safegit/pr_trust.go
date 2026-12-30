package safegit

import "strings"

// TrustedPRAuthor reports whether a command that merges pull requests nobody
// named to it may act on this one. The repo is public, so a pull request from
// anyone else could carry text that steers a fix agent or code that merges
// once CI is green. Only the repo owner's own branches and Dependabot qualify;
// a missing author fails closed.
//
// author is written as `gh pr list` writes it, where a bot is "app/" and its
// name, so an account that is merely named dependabot does not qualify.
func TrustedPRAuthor(repo, author string, crossRepository bool) bool {
	if crossRepository {
		return false
	}
	owner, _, _ := strings.Cut(repo, "/")
	return author != "" && (strings.EqualFold(author, owner) || author == "app/dependabot")
}
