// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// The install's admission policies for create-only fields (BND-507):
// config/admission/create-only.yaml, one ValidatingAdmissionPolicy and
// binding per ACK kind, from the same fields the patches mark, so the
// released CRDs refuse what the patched ones would.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// guarded is one field a kind's policy keeps as it is.
type guarded struct {
	Group  string `json:"group"`
	Plural string `json:"plural"`
	Kind   string `json:"kind"`
	Field  string `json:"field"`           // dotted, under spec
	Ref    string `json:"ref,omitempty"`   // the field that names it by reference
	Lower  bool   `json:"lower,omitempty"` // AWS stores it in lower case
}

// reference returns the sibling of a field that names it by reference
// ("vpcRef" for "vpcID", "subnetRefs" for "subnetIDs"), if the CRD has one.
func reference(spec *yaml.Node, names []string) string {
	node := spec
	for _, n := range names[:len(names)-1] {
		node = path(node, "properties", n)
	}
	last := names[len(names)-1]
	base := regexp.MustCompile(`(IDs|ARNs|Names|ID|ARN|Name)$`).ReplaceAllString(last, "")
	for _, c := range []string{base + "Ref", base + "Refs", last + "Ref"} {
		p := path(node, "properties", c)
		if p != nil && (path(p, "properties", "from") != nil || path(p, "items", "properties", "from") != nil) {
			return strings.Join(append(slices.Clone(names[:len(names)-1]), c), ".")
		}
	}
	return ""
}

// hookRefusals reads the fields the controller's patched update refuses
// (unapplied.Field, patches/<service>-controller/0002): the released
// controller reports a change of each as applied.
func hookRefusals(patch string, kinds []*crd) ([]guarded, error) {
	b, err := os.ReadFile(patch)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	file := regexp.MustCompile(`^\+\+\+ b/pkg/resource/(\w+)/hooks\.go`)
	refused := regexp.MustCompile(`unapplied\.Field\{Path: "Spec\.(\w+)"`)
	var out []guarded
	dir := ""
	for _, line := range strings.Split(string(b), "\n") {
		if m := file.FindStringSubmatch(line); m != nil {
			dir = norm(m[1])
		}
		m := refused.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		i := slices.IndexFunc(kinds, func(c *crd) bool { return norm(c.kind) == dir })
		if i < 0 {
			return nil, fmt.Errorf("%s: no CRD for %s", patch, dir)
		}
		names, _, ok := field(kinds[i].spec, kinds[i].kind, []string{m[1]})
		if !ok {
			return nil, fmt.Errorf("%s: %s has no spec field %s", patch, kinds[i].kind, m[1])
		}
		out = append(out, kinds[i].guard(names, false))
	}
	return out, nil
}

func (c *crd) guard(names []string, lower bool) guarded {
	return guarded{Group: c.group, Plural: c.plural, Kind: c.kind,
		Field: strings.Join(names, "."), Ref: reference(c.spec, names), Lower: lower}
}

func appendGuarded(file string, fields []guarded) error {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, g := range fields {
		if err := enc.Encode(g); err != nil {
			return err
		}
	}
	return f.Close()
}

// present is the CEL test that obj ("object" or "oldObject") holds a dotted
// spec field. "in" rather than has(): it also takes a field named by a word
// CEL reserves (S3's "namespace").
func present(obj, field string) string {
	at, out := obj, []string{}
	for _, n := range append([]string{"spec"}, strings.Split(field, ".")...) {
		out = append(out, fmt.Sprintf("'%s' in %s", n, at))
		at = index(at, n)
	}
	return strings.Join(out, " && ")
}

var reserved = map[string]bool{"as": true, "break": true, "const": true, "continue": true, "else": true, "for": true, "function": true, "if": true, "import": true, "in": true, "let": true, "loop": true, "namespace": true, "package": true, "return": true, "var": true, "void": true, "while": true}

func index(at, name string) string {
	if reserved[name] {
		return at + "['" + name + "']"
	}
	return at + "." + name
}

func value(obj, field string) string {
	at := index(obj, "spec")
	for _, n := range strings.Split(field, ".") {
		at = index(at, n)
	}
	return at
}

type validation struct{ expression, message string }

const revert = ": put it back, or delete the object and create it again"

