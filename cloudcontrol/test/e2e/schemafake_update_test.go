// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/resource"
)

// The update half of TestEveryKindOnSchemaFake: every spec property the
// schema does not mark create-only or read-only gets a second value, made
// from the CRD alone, and all of one kind's are applied in one patch. A
// value the API server refuses (a server-side dry run) is left out, with its
// message. What is left out, and the kinds with nothing to update, are listed
// in cloudcontrol/zz_generated.update-test.md, which the test holds current.

const updateReport = "cloudcontrol/zz_generated.update-test.md"

// change is one kind's update.
type change struct {
	spec    map[string]any    // the merge patch's spec
	fields  map[string]string // field -> property, of what the patch changes
	secrets []client.Object
	skipped map[string]string // field -> why it is not changed
	unsent  []string          // nested write-only values left as they are
	cut     []string          // create-only values left out of an added object
}

// updater makes second values for one kind.
type updater struct {
	readOnly, createOnly cfn.PointerSet
	// nested is the write-only values inside a property AWS does return.
	// A change to one alone is not sent (HFL-1954), so none is changed.
	nested  cfn.PointerSet
	secret  map[string]bool // dotted field paths that are Secret references
	name    string
	variant int
	made    []client.Object
}

// planUpdate builds the patch for the object u, which has been created. The
// API server's dry run judges each property on top of those already taken.
func planUpdate(e *env, t *testing.T, root string, ty *registry.Type, u *unstructured.Unstructured) (*change, error) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "cloudcontrol", "config", ty.CRDFile()))
	if err != nil {
		return nil, err
	}
	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(b, &crd); err != nil {
		return nil, err
	}
	specSchema := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	sc := ty.Schema()
	names, err := cfn.Names(sc.Properties)
	if err != nil {
		return nil, err
	}
	// A field is its property's name with another leading case, so the
	// pointers are compared without case.
	up := &updater{readOnly: lowerSet(sc.ReadOnlyProperties), createOnly: lowerSet(sc.CreateOnlyProperties), secret: map[string]bool{}, name: u.GetName()}
	for _, p := range ty.SecretPaths() {
		up.secret[fieldPath(sc, p)] = true
	}
	var nested []string
	writeOnly := lowerSet(sc.WriteOnlyProperties)
	for _, ptr := range sc.WriteOnlyProperties {
		top, rest, inside := strings.Cut(strings.TrimPrefix(ptr, "/properties/"), "/")
		if inside && rest != "" && !writeOnly.Has(strings.ToLower(cfn.Pointer(top))) {
			nested = append(nested, ptr)
		}
	}
	up.nested = lowerSet(nested)
	cur := &unstructured.Unstructured{}
	cur.SetGroupVersionKind(u.GroupVersionKind())
	if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(u), cur); err != nil {
		return nil, err
	}
	spec, _, _ := unstructured.NestedMap(cur.Object, "spec")

	ch := &change{spec: map[string]any{}, fields: map[string]string{}, skipped: map[string]string{}}
	for _, field := range slices.Sorted(maps.Keys(specSchema.Properties)) {
		prop := names.ToCFN[field]
		if prop == "" {
			continue // a reference beside the property it fills
		}
		ptr := strings.ToLower(cfn.Pointer(prop))
		if up.fixed(ptr) {
			continue
		}
		for _, n := range nested {
			top, _, _ := strings.Cut(strings.TrimPrefix(n, "/properties/"), "/")
			fields := strings.Split(strings.ReplaceAll(strings.TrimPrefix(n, "/properties/"), "/properties/", "/"), "/")
			if top == prop && !up.secret[fieldPath(sc, fields)] {
				ch.unsent = append(ch.unsent, strings.Join(fields, "/"))
			}
		}
		node := specSchema.Properties[field]
		why := "its schema allows no value but the one it has"
		if slices.ContainsFunc(sc.CreateOnlyProperties, func(c string) bool { return strings.HasPrefix(c, cfn.Pointer(prop)+"/") }) {
			why = "every value inside it that could change is create-only"
		}
		for up.variant = 0; up.variant < 3; up.variant++ {
			up.made = nil
			v, ok := up.second(&node, spec[field], field, ptr)
			if !ok {
				break
			}
			// An object added after the create, or another alternative of
			// one, would bring create-only values the resource was not made
			// with, and they would be sent (HFL-1954): it is added without.
			v, cut := up.withoutNewFixed(v, spec[field], field, ptr)
			if reflect.DeepEqual(jsonRound(v), jsonRound(spec[field])) {
				why = "its second value differs only in create-only values"
				continue
			}
			patch := maps.Clone(ch.spec)
			patch[field] = v
			err := e.patchSpec(u, patch, client.DryRunAll)
			if err == nil {
				ch.spec, ch.fields[field] = patch, prop
				ch.secrets = append(ch.secrets, up.made...)
				ch.cut = append(ch.cut, cut...)
				why = ""
				break
			}
			if !apierrors.IsInvalid(err) {
				return nil, fmt.Errorf("spec.%s: %w", field, err)
			}
			why = "the CRD refuses the second value: " + causes(err)
			if len(cut) > 0 {
				why = "the CRD requires the create-only " + strings.Join(cut, ", ") + ", which the update would send (HFL-1954)"
			}
		}
		if why != "" {
			ch.skipped[field] = why
		}
	}
	return ch, nil
}

