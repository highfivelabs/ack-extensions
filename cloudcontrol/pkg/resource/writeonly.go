// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"encoding/json"
	"strings"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
)

// keepNestedWriteOnly handles the write-only values inside a property AWS
// does return (a secret in a list of users, a source group's name in a
// security group's rules). The object's value of that property stands only
// while AWS shows everything else it asks for. Otherwise spec keeps what AWS
// returned, so the difference is sent: taking the object's value regardless
// reported a change as made that was never sent.
//
// A create-only property is left as the object's: nothing could be sent for
// it, and a handler that omits or reshapes it must not end the object with a
// terminal error.
//
// changed says the write-only values differ from those last sent: AWS's value
// is then kept in spec, so that the object's is sent.
//
// spec is the observed spec being built, desired the object's, props what
// GetResource returned.
func (m *manager) keepNestedWriteOnly(spec, desired, props map[string]any, changed bool) {
	nested := map[string][][]string{}
	for _, ptr := range m.s.WriteOnlyProperties {
		parts := strings.Split(strings.TrimPrefix(ptr, "/properties/"), "/")
		if len(parts) > 1 {
			nested[parts[0]] = append(nested[parts[0]], parts[1:])
		}
	}
	if len(nested) == 0 {
		return
	}
	names, _ := cfn.Names(m.s.Properties)
	model := m.s.ToCFN(m.s.Root(), cfn.Normalise(withoutReferences(m.t, desired))).(map[string]any)
	for name, paths := range nested {
		f := names.ToField[name]
		v, ok := desired[f]
		if !ok || m.s.Sets().WriteOnly.Has(cfn.Pointer(name)) {
			continue
		}
		if m.s.Sets().CreateOnly.Has(cfn.Pointer(name)) {
			spec[f] = v
			continue
		}
		if changed {
			continue
		}
		// A copy, so that stripping it leaves the model's and spec's alone.
		var rest any
		b, err := json.Marshal(model[name])
		if err != nil || json.Unmarshal(b, &rest) != nil {
			continue
		}
		for _, p := range paths {
			strip(rest, p)
		}
		if empty(rest) || m.s.Satisfies(m.s.ComparedProperty(name), rest, props[name]) {
			spec[f] = v
		}
	}
}

// withoutNestedWriteOnly is a top-level property's value (CloudFormation-cased)
// less the write-only values inside it. v is left as it is.
func withoutNestedWriteOnly(s *cfn.Schema, name string, v any) any {
	var paths [][]string
	for ptr := range s.Sets().WriteOnly {
		parts := strings.Split(strings.TrimPrefix(ptr, "/properties/"), "/")
		if len(parts) > 1 && parts[0] == name {
			paths = append(paths, parts[1:])
		}
	}
	if len(paths) == 0 || v == nil {
		return v
	}
	var out any
	b, err := json.Marshal(v)
	if err != nil || json.Unmarshal(b, &out) != nil {
		return nil
	}
	for _, p := range paths {
		strip(out, p)
	}
	return out
}

// strip removes the value at a schema path ("*" is every element).
func strip(v any, path []string) {
	switch t := v.(type) {
	case map[string]any:
		if len(path) == 1 {
			delete(t, path[0])
			return
		}
		strip(t[path[0]], path[1:])
	case []any:
		if path[0] == "*" && len(path) > 1 {
			for _, e := range t {
				strip(e, path[1:])
			}
		}
	}
}

// empty reports a value that asks AWS for nothing.
func empty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case map[string]any:
		for _, e := range t {
			if !empty(e) {
				return false
			}
		}
		return true
	case []any:
		for _, e := range t {
			if !empty(e) {
				return false
			}
		}
		return true
	}
	return false
}
