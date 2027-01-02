// Command log-rotate bounds disk usage for append-only agent and session logs.
//
// For each target path it rotates the live log when it grows past --max-size
// (renaming to path.YYYYMMDD-HHMMSS, optionally gzipped), then prunes the
// target's directory of rotated siblings older than --max-age or beyond
// --max-files. With no positional args and no --targets it sweeps a default
// set covering the VROOM trail and dear-agent state logs.
//
// Usage:
//
//	log-rotate                              # rotate + prune the default targets
//	log-rotate ~/.agm/vroom/trail.jsonl     # specific files
//	log-rotate --dry-run                    # show intended actions, change nothing
//	log-rotate --max-size 50MB --max-age 14d --max-files 20
//	log-rotate --no-compress                # rename without gzip
//	log-rotate --targets '~/.local/state/dear-agent/*.log,*.jsonl'
//
// Exit codes: 0 = success; 1 = one or more targets failed; 2 = usage/flag error.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vbonnet/dear-agent/internal/logrotate"
)

func main() {
	code, err := run(os.Args[1:], os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "log-rotate:", err)
		os.Exit(2)
	}
	os.Exit(code)
}

func run(args []string, stdout, stderr io.Writer) (int, error) {
	opts, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0, nil // -h/-help: usage already printed
	}
	if err != nil {
		return 2, err
	}
	paths, discoverErr, err := opts.selectLogs()
	if err != nil {
		return 2, err
	}
	failed := false
	if discoverErr != nil {
		const prefix = "log-rotate: discover: "
		fmt.Fprintln(stderr, prefix+strings.ReplaceAll(discoverErr.Error(), "\n", "\n"+prefix))
		failed = true
	}
	if len(paths) == 0 && !failed {
		fmt.Fprintln(stdout, "log-rotate: no matching log files")
		return 0, nil
	}
	if !rotateAll(logrotate.New(opts.limits), paths, stderr) || failed {
		return 1, nil
	}
	fmt.Fprintf(stdout, "log-rotate: processed %d file(s)\n", len(paths))
	return 0, nil
}

// options is a valid command line.
type options struct {
	limits     logrotate.Config
	targets    string
	positional []string
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	fs := flag.NewFlagSet("log-rotate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		maxSize    = fs.String("max-size", "10MB", "Maximum file size before rotation")
		maxAge     = fs.String("max-age", "7d", "Delete rotated files older than this")
		maxFiles   = fs.Int("max-files", 10, "Keep at most N rotated copies")
		noCompress = fs.Bool("no-compress", false, "Disable gzip compression of rotated files")
		dryRun     = fs.Bool("dry-run", false, "Show what would be rotated/pruned without acting")
		targets    = fs.String("targets", "", "Comma-separated glob patterns (overrides positional args)")
	)
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	sizeBytes, err := parseSize(*maxSize)
	if err != nil {
		return options{}, fmt.Errorf("--max-size: %w", err)
	}
	age, err := parseDuration(*maxAge)
	if err != nil {
		return options{}, fmt.Errorf("--max-age: %w", err)
	}
	return options{
		limits: logrotate.Config{
			MaxSizeBytes: sizeBytes,
			MaxAge:       age,
			MaxFiles:     *maxFiles,
			Compress:     !*noCompress,
			DryRun:       *dryRun,
		},
		targets:    *targets,
		positional: fs.Args(),
	}, nil
}

// selectLogs finds the logs to work on. DiscoverErr reports places that could
// not be read, and the logs found elsewhere are still good. Err means that the
// request itself is unusable.
func (o options) selectLogs() (paths []string, discoverErr, err error) {
	if o.targets == "" && len(o.positional) == 0 {
		home, err := absoluteHome()
		if err != nil {
			return nil, nil, err
		}
		paths, discoverErr = defaultPaths(home)
		return paths, discoverErr, nil
	}
	patterns, err := explicitPatterns(o.targets, o.positional)
	if err != nil {
		return nil, nil, err
	}
	paths, discoverErr = explicitPaths(patterns)
	return paths, discoverErr, nil
}

