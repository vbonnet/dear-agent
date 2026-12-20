package main

import (
	"strings"
	"testing"
)

// The payload shape `agm session list --all --output json` prints today
// (agm/internal/ops.ListSessionsResult).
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

func TestActiveSessionFromListReadsAGMEnvelope(t *testing.T) {
	active, err := activeSessionFromList([]byte(agmListEnvelope), "mergeloop/pr-7")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !active {
		t.Fatal("existing active worker not detected from the real agm envelope")
	}

	active, err = activeSessionFromList([]byte(agmListEnvelope), "mergeloop/pr-8")
	if err != nil || active {
		t.Fatalf("archived session: active=%v err=%v, want false, nil", active, err)
	}

	active, err = activeSessionFromList([]byte(agmListEnvelope), "mergeloop/pr-9")
	if err != nil || active {
		t.Fatalf("absent session: active=%v err=%v, want false, nil", active, err)
	}
}

func TestActiveSessionFromListEmptyInventory(t *testing.T) {
	active, err := activeSessionFromList([]byte(`{"sessions": [], "total": 0}`), "mergeloop/pr-1")
	if err != nil || active {
		t.Fatalf("empty inventory: active=%v err=%v, want false, nil", active, err)
	}
}

func TestActiveSessionFromListRejectsUnknownInventory(t *testing.T) {
	cases := map[string]string{
		"bare array (old assumed shape)": `[{"name": "mergeloop/pr-7", "status": "active"}]`,
		"malformed":                      `{"sessions": [`,
		"no sessions field":              `{"total": 0}`,
		"partial page":                   `{"sessions": [{"name": "x", "status": "active"}], "total": 2}`,
		"empty output":                   ``,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			active, err := activeSessionFromList([]byte(payload), "mergeloop/pr-7")
			if err == nil {
				t.Fatalf("want an error for an unknown inventory, got active=%v", active)
			}
			if active {
				t.Fatal("unknown inventory must not report an active session")
			}
			if !strings.Contains(err.Error(), "agm session list") {
				t.Errorf("error %q should name the agm session list", err)
			}
		})
	}
}