// withoutNewFixed is v without the create-only values that was did not
// have, and the paths of those.
func (up *updater) withoutNewFixed(v, was any, path, ptr string) (any, []string) {
	var cut []string
	switch t := v.(type) {
	case map[string]any:
		w, _ := was.(map[string]any)
		out := map[string]any{}
		for _, k := range slices.Sorted(maps.Keys(t)) {
			p, kp := path+"."+k, ptr+"/"+strings.ToLower(k)
			if up.createOnly.Has(kp) && !reflect.DeepEqual(jsonRound(t[k]), jsonRound(w[k])) {
				cut = append(cut, p)
				continue
			}
			c, more := up.withoutNewFixed(t[k], w[k], p, kp)
			out[k], cut = c, append(cut, more...)
		}
		return out, cut
	case []any:
		w, _ := was.([]any)
		out := make([]any, len(t))
		for i := range t {
			var old any
			if i < len(w) {
				old = w[i]
			}
			c, more := up.withoutNewFixed(t[i], old, path, ptr+"/*")
			out[i], cut = c, append(cut, more...)
		}
		return out, cut
	}
	return v, nil
}

func (e *env) patchSpec(u *unstructured.Unstructured, spec map[string]any, opts ...client.PatchOption) error {
	b, err := json.Marshal(map[string]any{"spec": spec})
	if err != nil {
		return err
	}
	return e.c.Patch(e.ctx, u.DeepCopy(), client.RawPatch(types.MergePatchType, b), opts...)
}

// causes is the API server's reasons, without the object's name.
func causes(err error) string {
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Details == nil {
		return err.Error()
	}
	var out []string
	for _, c := range status.Status().Details.Causes {
		out = append(out, c.Field+": "+c.Message)
	}
	sort.Strings(out)
	return strings.Join(slices.Compact(out), "; ")
}

// second is a value for the node other than cur that leaves every create-only
// and read-only value inside it alone. One leaf of an object or list is
// changed: that makes the property differ.
func (up *updater) second(p *apiextv1.JSONSchemaProps, cur any, path, ptr string) (any, bool) {
	if up.fixed(ptr) {
		return nil, false
	}
	if up.secret[path] {
		sn := fmt.Sprintf("%s-update-%d", up.name, len(up.made))
		sn = strings.ToLower(sn + "-" + strings.ReplaceAll(path, ".", "-"))
		up.made = append(up.made, secret(sn, map[string]string{"value": secondSecret}))
		return map[string]any{"name": sn, "key": "value"}, true
	}
	if up.nested.Has(ptr) {
		return nil, false
	}
	if len(p.Enum) > 0 {
		var others []any
		for _, raw := range p.Enum {
			var v any
			if json.Unmarshal(raw.Raw, &v) == nil && !reflect.DeepEqual(jsonRound(v), jsonRound(cur)) {
				others = append(others, v)
			}
		}
		if up.variant >= len(others) {
			return nil, false
		}
		return others[up.variant], true
	}
	switch p.Type {
	case "object":
		out, _ := runtime.DeepCopyJSONValue(cur).(map[string]any)
		if out == nil {
			out, _ = synth(p, path).(map[string]any)
		}
		if len(p.Properties) == 0 {
			var v any = "changed"
			if a := p.AdditionalProperties; a != nil && a.Schema != nil {
				var ok bool
				if v, ok = up.second(a.Schema, nil, path+".changed", ptr+"/*"); !ok {
					return nil, false
				}
			}
			out["changed"] = v
			return out, true
		}
		// Required and already set first: they are the least likely to
		// clash with an alternative.
		keys := slices.Sorted(maps.Keys(p.Properties))
		sort.SliceStable(keys, func(i, j int) bool { return out[keys[i]] != nil && out[keys[j]] == nil })
		skip := up.variant
		for _, k := range keys {
			c := p.Properties[k]
			v, ok := up.second(&c, out[k], path+"."+k, ptr+"/"+strings.ToLower(k))
			if !ok {
				continue
			}
			if skip > 0 {
				skip--
				continue
			}
			out[k] = v
			return out, true
		}
		return nil, false
	case "array":
		if p.Items == nil || p.Items.Schema == nil {
			return nil, false
		}
		out, _ := runtime.DeepCopyJSONValue(cur).([]any)
		if len(out) == 0 {
			out, _ = synth(p, path).([]any)
			if v, ok := up.second(p.Items.Schema, out[0], path, ptr+"/*"); ok {
				out[0] = v
			}
			return out, true
		}
		v, ok := up.second(p.Items.Schema, out[0], path, ptr+"/*")
		if !ok {
			return nil, false
		}
		out[0] = v
		return out, true
	case "integer", "number":
		v := synth(p, path)
		n, ok := number(cur)
		if !ok && up.variant == 0 {
			return v, true
		}
		if !ok {
			n, _ = number(v)
		}
		for _, d := range []float64{float64(up.variant + 1), -float64(up.variant + 1)} {
			m := n + d
			if p.Minimum != nil && m < *p.Minimum || p.Maximum != nil && m > *p.Maximum {
				continue
			}
			if p.Type == "integer" {
				return int64(m), true
			}
			return m, true
		}
		return nil, false
	case "boolean":
		b, ok := cur.(bool)
		return !ok || !b, true
	case "string":
		s, ok := cur.(string)
		if !ok {
			s, _ = synth(p, path).(string)
		}
		if p.Format == "date-time" {
			return "2027-01-01T00:00:00Z", true
		}
		next := s + fmt.Sprint(up.variant+2)
		if p.MaxLength != nil && int64(len(next)) > *p.MaxLength {
			if *p.MaxLength == 0 {
				return nil, false
			}
			next = s[:min(len(s), int(*p.MaxLength)-1)] + fmt.Sprint(up.variant+2)
		}
		// An optional string not set yet takes the plain value first: a
		// pattern is likelier to accept it.
		if !ok && up.variant == 0 {
			next = s
		}
		return next, next != cur
	}
	// Free-form.
	if p.XPreserveUnknownFields != nil && *p.XPreserveUnknownFields {
		out, _ := runtime.DeepCopyJSONValue(cur).(map[string]any)
		if out == nil {
			out = map[string]any{}
		}
		out["changed"] = "changed"
		return out, true
	}
	return nil, false
}

