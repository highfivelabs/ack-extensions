// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestExclusionReasons(t *testing.T) {
	cfn := map[string]*cfnResource{
		"a/Gone":   {TypeName: "AWS::A::Gone"},
		"a/Later":  {TypeName: "AWS::A::Later"},
		"a/Served": {TypeName: "AWS::A::Served"},
		"a/Open":   {TypeName: "AWS::A::Open"},
	}
	served := func(k string) bool { return k == "a/Served" }
	parse := func(doc string) (gapReasons, error) {
		t.Helper()
		var x exclusions
		if err := yaml.UnmarshalStrict([]byte(doc), &x); err != nil {
			t.Fatal(err)
		}
		return x.reasons(cfn, served)
	}

	got, err := parse(`{noKind: [{why: "shut; gone", types: ["AWS::A::Gone"]}], types: {"AWS::A::Later": waits}}`)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"a/Gone": "no kind: shut, gone", "a/Later": "not yet: waits", "a/Open": "", "a/Served": ""} {
		if n := got.note(k); n != want {
			t.Errorf("note(%s) = %q, want %q", k, n, want)
		}
	}

	for doc, want := range map[string]string{
		`{noKind: [{why: x, types: ["AWS::A::Served"]}]}`:                                  "has a kind",
		`{types: {"AWS::A::Served": x}}`:                                                   "has a kind",
		`{types: {"AWS::A::Nope": x}}`:                                                     "no CloudFormation resource",
		`{types: {"AWS::A::Gone": " "}}`:                                                   "needs a reason",
		`{noKind: [{why: x}]}`:                                                             "names no types",
		`{noKind: [{why: x, types: ["AWS::A::Gone"]}], types: {"AWS::A::Gone": y}}`:        "listed twice",
		`{noKind: [{why: x, types: ["AWS::A::Gone"]}, {why: y, types: ["AWS::A::Gone"]}]}`: "listed twice",
	} {
		if _, err := parse(doc); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", doc, err, want)
		}
	}
}
