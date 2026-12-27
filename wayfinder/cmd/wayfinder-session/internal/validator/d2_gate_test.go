package validator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateResearchContent_FileNotFound(t *testing.T) {
	// Use non-existent directory
	projectDir := "/tmp/nonexistent-project-12345"

	err := validateResearchContent(projectDir)
	if err == nil {
		t.Fatal("expected error for missing RESEARCH file, got nil")
		return
	}

	if !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("expected 'does not exist' error, got: %v", err)
	}
}

func TestValidateResearchContent_FileTooLarge(t *testing.T) {
	// Create temp dir with huge RESEARCH file
	tmpDir := t.TempDir()
	researchPath := filepath.Join(tmpDir, "RESEARCH-existing-solutions.md")

	// Create file larger than 1MB
	largeContent := strings.Repeat("a", maxFileSizeBytes+1)
	if err := os.WriteFile(researchPath, []byte(largeContent), 0644); err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}

	err := validateResearchContent(tmpDir)
	if err == nil {
		t.Fatal("expected error for large file, got nil")
		return
	}

	if !strings.Contains(err.Error(), "too large") {
		t.Errorf("expected 'too large' error, got: %v", err)
	}
}

func TestValidateResearchContent_MissingOverlap(t *testing.T) {
	// Use test fixture
	projectDir := "testdata"

	// Copy missing-overlap fixture to temp dir
	tmpDir := t.TempDir()
	src := filepath.Join(projectDir, "research-missing-overlap.md")
	dst := filepath.Join(tmpDir, "RESEARCH-existing-solutions.md")
	content, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}
	if err := os.WriteFile(dst, content, 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	err = validateResearchContent(tmpDir)
	if err == nil {
		t.Fatal("expected error for missing overlap, got nil")
		return
	}

	if !strings.Contains(err.Error(), "overlap") {
		t.Errorf("expected 'overlap' error, got: %v", err)
	}
}

func TestValidateResearchContent_MissingSearchMethodology(t *testing.T) {
	// Use test fixture with overlap < 100% but no search methodology
	projectDir := "testdata"

	// Copy missing-methodology fixture to temp dir
	tmpDir := t.TempDir()
	src := filepath.Join(projectDir, "research-missing-methodology.md")
	dst := filepath.Join(tmpDir, "RESEARCH-existing-solutions.md")
	content, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}
	if err := os.WriteFile(dst, content, 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	err = validateResearchContent(tmpDir)
	if err == nil {
		t.Fatal("expected error for missing search methodology, got nil")
		return
	}

	if !strings.Contains(err.Error(), "methodology") {
		t.Errorf("expected 'methodology' error, got: %v", err)
	}
}

func TestValidateResearchContent_SearchMethodologyOptional(t *testing.T) {
	// With 100% overlap, search methodology is optional
	projectDir := "testdata"

	// Copy valid-100 fixture to temp dir
	tmpDir := t.TempDir()
	src := filepath.Join(projectDir, "research-valid-100.md")
	dst := filepath.Join(tmpDir, "RESEARCH-existing-solutions.md")
	content, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}
	if err := os.WriteFile(dst, content, 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	err = validateResearchContent(tmpDir)
	if err != nil {
		t.Errorf("expected no error for 100%% overlap without methodology, got: %v", err)
	}
}

func TestValidateResearchContent_TooShort(t *testing.T) {
	// File with < 200 words
	projectDir := "testdata"

	// Copy too-short fixture to temp dir
	tmpDir := t.TempDir()
	src := filepath.Join(projectDir, "research-too-short.md")
	dst := filepath.Join(tmpDir, "RESEARCH-existing-solutions.md")
	content, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}
	if err := os.WriteFile(dst, content, 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	err = validateResearchContent(tmpDir)
	if err == nil {
		t.Fatal("expected error for short file, got nil")
		return
	}

	if !strings.Contains(err.Error(), "too short") {
		t.Errorf("expected 'too short' error, got: %v", err)
	}
}

