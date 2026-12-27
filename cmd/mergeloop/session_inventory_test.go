package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The payload shape `agm session list --all --output json` prints today
// (agm/internal/ops.ListSessionsResult). Note total counts only this page.
const agmListEnvelope = `{
  "operation": "list_sessions",
  "sessions": [
    {"id": "a", "name": "mergeloop/pr-7", "status": "active", "attached": false, "harness": "claude-code", "project": "p", "created_at": "", "updated_at": ""},
    {"id": "b", "name": "mergeloop/pr-8", "status": "archived", "attached": false, "harness": "claude-code", "project": "p", "created_at": "", "updated_at": ""}
  ],
  "total": 2,
  "limit": 1000,
  "offset": 0
}`

// pages serves fixed payloads by offset and records the offsets asked for.
type pages struct {
	byOffset map[int]string
	errAt    map[int]error
	asked    []int
}

func (p *pages) page(_ context.Context, offset int) ([]byte, error) {
	p.asked = append(p.asked, offset)
	if err := p.errAt[offset]; err != nil {
		return nil, err
	}
	body, ok := p.byOffset[offset]
	if !ok {
		return []byte(`{"sessions": [], "total": 0}`), nil
	}
	return []byte(body), nil
}

// fullPage builds a page of exactly agmSessionPageSize rows, optionally
// placing one named row at the end.
func fullPage(prefix, lastName, lastStatus string) string {
	rows := make([]string, 0, agmSessionPageSize)
	for i := range agmSessionPageSize - 1 {
		rows = append(rows, fmt.Sprintf(`{"name": "%s-%d", "status": "active"}`, prefix, i))
	}
	rows = append(rows, fmt.Sprintf(`{"name": %q, "status": %q}`, lastName, lastStatus))
	return `{"sessions": [` + strings.Join(rows, ",") + fmt.Sprintf(`], "total": %d}`, agmSessionPageSize)
}

func TestActiveSessionReadsAGMEnvelope(t *testing.T) {
	p := &pages{byOffset: map[int]string{0: agmListEnvelope}}
	for want, expect := range map[string]bool{"mergeloop/pr-7": true, "mergeloop/pr-8": false, "mergeloop/pr-9": false} {
		got, err := activeSessionInInventory(context.Background(), p.page, want)
		if err != nil || got != expect {
			t.Errorf("%s: active=%v err=%v, want %v, nil", want, got, err, expect)
		}
	}
}

// A worker beyond the first full page must still be found (agm's total
// counts only the page, so it cannot reveal truncation).
func TestActiveSessionFollowsFullPages(t *testing.T) {
	p := &pages{byOffset: map[int]string{
		0:                  fullPage("other", "other-last", "active"),
		agmSessionPageSize: `{"sessions": [{"name": "mergeloop/pr-7", "status": "active"}], "total": 1}`,
	}}
	got, err := activeSessionInInventory(context.Background(), p.page, "mergeloop/pr-7")
	if err != nil || !got {
		t.Fatalf("worker on page 2: active=%v err=%v, want true, nil", got, err)
	}
	if len(p.asked) != 2 || p.asked[1] != agmSessionPageSize {
		t.Fatalf("asked offsets %v, want [0 %d]", p.asked, agmSessionPageSize)
	}
}

func TestActiveSessionStopsAtShortPage(t *testing.T) {
	p := &pages{byOffset: map[int]string{0: agmListEnvelope}}
	if _, err := activeSessionInInventory(context.Background(), p.page, "mergeloop/pr-9"); err != nil {
		t.Fatal(err)
	}
	if len(p.asked) != 1 {
		t.Fatalf("asked offsets %v, want one page", p.asked)
	}
}

func TestActiveSessionRejectsUnknownInventory(t *testing.T) {
	cases := map[string]*pages{
		"bare array (old assumed shape)": {byOffset: map[int]string{0: `[{"name": "mergeloop/pr-7", "status": "active"}]`}},
		"malformed":                      {byOffset: map[int]string{0: `{"sessions": [`}},
		"no sessions field":              {byOffset: map[int]string{0: `{"total": 0}`}},
		"empty output":                   {byOffset: map[int]string{0: ``}},
		"command failed":                 {errAt: map[int]error{0: errors.New("exit status 1")}},
		"second page failed": {
			byOffset: map[int]string{0: fullPage("other", "other-last", "active")},
			errAt:    map[int]error{agmSessionPageSize: errors.New("exit status 1")},
		},
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			active, err := activeSessionInInventory(context.Background(), p.page, "mergeloop/pr-7")
			if err == nil || active {
				t.Fatalf("want an error and no active session, got active=%v err=%v", active, err)
			}
			if !strings.Contains(err.Error(), "agm session list") {
				t.Errorf("error %q should name the agm session list", err)
			}
		})
	}
}

func TestActiveSessionBoundsEndlessFullPages(t *testing.T) {
	full := fullPage("other", "other-last", "active")
	endless := func(context.Context, int) ([]byte, error) { return []byte(full), nil }
	if _, err := activeSessionInInventory(context.Background(), endless, "mergeloop/pr-7"); err == nil {
		t.Fatal("want an error once the page bound is hit")
	}
}
