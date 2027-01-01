package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func inspect(t *testing.T, query string) (status int, page string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	NewServer(jobRuns(t).DB()).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/"+query, nil))
	return recorder.Code, recorder.Body.String()
}

func TestJobInspectorRejectsAFilterItCannotHonour(t *testing.T) {
	for _, query := range []string{"?state=typo", "?state=running&state=typo", "?state=running;state=typo", "?state=%ZZ"} {
		if status, _ := inspect(t, query); status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", query, status)
		}
	}
}

func TestJobInspectorStillLists(t *testing.T) {
	for query, failedToo := range map[string]bool{"": true, "?state=": true, "?state=running": false} {
		status, page := inspect(t, query)
		if status != http.StatusOK || !strings.Contains(page, "run-a") || strings.Contains(page, "run-b") != failedToo {
			t.Errorf("%s: status = %d, page = %s; want 200 with the running run, and the failed one: %v", query, status, page, failedToo)
		}
	}
}
