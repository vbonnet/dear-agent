package main

import (
	"slices"
	"strings"
	"testing"
)

func TestPatchTargets(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		patch []string
		want  []string
	}{
		{
			name: "every kind of change",
			patch: []string{
				"*** Begin Patch",
				"*** Add File: new.txt", "+hello",
				"*** Update File: old.txt", "*** Move to: moved.txt", "@@", "-a", "+b",
				"*** Delete File: /abs/gone.txt",
				"*** End Patch",
			},
			want: []string{"new.txt", "old.txt", "moved.txt", "/abs/gone.txt"},
		},
		{
			name:  "headers with surrounding space and CRLF",
			patch: []string{"*** Begin Patch\r", "  *** Add File: a b.txt \r", "+x\r", "*** End Patch\r"},
			want:  []string{"a b.txt"},
		},
		{
			name:  "added text that looks like a header",
			patch: []string{"*** Begin Patch", "*** Add File: doc.md", "+*** Delete File: other.md", "*** End Patch"},
			want:  []string{"doc.md"},
		},
		{
			name:  "context line that looks like a header",
			patch: []string{"*** Begin Patch", "*** Update File: doc.md", "@@", " *** Delete File: other.md", "-a", "+b", "*** End Patch"},
			want:  []string{"doc.md"},
		},
		{
			name:  "spaces before the path belong to the path",
			patch: []string{"*** Begin Patch", "*** Add File:  /a.txt", "+x", "*** End Patch"},
			want:  []string{" /a.txt"},
		},
		{name: "not a patch", patch: []string{"hello"}},
		{name: "header without a path", patch: []string{"*** Begin Patch", "*** Add File: ", "*** End Patch"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := patchTargets(strings.Join(tc.patch, "\n")); !slices.Equal(got, tc.want) {
				t.Errorf("patchTargets() = %q, want %q", got, tc.want)
			}
		})
	}
}
