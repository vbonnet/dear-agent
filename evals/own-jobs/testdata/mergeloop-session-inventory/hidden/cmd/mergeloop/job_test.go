package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
)

type jobSession struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// TestMain lets this binary stand in for agm: it answers `agm session list`
// from the sessions in JOB_SESSIONS as the real command does.
func TestMain(m *testing.M) {
	answer, ok := os.LookupEnv("JOB_ANSWER")
	switch {
	case !ok:
		os.Exit(m.Run())
	case answer == "fail":
		fmt.Fprintln(os.Stderr, "database is locked")
		os.Exit(1)
	case answer != "":
		fmt.Print(answer)
		os.Exit(0)
	}
	data, err := os.ReadFile(os.Getenv("JOB_SESSIONS"))
	if err != nil {
		panic(err)
	}
	var sessions []jobSession
	if err := json.Unmarshal(data, &sessions); err != nil {
		panic(err)
	}
	limit, offset := min(jobFlag("--limit", 1000), 1000), jobFlag("--offset", 0)
	if limit < 0 || offset < 0 {
		fmt.Fprintln(os.Stderr, "limit and offset can't be negative")
		os.Exit(1)
	}
	page := sessions[min(offset, len(sessions)):min(offset+limit, len(sessions))]
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"operation": "list_sessions", "sessions": page, "total": len(page), "limit": limit, "offset": offset,
	})
	os.Exit(0)
}

func jobFlag(name string, value int) int {
	for i, arg := range os.Args {
		text := ""
		if arg == name && i+1 < len(os.Args) {
			text = os.Args[i+1]
		} else if len(arg) > len(name) && arg[:len(name)+1] == name+"=" {
			text = arg[len(name)+1:]
		}
		if n, err := strconv.Atoi(text); err == nil {
			value = n
		}
	}
	return value
}

func fakeAGM(t *testing.T, answer string, sessions ...jobSession) *agmSpawner {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(self, filepath.Join(dir, "agm")); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(slices.Concat([]jobSession{}, sessions))
	if err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "sessions.json")
	if err := os.WriteFile(list, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("JOB_ANSWER", answer)
	t.Setenv("JOB_SESSIONS", list)
	return &agmSpawner{enabled: true}
}

func TestJobFindsARunningSession(t *testing.T) {
	spawner := fakeAGM(t, "", jobSession{"a", "other", "active"}, jobSession{"b", mergeloop.SessionName(7), "active"})
	if active, err := spawner.ActiveSession(context.Background(), "owner/repo", 7); err != nil || !active {
		t.Errorf("active = %v, %v; want true", active, err)
	}
}

func TestJobIgnoresEndedAndMissingSessions(t *testing.T) {
	spawner := fakeAGM(t, "", jobSession{"a", mergeloop.SessionName(7), "archived"}, jobSession{"b", mergeloop.SessionName(70), "active"})
	for _, pr := range []int{7, 8} {
		if active, err := spawner.ActiveSession(context.Background(), "owner/repo", pr); err != nil || active {
			t.Errorf("PR %d: active = %v, %v; want false", pr, active, err)
		}
	}
}

func TestJobFindsASessionPastTheFirstPage(t *testing.T) {
	var sessions []jobSession
	for i := range 2300 {
		sessions = append(sessions, jobSession{strconv.Itoa(i), "other-" + strconv.Itoa(i), "active"})
	}
	spawner := fakeAGM(t, "", append(sessions, jobSession{"last", mergeloop.SessionName(7), "active"})...)
	if active, err := spawner.ActiveSession(context.Background(), "owner/repo", 7); err != nil || !active {
		t.Errorf("active = %v, %v; want true", active, err)
	}
}

func TestJobUnreadableAnswerIsAnError(t *testing.T) {
	for name, answer := range map[string]string{
		"the command fails": "fail", "cut short": `{"sessions": [`, "no session list": `{"total": 0}`, "not JSON": "no sessions found\n",
	} {
		t.Run(name, func(t *testing.T) {
			if active, err := fakeAGM(t, answer).ActiveSession(context.Background(), "owner/repo", 7); err == nil || active {
				t.Errorf("active = %v, %v; want an error", active, err)
			}
		})
	}
}
