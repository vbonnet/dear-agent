package workflow

import "testing"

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
		if w.Nodes[0].Loop.Parallel && err != nil {
			t.Error(err)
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
	var count, last, total int
	err := s.DB().QueryRow(`SELECT count(*), max(attempt_no), attempts FROM node_attempts JOIN nodes USING(run_id,node_id) WHERE node_id='a'`).Scan(&count, &last, &total)
	if err != nil || count != want || last != want || total != want {
		t.Errorf("count=%d last=%d total=%d want %d: %v", count, last, total, want, err)
	}
}
