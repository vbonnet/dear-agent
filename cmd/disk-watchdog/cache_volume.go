package main

import (
	"fmt"
	"os"
)

// spaceSample reports net movement on the volume during one root's trim.
// Concurrent allocations can make the signed change negative. Deleting
// links or clones need not increase available space at all.
type spaceSample struct {
	Before int64 `json:"available_before_bytes"`
	After  int64 `json:"available_after_bytes"`
	Delta  int64 `json:"delta_bytes"`
}

type volumeReceipt struct {
	*spaceSample
	Error string `json:"error,omitempty"`
}

func observedMovement(before, after int64) volumeReceipt {
	return volumeReceipt{spaceSample: &spaceSample{Before: before, After: after, Delta: after - before}}
}

// A measurement failure cannot change which caches may be trimmed. Keep
// the attempt's error visible separately from the admission brake decision.
func reportCacheTrim(m cacheMeasurement, g canonicalCacheConfig, res *canonicalCacheTrimResult) volumeReceipt {
	file, err := os.Open(m.root)
	var before int64
	if err == nil {
		defer file.Close()
		before, err = availableBytes(file)
	}
	priorErrors := len(res.Errors)
	res.BytesReclaimed += trimCacheShards(m, g, res)
	if len(m.errs) > 0 || len(res.Errors) > priorErrors {
		return volumeReceipt{Error: "incomplete trim"}
	}
	if err != nil {
		return unavailableVolume(err)
	}
	after, err := availableBytes(file)
	if err != nil {
		return unavailableVolume(err)
	}
	return observedMovement(before, after)
}

func unavailableVolume(err error) volumeReceipt {
	return volumeReceipt{Error: fmt.Sprintf("volume measurement failed: %v", err)}
}
