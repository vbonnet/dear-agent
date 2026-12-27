// Package lessons finds past retrospectives that mention the terms of a new
// piece of work, so RESEARCH can start from what earlier work already learned.
//
// The search is plain text on purpose. It needs no index, model or service,
// so it returns the same answer for the same archive and terms every time.
package lessons

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxFileBytes    = 1 << 20 // larger Markdown files are transcripts, not retrospectives
	maxExcerpts     = 3
	maxExcerptRunes = 200
)

// Match is one past retrospective that mentions at least one search term.
type Match struct {
	Path     string   // relative to the searched root
	Terms    []string // the search terms it mentions, in the order given
	Excerpts []string // the lines that mention the most terms

	hits int // lines mentioning any term, used only to break ties
}

// Report is the outcome of one search.
type Report struct {
	Searched   int     // distinct retrospectives read
	Unreadable int     // files or directories that could not be read
	Matches    []Match // best match first
}

// Search reads every retrospective under root and ranks those that mention
// the terms: most distinct terms first, then most matching lines, then path.
// Byte-identical copies count once. Matching ignores case.
func Search(root string, terms []string) (Report, error) {
	terms = normalizeTerms(terms)
	if len(terms) == 0 {
		return Report{}, errors.New("name at least one search term")
	}
	// Resolve the operator's chosen root once. WalkDir still skips symlinks
	// inside the archive, so they cannot pull unrelated trees into the search.
	root, err := filepath.Abs(root)
	if err != nil {
		return Report{}, fmt.Errorf("locate the archive root: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return Report{}, fmt.Errorf("resolve the archive root: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return Report{}, fmt.Errorf("read the archive root: %w", err)
	}
	if !info.IsDir() {
		return Report{}, fmt.Errorf("archive root %s is not a directory", root)
	}

	s := search{root: root, terms: terms, seen: map[[sha256.Size]byte]bool{}}
	if err := filepath.WalkDir(root, s.visit); err != nil {
		return Report{}, fmt.Errorf("search the archive: %w", err)
	}
	slices.SortFunc(s.report.Matches, func(a, b Match) int {
		return cmp.Or(
			cmp.Compare(len(b.Terms), len(a.Terms)),
			cmp.Compare(b.hits, a.hits),
			cmp.Compare(a.Path, b.Path),
		)
	})
	return s.report, nil
}

type search struct {
	root   string
	terms  []string
	seen   map[[sha256.Size]byte]bool // content already read
	report Report
}

func (s *search) visit(path string, d fs.DirEntry, walkErr error) error {
	if walkErr != nil {
		if path == s.root {
			return walkErr
		}
		s.report.Unreadable++
		if d != nil && d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}
	if d.IsDir() {
		if d.Name() == ".git" || d.Name() == "node_modules" {
			return filepath.SkipDir
		}
		return nil
	}
	rel, err := filepath.Rel(s.root, path)
	if err != nil {
		return err
	}
	// Include the selected root's name, never its parent directories.
	if d.Type().IsRegular() && isRetrospective(filepath.Join(filepath.Base(s.root), rel)) {
		s.read(path, rel)
	}
	return nil
}

func (s *search) read(path, rel string) {
	content, ok := readBounded(path)
	if !ok {
		s.report.Unreadable++
		return
	}
	digest := sha256.Sum256(content)
	if s.seen[digest] {
		return
	}
	s.seen[digest] = true
	s.report.Searched++
	if match, found := matchTerms(string(content), s.terms); found {
		match.Path = rel
		s.report.Matches = append(s.report.Matches, match)
	}
}

// normalizeTerms lowercases the terms and drops blanks and repeats.
func normalizeTerms(terms []string) []string {
	var out []string
	for _, term := range terms {
		term = strings.ToLower(strings.TrimSpace(term))
		if term != "" && !slices.Contains(out, term) {
			out = append(out, term)
		}
	}
	return out
}

// isRetrospective includes the root directory itself when identifying a
// retrospective: a Markdown file with "retro" in its name, or any Markdown
// file under a directory named retrospectives.
func isRetrospective(path string) bool {
	rel := strings.ToLower(filepath.ToSlash(path))
	if !strings.HasSuffix(rel, ".md") {
		return false
	}
	segments := strings.Split(rel, "/")
	last := len(segments) - 1
	return strings.Contains(segments[last], "retro") || slices.Contains(segments[:last], "retrospectives")
}

func readBounded(path string) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxFileBytes {
		return nil, false
	}
	content, err := os.ReadFile(path)
	return content, err == nil
}

// matchTerms returns the terms content mentions and the lines that mention
// the most of them, in file order.
func matchTerms(content string, terms []string) (Match, bool) {
	type scored struct {
		index, count int
		text         string
	}
	var lines []scored
	mentioned := make([]bool, len(terms))
	index := 0
	for line := range strings.SplitSeq(content, "\n") {
		index++
		lower := strings.ToLower(line)
		count := 0
		for i, term := range terms {
			if strings.Contains(lower, term) {
				mentioned[i] = true
				count++
			}
		}
		if count > 0 {
			lines = append(lines, scored{index: index, count: count, text: line})
		}
	}
	if len(lines) == 0 {
		return Match{}, false
	}
	match := Match{hits: len(lines)}
	for i, term := range terms {
		if mentioned[i] {
			match.Terms = append(match.Terms, term)
		}
	}
	slices.SortStableFunc(lines, func(a, b scored) int { return cmp.Compare(b.count, a.count) })
	lines = lines[:min(len(lines), maxExcerpts)]
	slices.SortFunc(lines, func(a, b scored) int { return cmp.Compare(a.index, b.index) })
	for _, line := range lines {
		match.Excerpts = append(match.Excerpts, excerpt(line.text, match.Terms))
	}
	return match, true
}

func excerpt(line string, terms []string) string {
	line = strings.TrimSpace(line)
	runes := []rune(line)
	if len(runes) <= maxExcerptRunes {
		return string(runes)
	}
	// Keep the first matching term visible even on a long Unicode line.
	lower := strings.ToLower(line)
	first, width := len(lower), 0
	for _, term := range terms {
		if pos := strings.Index(lower, term); pos >= 0 && pos < first {
			first, width = pos, utf8.RuneCountInString(term)
		}
	}
	offset := utf8.RuneCountInString(lower[:first])
	start := max(0, offset-(maxExcerptRunes-min(width, maxExcerptRunes))/2)
	start = min(start, len(runes)-maxExcerptRunes)
	text := strings.TrimSpace(string(runes[start : start+maxExcerptRunes]))
	if start > 0 {
		text = "..." + text
	}
	if start+maxExcerptRunes < len(runes) {
		text += "..."
	}
	return text
}
