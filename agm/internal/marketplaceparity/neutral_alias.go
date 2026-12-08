package marketplaceparity

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
)

const (
	// maxNeutralAliasScanEntries bounds how many entries the identity scan
	// visits across one neutral plugin's effective tree, symlinked
	// directories included. The real neutral plugins hold a few hundred.
	maxNeutralAliasScanEntries = 10000
	// maxNeutralAliasScanDepth bounds how deep the scan follows directories,
	// so a long chain of links cannot stall validation.
	maxNeutralAliasScanDepth = 32
)

// neutralAliasScan decides whether a neutral plugin's effective tree reaches
// any object of the Claude-only package.
//
// The decision is by filesystem identity (os.SameFile), not by path spelling.
// Spelling is not identity: on a case-insensitive volume
// ../SPEC-GOVERNANCE/skills opens the canonical skills while a lexical
// containment test sees a sibling directory. And the scan follows symlinked
// directories, because validatePlugin does: a noncanonical intermediate
// directory such as shadow/skills -> ../bridge must not hide
// bridge/write-spec -> ../spec-governance/skills/write-spec.
type neutralAliasScan struct {
	canonical []os.FileInfo
	visited   []os.FileInfo
	entries   int
	plugin    PluginEntry
}

// canonicalObjectIdentities records the identity of the Claude-only package
// root and every object beneath it. The package is walked without following
// links, so the set names the package's own objects and nothing it points at.
func canonicalObjectIdentities(canonicalSource string) ([]os.FileInfo, error) {
	var identities []os.FileInfo
	err := filepath.WalkDir(canonicalSource, func(entry string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if len(identities) >= maxNeutralAliasScanEntries {
			return fmt.Errorf("the Claude-only plugin source exceeds the %d-entry identity scan bound", maxNeutralAliasScanEntries)
		}
		info, err := os.Lstat(entry)
		if err != nil {
			return err
		}
		identities = append(identities, info)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("record Claude-only plugin identities: %w", err)
	}
	return identities, nil
}

func (s *neutralAliasScan) isCanonical(info os.FileInfo) bool {
	for _, canonical := range s.canonical {
		if os.SameFile(info, canonical) {
			return true
		}
	}
	return false
}

// markVisited reports whether info is a directory the scan has not entered
// yet, and records it. Identity, not path, detects cycles through links.
func (s *neutralAliasScan) markVisited(info os.FileInfo) bool {
	for _, seen := range s.visited {
		if os.SameFile(info, seen) {
			return false
		}
	}
	s.visited = append(s.visited, info)
	return true
}

func (s *neutralAliasScan) reject(relative string) error {
	return fmt.Errorf(
		"neutral marketplace must not advertise Claude-only plugin identity through nested source %q on plugin %q",
		relative,
		s.plugin.Name,
	)
}

// walk inspects every entry of directory, following links. An entry whose
// link cannot be followed is skipped rather than rejected: a dangling link
// advertises nothing, and refusing it would make an unrelated broken symlink
// fail the whole catalogue.
func (s *neutralAliasScan) walk(directory, relative string, depth int) error {
	if depth > maxNeutralAliasScanDepth {
		return fmt.Errorf("neutral marketplace plugin %q source exceeds the %d-level identity scan depth at %q",
			s.plugin.Name, maxNeutralAliasScanDepth, relative)
	}
	children, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("inspect neutral marketplace plugin %q source %q: %w", s.plugin.Name, relative, err)
	}
	for _, child := range children {
		s.entries++
		if s.entries > maxNeutralAliasScanEntries {
			return fmt.Errorf("neutral marketplace plugin %q source exceeds the %d-entry identity scan bound",
				s.plugin.Name, maxNeutralAliasScanEntries)
		}
		entry := filepath.Join(directory, child.Name())
		entryRelative := path.Join(relative, child.Name())
		info, statErr := os.Stat(entry)
		if statErr != nil {
			continue
		}
		if s.isCanonical(info) {
			return s.reject(entryRelative)
		}
		if !info.IsDir() || !s.markVisited(info) {
			continue
		}
		if err := s.walk(entry, entryRelative, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// rejectNestedCanonicalAlias rejects a neutral plugin whose resolved source,
// or any object reachable beneath it through directories and links, is an
// object of the Claude-only package.
func rejectNestedCanonicalAlias(canonicalSource, resolvedSource string, plugin PluginEntry) error {
	canonical, err := canonicalObjectIdentities(canonicalSource)
	if err != nil {
		return err
	}
	rootInfo, err := os.Stat(resolvedSource)
	if err != nil {
		return fmt.Errorf("inspect neutral marketplace plugin %q source: %w", plugin.Name, err)
	}
	scan := &neutralAliasScan{canonical: canonical, plugin: plugin}
	if scan.isCanonical(rootInfo) {
		return fmt.Errorf(
			"neutral marketplace must not advertise Claude-only plugin identity through resolved source %q on plugin %q",
			plugin.Source,
			plugin.Name,
		)
	}
	if !rootInfo.IsDir() {
		return nil
	}
	scan.markVisited(rootInfo)
	return scan.walk(resolvedSource, ".", 0)
}
