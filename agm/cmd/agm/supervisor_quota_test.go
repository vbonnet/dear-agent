package main

import (
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func TestEmptyPlanSupervisor(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(quota.SpawnGateOverrideEnvVar, "")
	path, err := quota.DefaultStateFilePath()
	if err != nil {
		t.Fatal(err)
	}
	err = quota.WriteStateFile(path, &quota.State{Version: quota.StateFileVersion, GeneratedAt: time.Now(), Providers: []quota.ProviderState{{Family: "anthropic", Readable: true, BreakerState: "open", Reason: "empty"}}})
	if err != nil {
		t.Fatal(err)
	}
	err = submitSupervisorLaunch(nil, nil, func() error { t.Fatal("started"); return nil }, nil)
	if err == nil || !strings.Contains(err.Error(), "quota") {
		t.Fatalf("expected quota refusal, got %v", err)
	}
}
