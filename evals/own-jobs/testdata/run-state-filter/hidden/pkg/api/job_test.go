package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/api"
	"github.com/vbonnet/dear-agent/pkg/audit"
)

func getWorkflows(t *testing.T, query string) (int, map[string]any) {
	t.Helper()
	server := api.New(api.Server{
		RunsDB: jobRuns(t).DB(), AuditStore: audit.NewMemoryStore(), Identifier: api.AnonymousIdentifier("alice"), Version: "test",
	})
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/workflows"+query, nil))
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v: %s", query, err, recorder.Body)
	}
	return recorder.Code, body
}

func TestJobAPIRejectsUnknownState(t *testing.T) {
	if status, body := getWorkflows(t, "?state=typo"); status != http.StatusBadRequest || body["code"] != "invalid_state" {
		t.Errorf("status = %d, body = %v; want 400 and invalid_state", status, body)
	}
}

func TestJobAPIRejectsAFilterItCannotHonour(t *testing.T) {
	for _, query := range []string{"?state=running&state=typo", "?state=typo&state=running", "?state=running;state=typo", "?state=%ZZ"} {
		if status, body := getWorkflows(t, query); status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, body = %v; want 400", query, status, body)
		}
	}
}

func TestJobAPIStillLists(t *testing.T) {
	for query, want := range map[string][]string{
		"": {"run-a", "run-b"}, "?state=": {"run-a", "run-b"}, "?state=running&limit=5": {"run-a"},
	} {
		status, body := getWorkflows(t, query)
		var ids []string
		runs, _ := body["runs"].([]any)
		for _, run := range runs {
			fields, _ := run.(map[string]any)
			id, _ := fields["run_id"].(string)
			ids = append(ids, id)
		}
		slices.Sort(ids)
		if status != http.StatusOK || !slices.Equal(ids, want) {
			t.Errorf("%s: status = %d, runs = %v; want 200 and %v", query, status, ids, want)
		}
	}
}