// rotateAll rotates each log and then prunes its history, and reports whether
// everything succeeded. It keeps the history of a failed log: retention applies
// only after a rotation succeeds, including a successful under-threshold check.
func rotateAll(r *logrotate.Rotator, paths []string, stderr io.Writer) bool {
	ok := true
	dirs := map[string][]string{}
	for _, p := range paths {
		if err := r.Rotate(p); err != nil {
			fmt.Fprintf(stderr, "log-rotate: rotate %s: %v\n", p, err)
			ok = false
			continue
		}
		dir := filepath.Dir(p)
		dirs[dir] = append(dirs[dir], filepath.Base(p))
	}
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		if err := r.PruneSelected(d, dirs[d]); err != nil {
			fmt.Fprintf(stderr, "log-rotate: prune %s: %v\n", d, err)
			ok = false
		}
	}
	return ok
}

// explicitPatterns validates all input before discovery or rotation.
func explicitPatterns(targets string, positional []string) ([]string, error) {
	patterns := positional
	if targets != "" {
		patterns = nil
		for p := range strings.SplitSeq(targets, ",") {
			if p = strings.TrimSpace(p); p != "" {
				patterns = append(patterns, p)
			}
		}
	}
	var expanded []string
	for _, pattern := range patterns {
		pat, err := expandHome(pattern)
		if err != nil {
			return nil, err
		}
		pat = filepath.FromSlash(pat)
		// Match can stop at the first unmatched star-delimited chunk.
		// For syntax checking only, '?' keeps escapes and classes valid
		// while forcing validation of the whole component in one chunk.
		for part := range strings.SplitSeq(pat[len(filepath.VolumeName(pat)):], string(filepath.Separator)) {
			if _, err := filepath.Match(strings.ReplaceAll(part, "*", "?"), ""); err != nil {
				return nil, fmt.Errorf("bad pattern %q: %w", pattern, err)
			}
		}
		// A directory-only pattern can never select a regular log.
		if !strings.HasSuffix(pat, string(filepath.Separator)) {
			expanded = append(expanded, pat)
		}
	}
	return expanded, nil
}

// explicitPaths distinguishes an inaccessible log from an absent match.
// filepath.Glob would silently discard filesystem errors.
func explicitPaths(patterns []string) ([]string, error) {
	var failures []error
	record := func(err error) {
		const notDirectory = syscall.Errno(267) // Windows ERROR_DIRECTORY
		if runtime.GOOS == "windows" && errors.Is(err, notDirectory) {
			return
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			failures = append(failures, err)
		}
	}
	seen := map[string]struct{}{}
	for _, pattern := range patterns {
		for _, name := range matchLogNames(pattern, record) {
			info, err := os.Lstat(name)
			if err != nil {
				record(err)
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			// A parent traversal across a directory symlink can name a
			// different file after lexical cleanup.
			if strings.Contains(name, ".."+string(filepath.Separator)) {
				name, err = filepath.EvalSymlinks(name)
				if err != nil {
					record(err)
					continue
				}
			}
			seen[filepath.Clean(name)] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(seen)), errors.Join(failures...)
}

func matchLogNames(pattern string, record func(error)) []string {
	volume := filepath.VolumeName(pattern)
	meta := "*?["
	if runtime.GOOS != "windows" {
		meta += "\\"
	}
	if !strings.ContainsAny(pattern[len(volume):], meta) {
		return []string{pattern}
	}
	names := []string{volume}
	parts := strings.Split(pattern[len(volume):], string(filepath.Separator))
	for i, part := range parts {
		var next []string
		for _, prefix := range names {
			if i > 0 {
				prefix += string(filepath.Separator)
			}
			if !strings.ContainsAny(part, meta) {
				next = append(next, prefix+part)
				continue
			}
			dir := prefix
			if dir == "" {
				dir = "."
			}
			entries, err := os.ReadDir(dir)
			record(err)
			for _, entry := range entries {
				if i+1 < len(parts) && !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
					continue
				}
				// explicitPatterns has validated this component.
				if ok, _ := filepath.Match(part, entry.Name()); ok {
					next = append(next, prefix+entry.Name())
				}
			}
		}
		names = next
	}
	return names
}

func absoluteHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", errors.New("log rotation requires an absolute home directory")
	}
	return filepath.Clean(home), nil
}

