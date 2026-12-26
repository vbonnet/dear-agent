package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	for _, query := range []string{"", "?state=", "?state=running&limit=5"} {
		if status, body := getWorkflows(t, query); status != http.StatusOK {
			t.Errorf("%s: status = %d, body = %v; want 200", query, status, body)
		}
	}
}
