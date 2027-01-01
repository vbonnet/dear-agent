package workflow

import (
	"strings"
	"testing"
)

func TestRepeatedNodeHistory(t *testing.T) {
	for _, body := range []string{
		"parallel: true, concurrency: 2",
		"until: Outputs.a == never",
	} {
		s := openTestState(t)
		r := NewRunner(nil)
		r.UseSQLiteState(s)
		w, err := LoadBytes([]byte("name: w\nnodes: [{id: l, kind: loop, loop: {max_iters: 3, " + body + ", nodes: [{id: a, kind: bash, bash: {cmd: echo}}]}}]"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.Run(t.Context(), w, nil)
		if w.Nodes[0].Loop.Parallel {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "max_iters") {
			t.Fatalf("expected the loop to reach its iteration limit, got %v", err)
		}
		checkAttempts(t, s, 3)
	}
}

func TestResumeAfterFailedAttempt(t *testing.T) {
	s := openTestState(t)
	r := NewRunner(nil)
	r.UseSQLiteState(s)
	w, err := LoadBytes([]byte("name: w\nnodes: [{id: a, kind: bash, bash: {cmd: 'exit 1'}}]"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Run(t.Context(), w, nil); err == nil {
		t.Fatal("expected failure")
	}
	w.Nodes[0].Bash.Cmd = "echo"
	if _, err = r.Resume(t.Context(), w, s); err != nil {
		t.Error(err)
	}
	checkAttempts(t, s, 2)
}

func checkAttempts(t *testing.T, s *SQLiteState, want int) {
	t.Helper()
	rows, err := s.DB().QueryContext(t.Context(), `
		SELECT attempt_no, attempts FROM node_attempts JOIN nodes USING(run_id, node_id)
		WHERE run_id = ? AND node_id = 'a' ORDER BY attempt_no`, s.RunID())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var number, total int
		if err := rows.Scan(&number, &total); err != nil {
			t.Fatal(err)
		}
		count++
		if number != count || total != want {
			t.Fatalf("attempt %d of %d, want %d of %d", number, total, count, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Errorf("got %d attempts, want %d", count, want)
	}
}
