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
	// A nil sample omits all counters. A measured zero stays present.
	*spaceSample
	Error string `json:"error,omitempty"`
}

func observedMovement(before, after int64) volumeReceipt {
	return volumeReceipt{spaceSample: &spaceSample{Before: before, After: after, Delta: after - before}}
}

// trimWithVolumeReceipt records volume movement separately from logical removals.
// A measurement failure does not change which caches may be trimmed.
func trimWithVolumeReceipt(m cacheMeasurement, g canonicalCacheConfig, res *canonicalCacheTrimResult) volumeReceipt {
	file, beforeErr := os.Open(m.root)
	var before int64
	if beforeErr == nil {
		defer file.Close()
		before, beforeErr = availableBytes(file)
	}
	res.BytesReclaimed += trimCacheShards(m, g, res)
	for _, shard := range m.shards {
		if _, failed := res.Errors[shard]; failed {
			return volumeReceipt{Error: "incomplete trim"}
		}
	}
	if beforeErr != nil {
		return unavailableVolume(beforeErr)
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
