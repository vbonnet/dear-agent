package safegit

import (
	"context"
	"fmt"
	"strings"
)

// CloudPR is one open pull request as GitHub's REST list shows it. The list
// says nothing about checks or whether the pull request can be merged.
type CloudPR struct {
	Number      int
	Title       string
	IsDraft     bool
	HeadRefName string
	HeadRefOid  string
	BaseRefName string
	// Author is written as `gh pr list` writes it: a bot is "app/" and its name.
	// It is empty when GitHub names nobody.
	Author string
	// IsCrossRepository is also true when the head repository is gone or not
	// named, since the branch is then not known to be in this repository.
	IsCrossRepository bool
}

type restOpenPull struct {
	Number int       `json:"number"`
	Title  string    `json:"title"`
	State  string    `json:"state"`
	Draft  *bool     `json:"draft"`
	User   *restUser `json:"user"`
	Head   struct {
		Ref  string        `json:"ref"`
		SHA  string        `json:"sha"`
		Repo *restRepoName `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string        `json:"ref"`
		Repo *restRepoName `json:"repo"`
	} `json:"base"`
}

type restRepoName struct {
	FullName string `json:"full_name"`
}

type restUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// ghLogin writes an account as `gh pr list` does.
func (u *restUser) ghLogin() string {
	switch {
	case u == nil || u.Login == "":
		return ""
	case u.Type == "Bot":
		return "app/" + strings.TrimSuffix(u.Login, "[bot]")
	default:
		return u.Login
	}
}

// crossRepository reports whether a head is outside the base's repository.
func crossRepository(head, base *restRepoName) bool {
	return head == nil || base == nil || head.FullName == "" || !strings.EqualFold(head.FullName, base.FullName)
}

// CloudOpenPRs lists every open pull request, newest first, for a session where
// RESTOnlySession is true. It fails on an incomplete reply, because a caller
// that counts the list against a limit would act on too low a count. A pull
// request that closes while the pages are read can push another one past them,
// so a list is never proof that a pull request is closed.
func CloudOpenPRs(ctx context.Context, repo string) ([]CloudPR, error) {
	pulls, err := restList[restOpenPull](ctx, repo, "pulls?state=open&sort=created&direction=desc&per_page=100")
	if err != nil {
		return nil, fmt.Errorf("listing open pull requests: %w", err)
	}
	prs := make([]CloudPR, 0, len(pulls))
	seen := make(map[int]bool, len(pulls))
	for i, p := range pulls {
		switch {
		case p.Number < 1:
			return nil, fmt.Errorf("listing open pull requests: entry %d has no number", i+1)
		case seen[p.Number]:
			return nil, fmt.Errorf("listing open pull requests: #%d is listed twice, so the list changed while it was read", p.Number)
		case p.State != "open" || p.Draft == nil || p.Head.Ref == "" || !validGitOID(p.Head.SHA) || p.Base.Ref == "":
			return nil, fmt.Errorf("listing open pull requests: #%d is not open or is missing its draft flag, head or base", p.Number)
		}
		seen[p.Number] = true
		prs = append(prs, CloudPR{
			Number: p.Number, Title: p.Title, IsDraft: *p.Draft,
			HeadRefName: p.Head.Ref, HeadRefOid: p.Head.SHA, BaseRefName: p.Base.Ref,
			Author:            p.User.ghLogin(),
			IsCrossRepository: crossRepository(p.Head.Repo, p.Base.Repo),
		})
	}
	return prs, nil
}
