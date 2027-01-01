package router

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/config"
	"github.com/vbonnet/dear-agent/pkg/llm/provider"
)

// Each shipped role has to answer from its first tier whose vendor is
// available. Google is missing from every case because the provider factory
// can't build a Gemini provider yet.
func TestRouter_ShippedRolesOutliveAVendor(t *testing.T) {
	cfg, err := ParseConfig(config.RolesYAML())
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	for _, available := range [][]string{{"anthropic", "openai"}, {"anthropic"}, {"openai"}} {
		t.Run(strings.Join(available, " and "), func(t *testing.T) {
			r, err := New(Options{
				Config: cfg,
				Factory: func(family, _ string) (provider.Provider, error) {
					if !slices.Contains(available, family) {
						return nil, fmt.Errorf("%s is not available", family)
					}
					return &fakeProvider{name: family}, nil
				},
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			for role, spec := range cfg.Roles {
				resp, err := r.Generate(context.Background(), role, &provider.GenerateRequest{Prompt: "hi"})
				if err != nil {
					t.Errorf("%s: %v", role, err)
					continue
				}
				want := firstFrom(t, spec.Candidates(), available)
				if resp.Model != want || resp.Metadata["router_role"] != role {
					t.Errorf("%s answered from %s as %v, want %s", role, resp.Model, resp.Metadata["router_role"], want)
				}
			}
		})
	}
}

func firstFrom(t *testing.T, models, families []string) string {
	t.Helper()
	for _, model := range models {
		family, _, err := provider.NewResolver().Resolve(model)
		if err != nil {
			t.Fatalf("resolve %s: %v", model, err)
		}
		if slices.Contains(families, family) {
			return model
		}
	}
	t.Errorf("none of %v is from %v", models, families)
	return ""
}
