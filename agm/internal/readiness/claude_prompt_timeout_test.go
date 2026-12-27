package readiness

import (
	"testing"
	"time"
)

func TestClaudePromptTimeout(t *testing.T) {
	for _, tc := range []struct {
		raw                 string
		prompt, association time.Duration
	}{
		{"", 90, 15},
		{"   ", 90, 15},
		{"invalid", 90, 15},
		{"-5", 90, 15},
		{"0", 90, 15},
		{"1", 5, 5},
		{"5", 5, 5},
		{"30", 30, 30},
		{" 60 ", 60, 60},
		{"120", 120, 120},
		{"300", 300, 120},
		{"600", 600, 120},
		{"99999", 600, 120},
		{"10000000000", 600, 120},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Setenv(ReadyTimeoutEnvVar, tc.raw)
			if got := ClaudePromptTimeout(); got != tc.prompt*time.Second {
				t.Errorf("prompt timeout = %v, want %v", got, tc.prompt*time.Second)
			}
			if got := ReadyTimeout(); got != tc.association*time.Second {
				t.Errorf("association timeout = %v, want %v", got, tc.association*time.Second)
			}
		})
	}
}
