// Package reviewpersona is the one registry of review personas and the
// runner that asks a model to review an artifact as one of them.
//
// Whether a review can stop work is a property of the persona that did it,
// never of the model or provider that answered: a NO-GO from a persona whose
// can_block is false is advice, and the same persona keeps the same power on
// every backend. See SPEC.md.
package reviewpersona

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

//go:embed personas.yaml
var personasYAML []byte

// Persona is one reviewer role.
type Persona struct {
	ID       string `yaml:"id"`
	Name     string `yaml:"name"`
	CanBlock bool   `yaml:"can_block"`
	Focus    string `yaml:"focus"`
}

type registryFile struct {
	Version  int       `yaml:"version"`
	Personas []Persona `yaml:"personas"`
}

var personaIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Parse decodes and validates a registry. Unknown keys, duplicate or
// malformed IDs, and personas without a name or focus are errors, so a typo
// in can_block cannot silently leave a persona unable to block.
func Parse(data []byte) (map[string]Persona, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var file registryFile
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("decode review personas: %w", err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("review personas: want exactly one YAML document")
	}
	if file.Version != 1 {
		return nil, fmt.Errorf("review personas: unsupported version %d", file.Version)
	}
	if len(file.Personas) == 0 {
		return nil, errors.New("review personas: registry is empty")
	}
	out := make(map[string]Persona, len(file.Personas))
	for i, p := range file.Personas {
		if !personaIDRe.MatchString(p.ID) {
			return nil, fmt.Errorf("review personas: entry %d has invalid id %q", i, p.ID)
		}
		if _, dup := out[p.ID]; dup {
			return nil, fmt.Errorf("review personas: duplicate id %q", p.ID)
		}
		if strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Focus) == "" {
			return nil, fmt.Errorf("review personas: %q needs a name and a focus", p.ID)
		}
		out[p.ID] = p
	}
	return out, nil
}

var builtin = sync.OnceValues(func() (map[string]Persona, error) {
	return Parse(personasYAML)
})

// Lookup returns the built-in persona with the given ID.
func Lookup(id string) (Persona, error) {
	all, err := builtin()
	if err != nil {
		return Persona{}, err
	}
	p, ok := all[id]
	if !ok {
		return Persona{}, fmt.Errorf("review persona %q is not in the registry", id)
	}
	return p, nil
}

// CanBlock reports whether findings from the persona with this ID may stop
// work. An unknown ID, or a review that names no persona, cannot block.
func CanBlock(id string) bool {
	p, err := Lookup(id)
	return err == nil && p.CanBlock
}
