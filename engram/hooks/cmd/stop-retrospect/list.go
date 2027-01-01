package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/stophook"
)

// sessionRecords is where each harness keeps its sessions, under the home
// folder. A file named by sameAs, in the same folder, holds the same session.
var sessionRecords = []struct{ harness, pattern, sameAs string }{
	{"Claude Code", ".claude/projects/*/*.jsonl", ""},
	{"Codex", ".codex/sessions/*/*/*/rollout-*.jsonl", ""},
	{"Codex", ".codex/archived_sessions/rollout-*.jsonl", ""},
	{"Antigravity", ".gemini/antigravity-cli/brain/*/.system_generated/logs/transcript.jsonl", ""},
	{"Antigravity", ".gemini/antigravity-cli/brain/*/.system_generated/logs/transcript_full.jsonl", "transcript.jsonl"},
}

// session is what one session did in the time that the list is about.
type session struct {
	harness string
	path    string
	ended   time.Time
	work    work     // all of it
	open    work     // what came after the last retro
	retros  []string // the oldest first
}

// parseSince reads how far back a list goes. Nothing or less is a mistake: read
// as no list at all, it would leave the command waiting for a hook's input.
func parseSince(value string) (time.Duration, error) {
	since, err := time.ParseDuration(value)
	if err == nil && since <= 0 {
		err = errors.New("must be more than 0")
	}
	return since, err
}

// list reports which sessions did real work since then, with their retros, and
// which left work without one. The hook can only ask an agent that stops. A
// session that was closed or killed, or whose harness has no hook, shows up
// only here.
func list(stdout io.Writer, home string, since time.Time) error {
	sessions, err := sessionsSince(home, since)
	if err != nil {
		return err
	}
	worked, covered := 0, 0
	for _, s := range sessions {
		if err := s.read(since); err != nil {
			fmt.Fprintf(os.Stderr, "[stop-retrospect] %v\n", err)
			continue
		}
		if !s.work.isReal() {
			continue
		}
		worked++
		marks := ""
		if stophook.CodexExec(s.path) || stophook.ClaudeSDK(s.path) {
			marks += "  (a program read the answer)"
		}
		switch {
		case len(s.retros) == 0:
			marks += "  NO RETRO"
		case s.open.isReal():
			marks += fmt.Sprintf("  NO RETRO for the last %d steps", s.open.steps)
		default:
			covered++
		}
		fmt.Fprintf(stdout, "%s  %s  %d of %d steps failed%s  %s\n",
			s.ended.Format("2006-01-02 15:04"), s.harness, s.work.failed, s.work.steps, marks, s.path)
		for _, retro := range s.retros {
			fmt.Fprintf(stdout, "    %s\n", strings.ReplaceAll(retro, "\n", "\n    "))
		}
	}
	_, err = fmt.Fprintf(stdout, "%d of %d sessions with real work ended with a retro.\n", covered, worked)
	return err
}

// sessionsSince finds the records written since then, the oldest first.
func sessionsSince(home string, since time.Time) ([]*session, error) {
	latest := make(map[string]*session)
	for _, records := range sessionRecords {
		paths, err := fs.Glob(os.DirFS(home), records.pattern)
		if err != nil {
			return nil, fmt.Errorf("finding %s sessions: %w", records.harness, err)
		}
		for _, name := range paths {
			path := filepath.Join(home, name)
			info, err := os.Stat(path)
			if err != nil || info.ModTime().Before(since) {
				continue // gone meanwhile, or older
			}
			if stophook.CodexSubagent(path) {
				continue // leaves the retro to its parent, as in the other harnesses
			}
			// Either Antigravity log can stop first. Keep the newer copy,
			// preferring the first pattern when the times match.
			key := path
			if records.sameAs != "" {
				key = filepath.Join(filepath.Dir(path), records.sameAs)
			}
			if prev := latest[key]; prev == nil || info.ModTime().After(prev.ended) {
				latest[key] = &session{harness: records.harness, path: path, ended: info.ModTime()}
			}
		}
	}
	sessions := slices.Collect(maps.Values(latest))
	slices.SortFunc(sessions, func(a, b *session) int {
		return cmp.Or(a.ended.Compare(b.ended), strings.Compare(a.path, b.path))
	})
	return sessions, nil
}

// read fills in what the session did since then. A long session has older work
// and retros too, which an earlier list was about.
func (s *session) read(since time.Time) error {
	all, open := map[string]bool{}, map[string]bool{} // failed, by tool call
	retroMessage := ""
	err := stophook.ReadTranscript(s.path, func(event stophook.Event) {
		switch {
		case !event.Time.IsZero() && event.Time.Before(since):
		case event.ToolCall != "":
			all[event.ToolCall] = all[event.ToolCall] || event.Failed
			open[event.ToolCall] = open[event.ToolCall] || event.Failed
		case event.Message == retroMessage: // a message can come in parts
			s.retros[len(s.retros)-1] += "\n" + event.Text
		case hasRetro(event.Text):
			s.retros = append(s.retros, retroIn(event.Text))
			clear(open)
			retroMessage = event.Message
		}
	})
	s.work, s.open = count(all), count(open)
	return err
}
