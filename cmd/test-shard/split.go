package main

import (
	"cmp"
	"slices"
	"strings"
)

const modulePrefix = "github.com/vbonnet/dear-agent/"

// defaultSeconds is what a package not in slowPackages costs, compiling and
// linking its test binary included.
const defaultSeconds = 4

// slowPackages holds the packages that took 20 seconds or more in Build & Test
// on 2026-12-29, as the slower of the Linux and macOS medians in seconds.
var slowPackages = map[string]int{
	"agm/test/bdd":           492,
	"engram/cmd/engram/cmd":  396,
	"agm/internal/agent":     198,
	"cmd/ai-review":          128,
	"tests/buildstamp":       125,
	"internal/deploy":        123,
	"agm/cmd/agm":            116,
	"agm/test/e2e":           77,
	"agm/cmd/agm-mcp-server": 59,
	"agm/internal/agents":    54,
	"tools/specaudit":        53,
	"tests/githooks":         52,
	"wayfinder/cmd/wayfinder-session/internal/validator": 46,
	"internal/safegit":           34,
	"engram/cmd/engram":          33,
	"agm/test/bdd/steps":         32,
	"internal/specguard":         28,
	"agm/internal/ops":           27,
	"internal/telemetry":         23,
	"cmd/resolve-review-threads": 21,
}

func seconds(pkg string) int {
	if s, ok := slowPackages[strings.TrimPrefix(pkg, modulePrefix)]; ok {
		return s
	}
	return defaultSeconds
}

// split puts every package in exactly one of n shards. It gives the slowest
// remaining package to the shard with the least work so far, and the last shard
// starts with otherWork seconds. Each shard lists its slowest packages first,
// because `go test` starts them in that order.
func split(packages []string, n, otherWork int) [][]string {
	ordered := slices.Clone(packages)
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	slices.SortStableFunc(ordered, func(a, b string) int {
		return cmp.Compare(seconds(b), seconds(a))
	})

	shards := make([][]string, n)
	load := make([]int, n)
	load[n-1] = otherWork
	for _, pkg := range ordered {
		least := 0
		for i := range load {
			if load[i] < load[least] {
				least = i
			}
		}
		shards[least] = append(shards[least], pkg)
		load[least] += seconds(pkg)
	}
	return shards
}