func TestValidateResearchContent_Valid(t *testing.T) {
	// Valid RESEARCH file with all required fields
	projectDir := "testdata"

	// Copy valid-87 fixture to temp dir
	tmpDir := t.TempDir()
	src := filepath.Join(projectDir, "research-valid-87.md")
	dst := filepath.Join(tmpDir, "RESEARCH-existing-solutions.md")
	content, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}
	if err := os.WriteFile(dst, content, 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	err = validateResearchContent(tmpDir)
	if err != nil {
		t.Errorf("expected no error for valid RESEARCH, got: %v", err)
	}
}

func TestExtractOverlapPercentage_Valid(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected int
	}{
		{
			name:     "standard format",
			content:  "## Analysis\n\nOverlap: 87%\n\nDetails...",
			expected: 87,
		},
		{
			name:     "no space",
			content:  "Overlap:100%",
			expected: 100,
		},
		{
			name:     "multiple spaces",
			content:  "Overlap:    0%",
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			overlap, err := extractOverlapPercentage(tt.content)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if overlap != tt.expected {
				t.Errorf("expected %d, got %d", tt.expected, overlap)
			}
		})
	}
}

func TestExtractOverlapPercentage_Missing(t *testing.T) {
	content := "## Analysis\n\nNo overlap field here\n"
	_, err := extractOverlapPercentage(content)
	if err == nil {
		t.Fatal("expected error for missing overlap, got nil")
	}
}

func TestHasSearchMethodology(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected bool
	}{
		{
			name:     "has methodology",
			content:  "## Search methodology\n\nDetailed search...",
			expected: true,
		},
		{
			name:     "capitalized",
			content:  "## Search Methodology\n\nDetails...",
			expected: true,
		},
		{
			name:     "inline mention",
			content:  "The Search methodology section shows...",
			expected: false,
		},
		{
			name:     "mid-line mention after heading marker text",
			content:  "## Analysis\n\nSee Search methodology below.\n",
			expected: false,
		},
		{
			name:     "lowercase level-three heading",
			content:  "### search methodology\n\nDetails...",
			expected: true,
		},
		{
			name:     "level-one heading with suffix",
			content:  "# Search Methodology and Tools\n\nDetails...",
			expected: true,
		},
		{
			name:     "bold ATX heading",
			content:  "## **Search Methodology**\n\nDetails...",
			expected: true,
		},
		{
			name:     "setext heading",
			content:  "Intro.\n\nSearch methodology\n------------------\n\nDetails...",
			expected: true,
		},
		{
			name:     "bold label is not a heading",
			content:  "**Search methodology:** grep and glob",
			expected: false,
		},
		{
			name:     "seven hashes is not a heading",
			content:  "####### Search methodology\n",
			expected: false,
		},
		{
			name:     "missing",
			content:  "## Analysis\n\nNo search section...",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := hasSearchMethodology(tt.content)
			if result != tt.expected {
				t.Errorf("expected %v, got %v", tt.expected, result)
			}
		})
	}
}

func TestExtractOverlapPercentage_Bounds(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    int
		wantErr bool
	}{
		{name: "zero", content: "**Overlap:** 0%", want: 0},
		{name: "hundred", content: "**Overlap:** 100%", want: 100},
		{name: "just over", content: "**Overlap:** 101%", wantErr: true},
		{name: "impossible", content: "Overlap: 999%", wantErr: true},
		{name: "overflows int", content: "Overlap: 99999999999999999999999%", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := extractOverlapPercentage(tt.content)
			if tt.wantErr {
				if !errors.Is(err, errOverlapOutOfRange) {
					t.Fatalf("extractOverlapPercentage(%q) error = %v, want errOverlapOutOfRange", tt.content, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("extractOverlapPercentage(%q) unexpected error: %v", tt.content, err)
			}
			if got != tt.want {
				t.Errorf("extractOverlapPercentage(%q) = %d, want %d", tt.content, got, tt.want)
			}
		})
	}
}