var escapeWindowsHome = strings.NewReplacer("*", "[*]", "?", "[?]", "[", "[[]")
var escapeHomeGlob = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`)

func expandHome(pattern string) (string, error) {
	hasHomePrefix := len(pattern) >= 2 && pattern[0] == '~' && os.IsPathSeparator(pattern[1])
	if pattern != "~" && !hasHomePrefix {
		return pattern, nil
	}
	home, err := absoluteHome()
	if err != nil {
		return "", err
	}
	// Only the supplied suffix may contain active metacharacters.
	var literal string
	if runtime.GOOS == "windows" {
		// Backslash separates Windows path components. Quote wildcards
		// even in a malformed profile, but leave the volume prefix intact.
		volume := filepath.VolumeName(home)
		literal = volume + escapeWindowsHome.Replace(home[len(volume):])
	} else {
		literal = escapeHomeGlob.Replace(home)
	}
	if pattern == "~" {
		return literal, nil
	}
	// Joining would clean the suffix before pattern validation. Keep
	// directory wildcards, parent segments and trailing separators intact.
	return strings.TrimSuffix(literal, string(filepath.Separator)) + filepath.FromSlash(pattern[1:]), nil
}

// defaultPaths restricts automatic rotation to the two original log locations.
// A directory link below HOME is not a new destination for unattended work.
func defaultPaths(home string) ([]string, error) {
	var paths []string
	var failures []error
	consider := func(path string) {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			failures = append(failures, err)
			return
		}
		if !info.Mode().IsRegular() {
			return
		}
		single, err := singleLogFile(path, info)
		if err != nil {
			failures = append(failures, fmt.Errorf("inspect links for %s: %w", path, err))
		} else if single {
			paths = append(paths, path)
		}
	}

	// The VROOM trail has one fixed name. Its siblings need no inspection.
	if dir, ok, err := logDirectory(home, ".agm/vroom"); err != nil {
		failures = append(failures, err)
	} else if ok {
		consider(filepath.Join(dir, "trail.jsonl"))
	}
	if dir, ok, err := logDirectory(home, ".local/state/dear-agent"); err != nil {
		failures = append(failures, err)
	} else if ok {
		files, err := os.ReadDir(dir)
		if err != nil {
			failures = append(failures, err)
		}
		// ReadDir can return usable entries alongside an error.
		for _, file := range files {
			name := file.Name()
			if strings.HasSuffix(name, ".log") || strings.HasSuffix(name, ".jsonl") {
				consider(filepath.Join(dir, name))
			}
		}
	}
	return paths, errors.Join(failures...)
}

func logDirectory(home, relative string) (string, bool, error) {
	dir := home
	for component := range strings.SplitSeq(relative, "/") {
		dir = filepath.Join(dir, component)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		if !info.IsDir() {
			return "", false, nil
		}
	}
	return dir, true, nil
}

// parseSize parses a human byte size like "10MB", "512KB", "2GB", or a bare
// byte count ("1048576"). It is case-insensitive and accepts both "MB" and "M".
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		factor int64
	}{
		{"GB", 1 << 30}, {"G", 1 << 30},
		{"MB", 1 << 20}, {"M", 1 << 20},
		{"KB", 1 << 10}, {"K", 1 << 10},
		{"B", 1},
	} {
		if strings.HasSuffix(s, u.suffix) {
			mult = u.factor
			s = strings.TrimSpace(strings.TrimSuffix(s, u.suffix))
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	if n < 0 {
		return 0, fmt.Errorf("size must be non-negative")
	}
	return n * mult, nil
}

// parseDuration extends time.ParseDuration with a "d" (day) suffix, since logs
// are pruned on a days-to-weeks scale. "7d" -> 7*24h. Plain Go durations
// ("48h", "30m") still work.
func parseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if d, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.ParseFloat(d, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	return time.ParseDuration(s)
}