// expected is what Cloud Control should hold for the patched properties:
// the object's spec in the type's names, each changed Secret reference as the
// Secret's value.
func expected(t *testing.T, ty *registry.Type, spec, before map[string]any, ch *change) map[string]any {
	t.Helper()
	values := map[string]string{}
	for _, o := range ch.secrets {
		values[o.GetName()] = secondSecret
	}
	var resolve func(any) any
	resolve = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			if name, ok := v["name"].(string); ok && v["key"] != nil {
				if s, ok := values[name]; ok {
					return s
				}
			}
			out := map[string]any{}
			for k, c := range v {
				out[k] = resolve(c)
			}
			return out
		case []any:
			out := make([]any, len(v))
			for i, c := range v {
				out[i] = resolve(c)
			}
			return out
		}
		return v
	}
	sc := ty.Schema()
	all, _ := sc.ToCFN(sc.Root(), cfn.Normalise(resolve(spec))).(map[string]any)
	// A size an autoscaler owns stays as it was.
	resource.KeepScaledSizes(ty.TypeName, all, before)
	out := map[string]any{}
	for _, prop := range ch.fields {
		out[prop] = all[prop]
	}
	return out
}

// landed is nil once the fake holds every changed property. The tag property
// also holds the managed tags, so each of the spec's is looked for in it.
func landed(ty *registry.Type, model, want map[string]any) error {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(want)) {
		ok := reflect.DeepEqual(jsonRound(want[k]), jsonRound(model[k]))
		if !ok && k == ty.Schema().TagProperty() {
			have, _ := jsonRound(model[k]).([]any)
			tags, _ := jsonRound(want[k]).([]any)
			ok = !slices.ContainsFunc(tags, func(tag any) bool {
				return !slices.ContainsFunc(have, func(h any) bool { return reflect.DeepEqual(h, tag) })
			})
		}
		if !ok {
			out = append(out, fmt.Sprintf("Cloud Control has %s = %s, the spec says %s", k, js(model[k]), js(want[k])))
		}
	}
	if len(out) > 0 {
		return errors.New(strings.Join(out, "; "))
	}
	return nil
}