// unchanged refuses a new value of a field both objects hold, as the CRD
// rule `self == oldSelf` does: a value the controller fills in later, and one
// taken out, are not checked.
func unchanged(field string, lower bool) validation {
	same := value("object", field) + " == " + value("oldObject", field)
	if lower {
		same += " || " + value("object", field) + " == " + value("oldObject", field) + ".lowerAscii()"
	}
	return validation{
		expression: fmt.Sprintf("!(%s) || !(%s) || %s", present("oldObject", field), present("object", field), same),
		message:    "spec." + field + " cannot be changed after the resource is created" + revert,
	}
}

func validations(g guarded) []validation {
	out := []validation{unchanged(g.Field, g.Lower)}
	if g.Ref != "" {
		out = append(out, unchanged(g.Ref, false),
			swapped(g.Ref, g.Field), swapped(g.Field, g.Ref))
	}
	return out
}

// swapped refuses replacing spec.from with spec.to.
func swapped(from, to string) validation {
	return validation{
		expression: fmt.Sprintf("!(%s) || (%s) || !(%s) || (%s)",
			present("oldObject", from), present("object", from), present("object", to), present("oldObject", to)),
		message: "spec." + from + " cannot be replaced by spec." + to + " after the resource is created" + revert,
	}
}

const policyHeader = `# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
# Code generated by hack/ack-immutable.sh. DO NOT EDIT.
#
# Refuses, at admission, a change to a field of an ACK object that AWS or the
# controller cannot apply, so the object never reports a change AWS does not
# hold (docs/immutable-create-only.md, docs/mutation-matrix.md, BND-507). One
# policy per kind. Delete a kind's binding to turn its policy off.
# ValidatingAdmissionPolicy needs Kubernetes 1.30 or later.
`

// render writes the policies of the fields in the given file.
func render(fieldsFile, out string) error {
	f, err := os.Open(fieldsFile)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	type key struct{ group, plural string }
	kinds := map[key]map[string]guarded{}
	for s := bufio.NewScanner(f); s.Scan(); {
		var g guarded
		if err := json.Unmarshal(s.Bytes(), &g); err != nil {
			return err
		}
		k := key{g.Group, g.Plural}
		if kinds[k] == nil {
			kinds[k] = map[string]guarded{}
		}
		have := kinds[k][g.Field]
		g.Lower = g.Lower || have.Lower
		kinds[k][g.Field] = g
	}
	keys := make([]key, 0, len(kinds))
	for k := range kinds {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].group+keys[i].plural < keys[j].group+keys[j].plural })

	var b strings.Builder
	b.WriteString(policyHeader)
	for i, k := range keys {
		service, _, _ := strings.Cut(k.group, ".")
		name := "ack-extensions-create-only-" + service + "-" + k.plural
		fields := make([]string, 0, len(kinds[k]))
		for n := range kinds[k] {
			fields = append(fields, n)
		}
		sort.Strings(fields)
		var list []map[string]string
		for _, n := range fields {
			for _, v := range validations(kinds[k][n]) {
				list = append(list, map[string]string{"expression": v.expression, "message": v.message, "reason": "Invalid"})
			}
		}
		docs := []any{
			map[string]any{
				"apiVersion": "admissionregistration.k8s.io/v1",
				"kind":       "ValidatingAdmissionPolicy",
				"metadata":   map[string]any{"name": name},
				"spec": map[string]any{
					"failurePolicy": "Fail",
					"matchConstraints": map[string]any{"resourceRules": []any{map[string]any{
						"apiGroups": []string{k.group}, "apiVersions": []string{"*"},
						"operations": []string{"UPDATE"}, "resources": []string{k.plural},
					}}},
					// So the controller can always finish a deletion.
					"matchConditions": []any{map[string]any{
						"name": "not-being-deleted", "expression": "!has(object.metadata.deletionTimestamp)",
					}},
					"validations": list,
				},
			},
			map[string]any{
				"apiVersion": "admissionregistration.k8s.io/v1",
				"kind":       "ValidatingAdmissionPolicyBinding",
				"metadata":   map[string]any{"name": name},
				"spec":       map[string]any{"policyName": name, "validationActions": []string{"Deny"}},
			},
		}
		for j, d := range docs {
			y, err := yaml.Marshal(d)
			if err != nil {
				return err
			}
			if i > 0 || j > 0 {
				b.WriteString("---\n")
			}
			b.Write(y)
		}
	}
	return os.WriteFile(filepath.Clean(out), []byte(b.String()), 0o600)
}
