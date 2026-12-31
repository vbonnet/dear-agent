// Command release-build compiles the programs that a dear-agent release ships,
// once for each platform, into one directory.
//
// Usage:
//
//	release-build -version 1.2.3 [-out dist]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const module = "github.com/vbonnet/dear-agent"

// commands are the packages a release ships. Each program is named after its
// directory, the way `go install` names it, so a download can't carry one
// program under another's name.
var commands = []string{
	"agm/cmd/agm",
	"agm/cmd/agm-mcp-server",
	"agm/cmd/agm-reaper",
	"cmd/pr-blockers",
	"cmd/safe-merge",
	"cmd/workflow-list",
	"cmd/workflow-logs",
	"cmd/workflow-run",
	"engram/cmd/engram",
	"tools/benchmark-query",
	"wayfinder/cmd/wayfinder",
}

type platform struct{ goos, goarch string }

var platforms = []platform{
	{"linux", "amd64"},
	{"linux", "arm64"},
	{"darwin", "amd64"},
	{"darwin", "arm64"},
}

type stamp struct{ version, commit, date string }

// stampVariables hold what a program says about its own build. Most programs read
// pkg/version, while engram and wayfinder keep variables of their own.
var stampVariables = []struct{ version, commit, date, builtBy string }{
	{"pkg/version.Version", "pkg/version.GitCommit", "pkg/version.BuildDate", "pkg/version.BuiltBy"},
	{"engram/cmd/engram/cmd.version", "engram/cmd/engram/cmd.commit", "engram/cmd/engram/cmd.date", "engram/cmd/engram/cmd.builtBy"},
	{"wayfinder/cmd/wayfinder/cmd.Version", "wayfinder/cmd/wayfinder/cmd.GitCommit", "wayfinder/cmd/wayfinder/cmd.BuildDate", "wayfinder/cmd/wayfinder/cmd.BuiltBy"},
}

// ldflags sets every stamp variable. The linker ignores one that the program it
// is linking doesn't have, so all programs can share the same flags.
func (s stamp) ldflags() string {
	flags := []string{"-s", "-w"}
	set := func(name, value string) { flags = append(flags, "-X", module+"/"+name+"="+value) }
	for _, v := range stampVariables {
		set(v.version, s.version)
		set(v.commit, s.commit)
		set(v.date, s.date)
		set(v.builtBy, "github-actions")
	}
	return strings.Join(flags, " ")
}

func outputName(pkg string, p platform) string {
	return path.Base(pkg) + "-" + p.goos + "-" + p.goarch
}

// build compiles every package for every platform from the module at root, and
// stops at the first failure, so a release is never missing a program quietly.
func build(ctx context.Context, root, out string, pkgs []string, targets []platform, s stamp, log io.Writer) error {
	out, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	for _, p := range targets {
		for _, pkg := range pkgs {
			name := outputName(pkg, p)
			dest := filepath.Join(out, name)
			// Given a directory, go build would write the program inside it.
			if info, err := os.Stat(dest); err == nil && info.IsDir() {
				return fmt.Errorf("build %s: a directory is in its place", name)
			}
			fmt.Fprintln(log, "Building", name)
			cmd := exec.CommandContext(ctx, "go", "build", "-ldflags", s.ldflags(), "-o", dest, "./"+pkg)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "GOOS="+p.goos, "GOARCH="+p.goarch)
			cmd.Stdout, cmd.Stderr = log, log
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("build %s: %w", name, err)
			}
		}
	}
	return nil
}

func run(ctx context.Context, args []string, log io.Writer) error {
	fs := flag.NewFlagSet("release-build", flag.ContinueOnError)
	fs.SetOutput(log)
	version := fs.String("version", "", "version to stamp into the programs, such as 1.2.3 (required)")
	out := fs.String("out", "dist", "directory for the programs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	value := strings.TrimSpace(*version)
	if value == "" {
		return errors.New("-version is required")
	}
	if strings.ContainsFunc(value, unicode.IsSpace) {
		return errors.New("-version must be a single word")
	}
	commit, err := exec.CommandContext(ctx, "git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("read the commit to stamp: %w", err)
	}
	return build(ctx, ".", *out, commands, platforms, stamp{
		version: value,
		commit:  strings.TrimSpace(string(commit)),
		date:    time.Now().UTC().Format(time.RFC3339),
	}, log)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "release-build:", err)
		os.Exit(1)
	}
}
