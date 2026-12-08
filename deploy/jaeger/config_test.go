package jaeger

import (
	"bytes"
	"os"
	"testing"
)

// TestConfigEmbedsTheManagedFile guards the single source of truth behind
// JAEGER-CFG-05: the bytes otel-local falls back to must be exactly the file
// dear-deploy stages for the launch agent.
func TestConfigEmbedsTheManagedFile(t *testing.T) {
	onDisk, err := os.ReadFile("config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(Config) == 0 {
		t.Fatal("embedded collector config is empty")
	}
	if !bytes.Equal(Config, onDisk) {
		t.Fatal("embedded collector config differs from deploy/jaeger/config.yaml")
	}
}
