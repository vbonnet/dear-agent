//go:build !darwin && !linux

package testcontext

import (
	"errors"
	"testing"
)

func TestForwardAuthUnsupportedPlatform(t *testing.T) {
	// Empty paths cannot pass projection validation. An unsupported build
	// must reject inheritance before inspecting either home.
	tc := &TestContext{}
	if err := tc.ForwardAuth("", AuthModeInherit); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("inherit on an unsupported platform returned %v, want ErrUnsupported", err)
	}
	for _, mode := range []AuthMode{AuthModeEnv, AuthModeNone} {
		if err := tc.ForwardAuth("", mode); err != nil {
			t.Errorf("%s on an unsupported platform returned %v", mode, err)
		}
	}
}
