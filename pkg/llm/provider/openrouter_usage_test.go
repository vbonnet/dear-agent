package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/costtrack"
)

// The same raw Google ID is used on Pi and OpenRouter at different rates.
// Exercise both the returned estimate and the durable event, entirely offline.
func TestOpenRouterGeminiUsageUsesVendorRate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1000000,"completion_tokens":1000000,"total_tokens":2000000}}`)
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "cost.jsonl")
	sink, err := costtrack.NewFileSink(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	defer sink.Close(ctx)
	p := &OpenRouterProvider{
		client:   &http.Client{Transport: &rewriteTransport{base: http.DefaultTransport, baseURL: server.URL}},
		costSink: sink,
	}
	resp, err := p.Generate(ctx, &GenerateRequest{Model: "google/gemini-3.8-flash", Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	event, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var logged costtrack.CostInfo
	if err := json.Unmarshal(event, &logged); err != nil {
		t.Fatal(err)
	}
	if math.Abs(resp.Usage.CostUSD-4.95) > 1e-9 || logged.Cost.Total != resp.Usage.CostUSD {
		t.Errorf("usage $%f, recorded $%f, want $4.95 for both", resp.Usage.CostUSD, logged.Cost.Total)
	}
}
