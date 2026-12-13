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
	Group    string `json:"group"`
	Plural   string `json:"plural"`
	Kind     string `json:"kind"`
	Field    string `json:"field"`              // dotted, under spec
	Ref      string `json:"ref,omitempty"`      // the field that names it by reference
	Caseless bool   `json:"caseless,omitempty"` // AWS may answer it in another case
	List     bool   `json:"list,omitempty"`     // a list of strings, in any order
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

// notApplied holds fields the released controller's update has no AWS call
// for and still reports as applied, the create-only ones and
// VPC.instanceTenancy, which CloudFormation lists as conditional
// (patches/ec2-controller/0002, at the pin). Kept here, not read from the
// patch, so they stay guarded until the installed controller has the fix.
var notApplied = map[string][]string{
	"ec2.NATGateway":    {"allocationID", "availabilityMode", "connectivityType", "subnetID", "vpcID"},
	"ec2.RouteTable":    {"vpcID"},
	"ec2.SecurityGroup": {"description", "name", "vpcID"},
	"ec2.Subnet":        {"availabilityZone", "availabilityZoneID", "cidrBlock", "ipv6Native", "outpostARN", "vpcID"},
	"ec2.VPC":           {"instanceTenancy"},
}

// unappliable is the service's notApplied fields.
func unappliable(service string, kinds []*crd) ([]guarded, error) {
	var out []guarded
	for _, c := range kinds {
		for _, f := range notApplied[service+"."+c.kind] {
			names, _, ok := field(c.spec, c.kind, []string{f})
			if !ok {
				return nil, fmt.Errorf("%s.%s: no spec field %s", service, c.kind, f)
			}
			out = append(out, c.guard(names, false))
		}
	}
	return out, nil
}

func (c *crd) guard(names []string, caseless bool) guarded {
	node := c.spec
	for _, n := range names {
		node = path(node, "properties", n)
	}
	list := path(node, "type").Value == "array" && path(node, "items", "type").Value == "string"
	return guarded{Group: c.group, Plural: c.plural, Kind: c.kind,
		Field: strings.Join(names, "."), Ref: reference(c.spec, names), Caseless: caseless, List: list}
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
func unchanged(field string, caseless, list bool) validation {
	now, was := value("object", field), value("oldObject", field)
	same := now + " == " + was
	switch {
	case caseless:
		same = now + ".lowerAscii() == " + was + ".lowerAscii()"
	case list:
		same = now + ".all(x, x in " + was + ") && " + was + ".all(x, x in " + now + ")"
	}
	return validation{
		expression: fmt.Sprintf("!(%s) || !(%s) || (%s)", present("oldObject", field), present("object", field), same),
		message:    "spec." + field + " cannot be changed after the resource is created" + revert,
	}
}

func validations(g guarded) []validation {
	out := []validation{unchanged(g.Field, g.Caseless, g.List)}
	if g.Ref != "" {
		out = append(out, unchanged(g.Ref, false, false),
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
# policy per kind, each labelled aws.hfl.dev/policy: create-only.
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
		g.Caseless = g.Caseless || have.Caseless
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
		labels := map[string]string{"aws.hfl.dev/policy": "create-only"}
		docs := []any{
			map[string]any{
				"apiVersion": "admissionregistration.k8s.io/v1",
				"kind":       "ValidatingAdmissionPolicy",
				"metadata":   map[string]any{"name": name, "labels": labels},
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
				"metadata":   map[string]any{"name": name, "labels": labels},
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
