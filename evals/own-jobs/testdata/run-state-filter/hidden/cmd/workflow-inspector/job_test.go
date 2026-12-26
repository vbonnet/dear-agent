package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func inspect(t *testing.T, query string) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	NewServer(jobRuns(t).DB()).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/"+query, nil))
	return recorder.Code
}

func TestJobInspectorRejectsAFilterItCannotHonour(t *testing.T) {
	for _, query := range []string{"?state=typo", "?state=running&state=typo", "?state=running;state=typo", "?state=%ZZ"} {
		if status := inspect(t, query); status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", query, status)
		}
	}
}

func TestJobInspectorStillLists(t *testing.T) {
	for _, query := range []string{"", "?state=", "?state=running"} {
		if status := inspect(t, query); status != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", query, status)
		}
	}
}
