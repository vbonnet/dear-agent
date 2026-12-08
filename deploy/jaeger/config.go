// Package jaeger exposes the managed local Jaeger collector configuration so
// that every collector start path runs the same loopback-pinned bytes.
//
// deploy/manifest.yaml stages config.yaml for the launch agent; otel-local
// embeds it from here as the fallback for a foreground collector when no
// staged copy exists (JAEGER-CFG-05). One file is the source of truth for both.
package jaeger

import _ "embed" // embeds config.yaml

// Config is the verbatim content of deploy/jaeger/config.yaml.
//
//go:embed config.yaml
var Config []byte
