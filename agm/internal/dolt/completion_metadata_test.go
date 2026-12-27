package dolt

import (
	"encoding/json"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

func TestUnreadableWorkerResultDoesNotHideTheSession(t *testing.T) {
	for _, raw := range []string{`{"worker_result":"text"}`, `{"worker_result":{"submitted_at":7}}`} {
		var got manifest.Manifest
		if err := unmarshalSessionMetadata(&got, []byte(raw)); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got.WorkerResult != nil {
			t.Fatalf("%s decoded to %+v", raw, got.WorkerResult)
		}
	}
	data, err := json.Marshal(buildSessionMetadata(&manifest.Manifest{}))
	if err != nil || string(data) != "{}" {
		t.Fatalf("empty manifest metadata = %s, %v", data, err)
	}
}