// writeResearchFixture copies a testdata fixture into a temp project dir as
// RESEARCH-existing-solutions.md, applying replace to its content first.
func writeResearchFixture(t *testing.T, fixture string, replace func(string) string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}
	text := string(content)
	if replace != nil {
		text = replace(text)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "RESEARCH-existing-solutions.md"), []byte(text), 0o600); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}
	return dir
}

func TestValidateResearchContent_OverlapAndMethodologyRules(t *testing.T) {
	tests := []struct {
		name    string
		fixture string
		replace func(string) string
		wantErr string // empty means the gate must pass
	}{
		{name: "shipped 87% fixture passes", fixture: "research-valid-87.md"},
		{
			name:    "setext heading with Windows line endings passes",
			fixture: "research-valid-87.md",
			replace: func(s string) string {
				s = strings.Replace(s, "## Search Methodology", "Search Methodology\n---", 1)
				return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
			},
		},
		{name: "shipped 100% fixture passes", fixture: "research-valid-100.md"},
		{
			name:    "0% overlap with heading passes",
			fixture: "research-valid-87.md",
			replace: func(s string) string { return strings.Replace(s, "**Overlap:** 87%", "**Overlap:** 0%", 1) },
		},
		{
			name:    "101% overlap rejected",
			fixture: "research-valid-87.md",
			replace: func(s string) string { return strings.Replace(s, "**Overlap:** 87%", "**Overlap:** 101%", 1) },
			wantErr: "outside 0-100%",
		},
		{
			name:    "999% overlap rejected",
			fixture: "research-valid-100.md",
			replace: func(s string) string { return strings.Replace(s, "**Overlap:** 100%", "**Overlap:** 999%", 1) },
			wantErr: "outside 0-100%",
		},
		{
			name:    "fenced example is not a methodology section",
			fixture: "research-valid-87.md",
			replace: func(s string) string {
				return strings.Replace(s, "## Search Methodology", "~~~md\n## Search Methodology\n~~~", 1)
			},
			wantErr: "search methodology",
		},
		{
			name:    "commented overlap cannot waive the methodology requirement",
			fixture: "research-valid-87.md",
			replace: func(s string) string {
				return strings.Replace(s, "## Search Methodology", "<!-- Overlap: 100% -->", 1)
			},
			wantErr: "search methodology",
		},
		{
			name:    "commented example cannot invalidate a real overlap",
			fixture: "research-valid-87.md",
			replace: func(s string) string {
				return "<!-- Overlap: 999% -->\n" + s
			},
		},
		{
			name:    "sample text cannot fill the word count",
			fixture: "research-valid-87.md",
			replace: func(s string) string {
				return "Overlap: 100%\n\n~~~md\n" + s + "\n~~~\n"
			},
			wantErr: "too short",
		},
		{
			name:    "negative overlap is not hidden by a later percentage",
			fixture: "research-valid-87.md",
			replace: func(s string) string { return "Overlap: -5%\n" + s },
			wantErr: "outside 0-100%",
		},
		{
			name:    "a later paragraph cannot fill an empty overlap",
			fixture: "research-valid-87.md",
			replace: func(s string) string {
				return strings.Replace(s, "**Overlap:** 87%", "**Overlap:**\n<!-- TODO -->\n87% of cases", 1)
			},
			wantErr: "missing overlap",
		},
		{
			name:    "a hidden block cannot turn a mention into a setext heading",
			fixture: "research-valid-87.md",
			replace: func(s string) string {
				return strings.Replace(s, "## Search Methodology", "Search methodology described below.\n<!-- comment -->\n---", 1)
			},
			wantErr: "search methodology",
		},
		{
			name:    "mid-sentence methodology mention rejected",
			fixture: "research-valid-87.md",
			replace: func(s string) string {
				return strings.Replace(s, "## Search Methodology", "We describe our Search Methodology here.", 1)
			},
			wantErr: "search methodology",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeResearchFixture(t, tt.fixture, tt.replace)
			err := validateResearchContent(dir)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected gate to pass, got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("expected error containing %q, got: %v", tt.wantErr, err)
			}
		})
	}
}
