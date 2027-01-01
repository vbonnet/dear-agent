//go:build !darwin && !linux

package main

import (
	"errors"
	"os"
	"testing"
)

func TestUnsupportedVolumeMeasurement(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if _, err := availableBytes(dir); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("expected explicit unsupported-volume error, got %v", err)
	}
}