// sentFixed lists the create-only and read-only values an update sent: as an
// operation's path, or inside an operation's value where it differs from what
// the resource had (a whole object is replaced with its create-only values as
// they were).
func sentFixed(ty *registry.Type, body string, before map[string]any) ([]string, error) {
	var ops []struct {
		Path  string
		Value any
	}
	if err := json.Unmarshal([]byte(body), &ops); err != nil {
		return nil, err
	}
	sets := ty.Schema().Sets()
	var out []string
	var walk func(ptr string, v, was any)
	walk = func(ptr string, v, was any) {
		switch {
		case sets.ReadOnly.Has(ptr):
			out = append(out, "read-only "+ptr)
		case sets.CreateOnly.Has(ptr) && !reflect.DeepEqual(jsonRound(v), jsonRound(was)):
			out = append(out, "create-only "+ptr)
		default:
			switch v := v.(type) {
			case map[string]any:
				w, _ := was.(map[string]any)
				for k, c := range v {
					walk(ptr+"/"+k, c, w[k])
				}
			case []any:
				w, _ := was.([]any)
				for i, c := range v {
					var old any
					if i < len(w) {
						old = w[i]
					}
					walk(ptr+"/*", c, old)
				}
			}
		}
	}
	for _, op := range ops {
		ptr := "/properties" + op.Path
		if sets.CreateOnly.Covers(ptr) {
			out = append(out, "create-only "+ptr)
			continue
		}
		walk(ptr, op.Value, before[strings.TrimPrefix(op.Path, "/")])
	}
	sort.Strings(out)
	return out, nil
}

const secondSecret = "not-a-real-secret-either"

// fieldPath is a property path's fields, dotted, without the list steps.
func fieldPath(sc *cfn.Schema, path []string) string {
	return strings.Join(slices.DeleteFunc(sc.FieldPath(path), func(f string) bool { return f == "" }), ".")
}

// fixed reports a value an update never sends another of.
func (up *updater) fixed(ptr string) bool {
	return up.readOnly.Has(ptr) || up.createOnly.Has(ptr)
}

func lowerSet(ptrs []string) cfn.PointerSet {
	out := make([]string, len(ptrs))
	for i, p := range ptrs {
		out[i] = strings.ToLower(p)
	}
	return cfn.NewPointerSet(out)
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// updateList is the list of what the update step leaves out.
func updateList(changes map[string]*change) []byte {
	var none, skipped, unsent, cut []string
	for _, typeName := range slices.Sorted(maps.Keys(changes)) {
		ch := changes[typeName]
		if len(ch.fields) == 0 {
			why := "every property is create-only or read-only"
			if len(ch.skipped) > 0 {
				why = "no mutable property got a second value (below)"
			}
			none = append(none, fmt.Sprintf("| %s | %s |", typeName, why))
		}
		for _, v := range slices.Sorted(slices.Values(ch.unsent)) {
			unsent = append(unsent, fmt.Sprintf("| %s | `%s` |", typeName, v))
		}
		for _, v := range slices.Compact(slices.Sorted(slices.Values(ch.cut))) {
			cut = append(cut, fmt.Sprintf("| %s | `spec.%s` |", typeName, v))
		}
		for _, f := range slices.Sorted(maps.Keys(ch.skipped)) {
			skipped = append(skipped, fmt.Sprintf("| %s | `spec.%s` | %s |", typeName, f, strings.ReplaceAll(ch.skipped[f], "|", `\|`)))
		}
	}
	var b strings.Builder
	b.WriteString("<!-- Generated by TestEveryKindOnSchemaFake; do not edit. Regenerate: run the test with ACK_TEST_WRITE=1. -->\n\n")
	b.WriteString("# What the update test on the schema fake does not change\n\n")
	b.WriteString("## Kinds with nothing to update\n\n| Type | Why |\n| --- | --- |\n")
	b.WriteString(strings.Join(none, "\n"))
	b.WriteString("\n\n## Mutable properties left unchanged\n\n| Type | Property | Why |\n| --- | --- | --- |\n")
	b.WriteString(strings.Join(skipped, "\n"))
	b.WriteString("\n")
	if len(cut) > 0 {
		b.WriteString("\n## Create-only values left out of an added object\n\n")
		b.WriteString("The test adds the object, or switches to its other alternative, without\n")
		b.WriteString("these. The CRD also accepts the edit with them, and then the update sends\n")
		b.WriteString("them (HFL-1954).\n\n| Type | Value |\n| --- | --- |\n")
		b.WriteString(strings.Join(cut, "\n") + "\n")
	}
	b.WriteString("\n## Write-only values inside a property AWS returns\n\n")
	b.WriteString("A change to one of these alone is never sent, and the object still reports\n")
	b.WriteString("synced (HFL-1954). The test leaves them as they are. A Secret reference is\n")
	b.WriteString("not listed: its digest is kept, so a change to it is sent.\n\n")
	b.WriteString("| Type | Value |\n| --- | --- |\n")
	b.WriteString(strings.Join(unsent, "\n"))
	b.WriteString("\n")
	return []byte(b.String())
}
