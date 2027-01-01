//go:build darwin || linux

package main

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestVolumeObservationKeepsZeroAndNegativeValues(t *testing.T) {
	for _, delta := range []int64{-4096, 0, 4096} {
		res := canonicalCacheTrimResult{VolumeSpace: map[string]volumeReceipt{"cache": observedMovement(4096, 4096+delta)}}
		got := readTrimReceipt(t, res).Volumes["cache"]
		if summary := summarizeCanonicalCacheTrim(res); !strings.Contains(summary, fmt.Sprintf("%+d B", delta)) || strings.Contains(summary, "unavailable") {
			t.Errorf("change %d missing in summary: %s", delta, summary)
		}
		if got.Delta == nil || *got.Delta != delta || got.Error != "" || got.After == nil || *got.After != 4096+delta {
			t.Errorf("change %d: %+v", delta, got)
		}
	}
	if got, err := checkedAvailable(3, 4096); err != nil || got != 12288 {
		t.Fatalf("available block count: %d, %v", got, err)
	}
	for _, tc := range []struct {
		count uint64
		size  int64
	}{{math.MaxUint64, 4096}, {math.MaxInt64, 2}, {1, 0}, {1, -1}} {
		if _, err := checkedAvailable(tc.count, tc.size); err == nil {
			t.Errorf("invalid measurement was published: %+v", tc)
		}
	}
}
