// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package excluded

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestParse(t *testing.T) {
	r, err := Parse([]byte(`{noKind: [{why: gone, types: ["AWS::A::Gone"]}], types: {"AWS::A::Later": waits}}`))
	if err != nil {
		t.Fatal(err)
	}
	for typ, want := range map[string]string{"AWS::A::Gone": "gone", "AWS::A::Later": "waits", "AWS::A::Open": ""} {
		if got := r.Why(typ); got != want {
			t.Errorf("Why(%s) = %q, want %q", typ, got, want)
		}
	}
	for doc, want := range map[string]string{
		`{types: {"AWS::A::Gone": " "}}`: "needs a reason",
		`{noKind: [{why: x}]}`:           "names no types",
		`{noKinds: []}`:                  "unknown field",
		`{noKind: [{why: x, types: ["AWS::A::Gone"]}], types: {"AWS::A::Gone": y}}`:        "listed twice",
		`{noKind: [{why: x, types: ["AWS::A::Gone"]}, {why: y, types: ["AWS::A::Gone"]}]}`: "listed twice",
	} {
		if _, err := Parse([]byte(doc)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", doc, err, want)
		}
	}
}

func TestCheck(t *testing.T) {
	r := Reasons{NoKind: map[string]string{"AWS::A::Gone": "x"}, NotYet: map[string]string{"AWS::A::Later": "y"}}
	yes, no := func(string) bool { return true }, func(string) bool { return false }
	only := func(want string) func(string) bool { return func(typ string) bool { return typ == want } }
	if err := r.Check(yes, no); err != nil {
		t.Error(err)
	}
	if err := r.Check(only("AWS::A::Gone"), no); err == nil || !strings.Contains(err.Error(), "no CloudFormation resource AWS::A::Later") {
		t.Errorf("unknown type: %v", err)
	}
	if err := r.Check(yes, only("AWS::A::Gone")); err == nil || !strings.Contains(err.Error(), "AWS::A::Gone has a kind") {
		t.Errorf("served type: %v", err)
	}
}

// TestCommitted holds the committed file to the committed survey of every
// type (readiness.csv) and to the types this module serves (types.yaml), so
// a pull request that adds a kind also removes the type's reason.
func TestCommitted(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	r, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(root, "cloudcontrol", "readiness.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[h] = i
	}
	exists, served := map[string]bool{}, map[string]bool{}
	for _, row := range rows[1:] {
		typ := row[col["type"]]
		exists[typ] = true
		served[typ] = row[col["ack_kinds"]]+row[col["ours_kinds"]] != ""
	}
	b, err := os.ReadFile(filepath.Join(root, "cloudcontrol", "types.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var types struct {
		Types []struct {
			TypeName string `json:"typeName"`
		} `json:"types"`
	}
	if err := yaml.Unmarshal(b, &types); err != nil {
		t.Fatal(err)
	}
	for _, x := range types.Types {
		served[x.TypeName] = true
	}
	if err := r.Check(func(typ string) bool { return exists[typ] }, func(typ string) bool { return served[typ] }); err != nil {
		t.Error(err)
	}
}
