// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cfn_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
)

// Each form the schemas use, with a value AWS makes of the declared one and
// one it does not.
func TestTransforms(t *testing.T) {
	const kms = `$join(["arn:(aws)[-]{0,1}[a-z]{0,2}:kms:[a-z0-9-]+:[0-9]{12}[:]{1}key\/", P])`
	for _, c := range []struct {
		expr, declared, made, other string
	}{
		{`$lowercase(P)`, "MyCluster", "mycluster", "yourcluster"},
		{`$uppercase(P)`, "simple", "SIMPLE", "LDAP"},
		{`$lowercase(P) $OR P`, "A@Example.com", "a@example.com", "b@example.com"},
		{`$split(P, "odb-network/")[-1] $OR P`, "arn:aws:odb:us-east-1:1:odb-network/n-1", "n-1", "n-2"},
		{`$split(P, "/")[-1]`, "a/b/c", "c", "b"},
		{`$substringAfter(P, "/")`, "arn:x/y/z", "y/z", "z"},
		{`$lowercase($substringAfter(P, "/"))`, "arn:x/VGW-1", "vgw-1", "VGW-1"},
		{`$replace(P, /\s+$/, '')`, "pem\n", "pem", "pe"},
		{kms, "k-1", "arn:aws:kms:us-east-1:111111111111:key/k-1", "arn:aws:kms:us-east-1:111111111111:key/k-10"},
		{kms, "k.1", "arn:aws:kms:us-east-1:111111111111:key/k.1", "arn:aws:kms:us-east-1:111111111111:key/kx1"},
		{`$join(["^", P, ":[0-9]*$"])`, "arn:v", "arn:v:12", "arn:w:12"},
	} {
		t.Run(c.expr, func(t *testing.T) {
			expr, _ := json.Marshal(c.expr)
			s, err := cfn.Parse([]byte(fmt.Sprintf(`{"typeName": "AWS::Test::Thing",
			  "definitions": {"Item": {"type": "object", "properties": {"P": {"type": "string"}}}},
			  "properties": {"P": {"type": "string"}, "Q": {"type": "string"},
			    "Items": {"type": "array", "items": {"$ref": "#/definitions/Item"}}},
			  "propertyTransform": {"/properties/P": %[1]s, "/properties/Items/*/P": %[1]s}}`, expr)))
			if err != nil {
				t.Fatal(err)
			}
			if u := s.UnreadTransforms(); len(u) != 0 {
				t.Fatalf("not read: %v", u)
			}
			is := func(name string, desired, observed any) bool {
				return s.Satisfies(s.Properties[name], desired, observed)
			}
			items := func(v string) []any { return []any{map[string]any{"P": v}} }
			if !is("P", c.declared, c.made) || !is("Items", items(c.declared), items(c.made)) {
				t.Errorf("%q is not taken for %q", c.made, c.declared)
			}
			if !is("P", c.declared, c.declared) {
				t.Error("the declared value itself is drift")
			}
			if is("P", c.declared, c.other) || is("Items", items(c.declared), items(c.other)) {
				t.Errorf("%q is taken for %q", c.other, c.declared)
			}
			if is("Q", c.declared, c.made) {
				t.Error("a property without the transform has it")
			}
		})
	}
}

// A form not read is listed, and changes nothing.
func TestUnreadTransforms(t *testing.T) {
	for _, expr := range []string{
		`".*"`, `P=[] ? null : P`, `$lowercase(Q)`, `$join(["a", "b"])`, `$join([P, Q])`, `$join(["(", P])`,
		`$lowercase(P) $OR $number(P)`,
	} {
		e, _ := json.Marshal(expr)
		s, err := cfn.Parse([]byte(fmt.Sprintf(`{"typeName": "AWS::Test::Thing",
		  "properties": {"P": {"type": "string"}, "Q": {"type": "string"}}, "propertyTransform": {"/properties/P": %s}}`, e)))
		if err != nil {
			t.Fatal(err)
		}
		if u := s.UnreadTransforms(); len(u) != 1 {
			t.Errorf("%s: read, want listed as not read", expr)
		}
		if s.Satisfies(s.Properties["P"], "A", "a") {
			t.Errorf("%s: a and A are the same", expr)
		}
	}
}
