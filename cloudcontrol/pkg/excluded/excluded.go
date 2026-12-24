// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Package excluded reads cloudcontrol/excluded.yaml: why a CloudFormation
// type that neither ACK nor this repository serves has no kind.
package excluded

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sigs.k8s.io/yaml"
)

// Reasons is each type's reason, by CloudFormation type name.
type Reasons struct {
	// NoKind is the types that cannot be a kind of their own.
	NoKind map[string]string
	// NotYet is the ones that could be, with what they wait on.
	NotYet map[string]string
}

// Load reads <root>/cloudcontrol/excluded.yaml.
func Load(root string) (Reasons, error) {
	b, err := os.ReadFile(filepath.Join(root, "cloudcontrol", "excluded.yaml"))
	if err != nil {
		return Reasons{}, err
	}
	return Parse(b)
}

// Parse reads the file's text. It refuses an unknown field, an entry
// without a reason or types, and a type listed twice.
func Parse(b []byte) (Reasons, error) {
	r := Reasons{NoKind: map[string]string{}, NotYet: map[string]string{}}
	var f struct {
		NoKind []struct {
			Why   string   `json:"why"`
			Types []string `json:"types"`
		} `json:"noKind"`
		Types map[string]string `json:"types"`
	}
	if err := yaml.UnmarshalStrict(b, &f); err != nil {
		return r, fmt.Errorf("excluded.yaml: %w", err)
	}
	add := func(to map[string]string, typ, why string) error {
		if why = strings.TrimSpace(why); why == "" {
			return fmt.Errorf("excluded.yaml: %s needs a reason", typ)
		}
		if r.Why(typ) != "" {
			return fmt.Errorf("excluded.yaml: %s is listed twice", typ)
		}
		to[typ] = why
		return nil
	}
	for _, g := range f.NoKind {
		if len(g.Types) == 0 {
			return r, fmt.Errorf("excluded.yaml: noKind %q names no types", g.Why)
		}
		for _, typ := range g.Types {
			if err := add(r.NoKind, typ, g.Why); err != nil {
				return r, err
			}
		}
	}
	for typ, why := range f.Types {
		if err := add(r.NotYet, typ, why); err != nil {
			return r, err
		}
	}
	return r, nil
}

// Why is the type's reason from either list, or "".
func (r Reasons) Why(typ string) string {
	if why := r.NoKind[typ]; why != "" {
		return why
	}
	return r.NotYet[typ]
}

// Check refuses an entry for a type that does not exist, or that has a kind.
func (r Reasons) Check(exists, served func(typ string) bool) error {
	for _, l := range []map[string]string{r.NoKind, r.NotYet} {
		for typ := range l {
			switch {
			case !exists(typ):
				return fmt.Errorf("excluded.yaml: no CloudFormation resource %s", typ)
			case served(typ):
				return fmt.Errorf("excluded.yaml: %s has a kind; remove its line", typ)
			}
		}
	}
	return nil
}
