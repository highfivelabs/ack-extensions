// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"testing"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// A property with a write-only value nested in it is the object's only while
// AWS shows everything else the object asks for.
func TestKeepNestedWriteOnly(t *testing.T) {
	s, err := cfn.Parse([]byte(`{
	  "typeName": "AWS::Test::Thing",
	  "properties": {"Rules": {"type": "array", "insertionOrder": false, "items": {
	    "type": "object", "properties": {"Port": {"type": "integer"}, "Secret": {"type": "string"}}}}},
	  "writeOnlyProperties": ["/properties/Rules/*/Secret"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	m := &manager{t: &registry.Type{}, s: s}
	rule := func(port int, secret bool) []any {
		r := map[string]any{"port": int64(port)}
		if secret {
			r["secret"] = "s"
		}
		return []any{r}
	}
	for _, c := range []struct {
		name     string
		observed any
		keep     bool
	}{
		{"AWS shows what the object asks for", []any{map[string]any{"Port": float64(443)}}, true},
		{"AWS shows another value", []any{map[string]any{"Port": float64(80)}}, false},
		{"AWS shows nothing", nil, false},
	} {
		props := map[string]any{}
		if c.observed != nil {
			props["Rules"] = c.observed
		}
		spec := map[string]any{}
		m.keepNestedWriteOnly(spec, map[string]any{"rules": rule(443, true)}, props)
		if _, kept := spec["rules"]; kept != c.keep {
			t.Errorf("%s: kept=%v, want %v", c.name, kept, c.keep)
		}
	}
}
