// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

// TestCountDistinct: a definition shared by two types counts once; an
// embedded child collection never owns; siblings and values count per use.
func TestCountDistinct(t *testing.T) {
	at := func(path, covered string, items []string, anchors ...identAnchor) attrRow {
		return attrRow{a: attr{Path: path, Items: items, Anchors: anchors}, covered: covered}
	}
	par := identAnchor{"AWS::X::Parent", ""}
	chi := identAnchor{"AWS::X::Child", ""}
	cfg := func(base string) identAnchor { return identAnchor{"Config~aaaa", base} }
	sig := func(base string) identAnchor { return identAnchor{"Sig~bbbb", base} }
	tag := func(base string) identAnchor { return identAnchor{"Tag~cccc", base} }
	parent := []attrRow{
		at("Config.A", byOfficial, nil, par, cfg("Config")),
		at("Config.B", byNone, nil, par, cfg("Config")),
		at("Config.C", byNone, nil, par, cfg("Config")),
		at("Config.D", byNone, nil, par, cfg("Config")),
		at("Children[].Name", byNone, []string{"Item~body"}, par, identAnchor{"Item~body", "Children[]"}),
		// a Tag (2 leaves) used twice: a value
		at("Tags[].Key", byNone, []string{"Tag~cccc"}, par, tag("Tags[]")),
		at("Tags[].Value", byNone, []string{"Tag~cccc"}, par, tag("Tags[]")),
	}
	child := []attrRow{
		at("Name", byNone, nil, chi),
		at("Config.A", byNone, nil, chi, cfg("Config")),
		at("Tags[].Key", byNone, []string{"Tag~cccc"}, chi, tag("Tags[]")),
		at("Tags[].Value", byNone, []string{"Tag~cccc"}, chi, tag("Tags[]")),
		// Sig (4 leaves) used for two fields of Child: siblings
		at("Soft.W", byNone, nil, chi, sig("Soft")), at("Soft.X", byNone, nil, chi, sig("Soft")),
		at("Soft.Y", byNone, nil, chi, sig("Soft")), at("Soft.Z", byNone, nil, chi, sig("Soft")),
		at("Hard.W", byNone, nil, chi, sig("Hard")), at("Hard.X", byNone, nil, chi, sig("Hard")),
		at("Hard.Y", byNone, nil, chi, sig("Hard")), at("Hard.Z", byNone, nil, chi, sig("Hard")),
	}
	for i := range parent {
		parent[i].service, parent[i].resource = "x", "Parent"
	}
	for i := range child {
		child[i].service, child[i].resource = "x", "Child"
	}
	m := &model{
		cfn: map[string]*cfnResource{
			"x/Child":  {TypeName: "AWS::X::Child", Service: "x", Name: "Child", Body: "body"},
			"x/Parent": {TypeName: "AWS::X::Parent", Service: "x", Name: "Parent", Body: "other"},
		},
		cfnKeys:  []string{"x/Child", "x/Parent"},
		services: []string{"x"},
	}
	for _, ar := range child {
		m.cfn["x/Child"].Attrs = append(m.cfn["x/Child"].Attrs, ar.a)
	}
	for _, ar := range parent {
		m.cfn["x/Parent"].Attrs = append(m.cfn["x/Parent"].Attrs, ar.a)
	}
	r := &results{attrs: append(append([]attrRow(nil), child...), parent...), svcs: []svcRow{{service: "x"}},
		res: []resRow{{service: "x", resource: "Child"}, {service: "x", resource: "Parent"}}}
	r.svcIndex = map[string]*svcRow{"x": &r.svcs[0]}
	r.resIndex = map[string]*resRow{"x/Child": &r.res[0], "x/Parent": &r.res[1]}
	spans := map[string][2]int{"x/Child": {0, len(child)}, "x/Parent": {len(child), len(child) + len(parent)}}
	r.countDistinct(m, spans)

	n := len(child)
	if got := r.attrs[n+1].a.Ident; got != "AWS::X::Child#Config.B" {
		t.Errorf("shared definition ident = %q", got)
	}
	if got := r.attrs[n+5].a.Ident; got != "AWS::X::Parent.Tags[].Key" {
		t.Errorf("value ident = %q", got)
	}
	if got := r.attrs[4].a.Ident; got != "AWS::X::Child.Soft.W" {
		t.Errorf("sibling ident = %q", got)
	}
	if r.embedded[n+4] != "x/Child" {
		t.Errorf("Children[] should be an embedded child collection, got %q", r.embedded[n+4])
	}
	// Child: Name, Config.A (fewest segments tie, first resource), 2 tags, 8 siblings = 12.
	if got := r.res[0].dTotal; got != 12 {
		t.Errorf("Child distinct = %d, want 12", got)
	}
	// Config.A is covered by the parent's official kind.
	if got := r.res[0].dOfficial; got != 1 {
		t.Errorf("Child distinct official = %d, want 1", got)
	}
	// Parent: Config.B-D, 2 tags, and Children[].Name: embedded, but its only
	// occurrence (Item is a value here), so it still counts.
	if got := r.res[1].dTotal; got != 6 {
		t.Errorf("Parent distinct = %d, want 6", got)
	}
	if got := r.svcs[0].dTotal; got != 18 {
		t.Errorf("service distinct = %d, want 18", got)
	}
}
