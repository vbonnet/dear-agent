package safegit

import "testing"

func TestTrustedPRAuthor(t *testing.T) {
	for _, tc := range []struct {
		name, repo, author string
		cross, want        bool
	}{
		{"owner", "owner/repo", "owner", false, true},
		{"owner in another case", "owner/repo", "Owner", false, true},
		{"Dependabot", "owner/repo", "app/dependabot", false, true},
		{"owner from a fork", "owner/repo", "owner", true, false},
		{"Dependabot from a fork", "owner/repo", "app/dependabot", true, false},
		{"someone else", "owner/repo", "someone", false, false},
		{"another bot", "owner/repo", "app/renovate", false, false},
		{"an account named dependabot", "owner/repo", "dependabot", false, false},
		{"no author", "owner/repo", "", false, false},
		{"no author and no owner", "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TrustedPRAuthor(tc.repo, tc.author, tc.cross); got != tc.want {
				t.Errorf("TrustedPRAuthor(%q, %q, %t) = %t, want %t", tc.repo, tc.author, tc.cross, got, tc.want)
			}
		})
	}
}
