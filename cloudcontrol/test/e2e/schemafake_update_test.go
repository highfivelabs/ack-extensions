// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"cmp"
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
// from the CRD alone, changing every value inside it that can change (a
// list's first element), and all of one kind's are applied in one patch. A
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
	unsent  []string          // nested write-only values left as they are | why
	inside  []string          // "path | why": values left as they are in a changed property
	// adds are values that put a create-only value into an object the
	// resource was made without, by field: the update must refuse them.
	adds map[string]any
}

// updater makes second values for one kind.
type updater struct {
	readOnly, createOnly cfn.PointerSet
	// nested is the write-only values inside a property AWS does return. The
	// first update leaves them, and planNested then changes them alone.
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
		// A create-only one is refused, not left unsent.
		if inside && rest != "" && !writeOnly.Has(strings.ToLower(cfn.Pointer(top))) && !up.createOnly.Covers(strings.ToLower(ptr)) {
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

	ch := &change{spec: map[string]any{}, fields: map[string]string{}, skipped: map[string]string{}, adds: map[string]any{}}
	for _, field := range slices.Sorted(maps.Keys(specSchema.Properties)) {
		prop := names.ToCFN[field]
		if prop == "" {
			continue // a reference beside the property it fills
		}
		ptr := strings.ToLower(cfn.Pointer(prop))
		if up.fixed(ptr) {
			continue
		}
		node := specSchema.Properties[field]
		why := "its schema allows no value but the one it has"
		if slices.ContainsFunc(sc.CreateOnlyProperties, func(c string) bool { return strings.HasPrefix(c, cfn.Pointer(prop)+"/") }) {
			why = "every value inside it that could change is create-only"
		}
		// refused is why the CRD would not take a key of an object property.
		refused := map[string]string{}
		// try dry-runs v, and takes it into the patch if the CRD does.
		try := func(v any) (bool, error) {
			// An object added after the create, or another alternative of
			// one, would bring create-only values the resource was not made
			// with, and they would be sent (HFL-1954): it is added without.
			full := v
			v, cut := up.withoutNewFixed(v, spec[field], field, ptr)
			if reflect.DeepEqual(jsonRound(v), jsonRound(spec[field])) {
				why = "its second value differs only in create-only values"
				return false, nil
			}
			patch := maps.Clone(ch.spec)
			patch[field] = v
			err := e.patchSpec(u, patch, client.DryRunAll)
			if err == nil {
				ch.spec, ch.fields[field] = patch, prop
				return true, nil
			}
			if !apierrors.IsInvalid(err) {
				return false, fmt.Errorf("spec.%s: %w", field, err)
			}
			why = "the CRD refuses the second value: " + causes(err)
			if len(cut) > 0 {
				why = "the CRD refuses it once the create-only " + strings.Join(cut, ", ") + " are left out"
				whole := maps.Clone(ch.spec)
				whole[field] = full
				if _, have := ch.adds[field]; !have && e.patchSpec(u, whole, client.DryRunAll) == nil {
					ch.adds[field] = full
				}
			}
			return false, nil
		}
		up.made = nil
		var taken bool
		for up.variant = 0; up.variant < 3 && !taken; up.variant++ {
			v, ok := up.second(&node, spec[field], field, ptr)
			if !ok {
				continue
			}
			var err error
			if taken, err = try(v); err != nil {
				return nil, err
			}
		}
		// The CRD refuses every value changed at once (alternatives, rules
		// between values): take the object's keys one at a time.
		if !taken && node.Type == "object" && len(node.Properties) > 0 {
			got, _ := runtime.DeepCopyJSONValue(spec[field]).(map[string]any)
			if got == nil {
				got, _ = synth(&node, field).(map[string]any)
			}
			for _, k := range slices.Sorted(maps.Keys(node.Properties)) {
				c := node.Properties[k]
				for up.variant = 0; up.variant < 3; up.variant++ {
					v, ok := up.second(&c, got[k], field+"."+k, ptr+"/"+strings.ToLower(k))
					if !ok {
						continue
					}
					next := maps.Clone(got)
					next[k] = v
					ok, err := try(next)
					if err != nil {
						return nil, err
					}
					if ok {
						got, taken = next, true
						delete(refused, k)
						break
					}
					refused[k] = why
				}
			}
		}
		if !taken {
			ch.skipped[field] = why
			continue
		}
		ch.secrets = append(ch.secrets, up.made...)
		up.unchanged(ch, &node, spec[field], ch.spec[field], field, ptr, "", refused)
	}
	// What is refused only for its create-only values is tested by adding it
	// (adds), so it is not left out.
	tested := func(field, why string) bool {
		_, ok := ch.adds[field]
		return ok && strings.HasPrefix(why, "the CRD refuses it once the create-only ")
	}
	maps.DeleteFunc(ch.skipped, tested)
	ch.inside = slices.DeleteFunc(ch.inside, func(row string) bool {
		path, why, _ := strings.Cut(row, " | ")
		field, _, _ := strings.Cut(strings.TrimPrefix(path, "`spec."), ".")
		return tested(strings.TrimSuffix(field, "`"), why)
	})
	return ch, nil
}

// planNested builds the patch that changes only the write-only values inside
// properties AWS returns, on the object as it is now. Those it cannot change
// are listed in ch.unsent.
func planNested(e *env, t *testing.T, root string, ty *registry.Type, u *unstructured.Unstructured, ch *change) (map[string]any, []string, error) {
	t.Helper()
	sc := ty.Schema()
	secrets := map[string]bool{}
	for _, p := range ty.SecretPaths() {
		secrets[strings.Join(p, "/")] = true
	}
	writeOnly, createOnly := lowerSet(sc.WriteOnlyProperties), lowerSet(sc.CreateOnlyProperties)
	var paths [][]string
	for _, ptr := range sc.WriteOnlyProperties {
		path := strings.Split(strings.ReplaceAll(strings.TrimPrefix(ptr, "/properties/"), "/properties/", "/"), "/")
		if len(path) > 1 && !writeOnly.Has(strings.ToLower(cfn.Pointer(path[0]))) && !createOnly.Covers(strings.ToLower(ptr)) && !secrets[strings.Join(path, "/")] {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil, nil, nil
	}
	b, err := os.ReadFile(filepath.Join(root, "cloudcontrol", "config", ty.CRDFile()))
	if err != nil {
		return nil, nil, err
	}
	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(b, &crd); err != nil {
		return nil, nil, err
	}
	specSchema := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	cur := &unstructured.Unstructured{}
	cur.SetGroupVersionKind(u.GroupVersionKind())
	if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(u), cur); err != nil {
		return nil, nil, err
	}
	spec, _, _ := unstructured.NestedMap(cur.Object, "spec")
	names, err := cfn.Names(sc.Properties)
	if err != nil {
		return nil, nil, err
	}
	up := &updater{readOnly: lowerSet(sc.ReadOnlyProperties), createOnly: createOnly, secret: map[string]bool{}, name: u.GetName()}
	patch, props := map[string]any{}, []string{}
	for _, path := range paths {
		field := names.ToField[path[0]]
		node := specSchema.Properties[field]
		base := patch[field]
		if base == nil {
			base = runtime.DeepCopyJSONValue(spec[field])
		}
		why := "the object does not set what holds it"
		for up.variant = 0; up.variant < 3; up.variant++ {
			v, ok := up.setAt(&node, runtime.DeepCopyJSONValue(base), path[1:], field, strings.ToLower(cfn.Pointer(path[0])))
			if !ok {
				continue
			}
			next := maps.Clone(patch)
			next[field] = v
			err := e.patchSpec(u, next, client.DryRunAll)
			if err == nil {
				patch, why = next, ""
				props = append(props, path[0])
				break
			}
			if !apierrors.IsInvalid(err) {
				return nil, nil, err
			}
			why = "the CRD refuses the second value: " + causes(err)
		}
		if why != "" {
			ch.unsent = append(ch.unsent, fmt.Sprintf("`%s` | %s", strings.Join(path, "/"), strings.ReplaceAll(why, "|", `\|`)))
		}
	}
	return patch, slices.Compact(slices.Sorted(slices.Values(props))), nil
}

// setAt is v with another value at path (property names, "*" the first
// element of a list), if there is something there to hold it.
func (up *updater) setAt(p *apiextv1.JSONSchemaProps, v any, path []string, at, ptr string) (any, bool) {
	if path[0] == "*" {
		list, _ := v.([]any)
		if len(list) == 0 || p.Items == nil || p.Items.Schema == nil {
			return nil, false
		}
		if len(path) == 1 {
			second, ok := up.second(p.Items.Schema, list[0], at, ptr+"/*")
			if !ok {
				return nil, false
			}
			list[0] = second
			return list, true
		}
		e, ok := up.setAt(p.Items.Schema, list[0], path[1:], at, ptr+"/*")
		if !ok {
			return nil, false
		}
		list[0] = e
		return list, true
	}
	obj, _ := v.(map[string]any)
	if obj == nil {
		return nil, false
	}
	for name, c := range p.Properties {
		if !strings.EqualFold(name, path[0]) {
			continue
		}
		var next any
		var ok bool
		if len(path) == 1 {
			next, ok = up.second(&c, obj[name], at+"."+name, ptr+"/"+strings.ToLower(name))
		} else {
			next, ok = up.setAt(&c, obj[name], path[1:], at+"."+name, ptr+"/"+strings.ToLower(name))
		}
		if !ok || reflect.DeepEqual(jsonRound(next), jsonRound(obj[name])) {
			return nil, false
		}
		obj[name] = next
		return obj, true
	}
	return nil, false
}

// unchanged lists the values that may change, inside a property the patch
// changes, which it leaves as they are.
func (up *updater) unchanged(ch *change, p *apiextv1.JSONSchemaProps, was, now any, path, ptr, why string, refused map[string]string) {
	if up.fixed(ptr) || up.nested.Has(ptr) {
		return
	}
	switch {
	case up.secret[path]:
	case p.Type == "object" && len(p.Properties) > 0:
		w, _ := was.(map[string]any)
		n, _ := now.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(p.Properties)) {
			c := p.Properties[k]
			up.unchanged(ch, &c, w[k], n[k], path+"."+k, ptr+"/"+strings.ToLower(k), cmp.Or(why, refused[k]), nil)
		}
		return
	case p.Type == "array" && p.Items != nil && p.Items.Schema != nil && p.Items.Schema.Type == "object":
		w, _ := was.([]any)
		n, _ := now.([]any)
		var first, second any
		if len(w) > 0 {
			first = w[0]
		}
		if len(n) > 0 {
			second = n[0]
		}
		up.unchanged(ch, p.Items.Schema, first, second, path, ptr+"/*", why, nil)
		return
	}
	if !reflect.DeepEqual(jsonRound(was), jsonRound(now)) {
		return
	}
	switch {
	case why != "":
	case len(p.Enum) == 1 && was != nil:
		why = "its schema allows one value"
	case p.Type == "object" && p.AdditionalProperties == nil && p.XPreserveUnknownFields == nil:
		why = "the CRD gives it no fields"
	default:
		why = "not set beside the others (an alternative, or no second value)"
	}
	ch.inside = append(ch.inside, fmt.Sprintf("`spec.%s` | %s", path, strings.ReplaceAll(why, "|", `\|`)))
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

// second is a value for the node other than cur, with every value inside it
// changed that may be: create-only and read-only ones are left alone.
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
			} else if p.XPreserveUnknownFields == nil || !*p.XPreserveUnknownFields {
				// The API server would prune anything added.
				return nil, false
			}
			out["changed"] = v
			return out, true
		}
		// Adding an object is itself a change.
		changed := cur == nil
		for _, k := range slices.Sorted(maps.Keys(p.Properties)) {
			c := p.Properties[k]
			if v, ok := up.second(&c, out[k], path+"."+k, ptr+"/"+strings.ToLower(k)); ok {
				out[k], changed = v, true
			}
		}
		return out, changed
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
	asked, _ := jsonRound(all).(map[string]any)
	resource.KeepScaledSizes(ty.TypeName, all, before)
	out := map[string]any{}
	for field, prop := range ch.fields {
		kept := jsonRound(all[prop])
		if !reflect.DeepEqual(kept, asked[prop]) && reflect.DeepEqual(kept, jsonRound(before[prop])) {
			ch.skipped[field] = "a scaling policy owns it, so the reconciler keeps it"
			delete(ch.fields, field)
			continue
		}
		out[prop] = all[prop]
	}
	return out
}

// fieldsOf are the spec fields of these properties, as change.fields has them.
func fieldsOf(ty *registry.Type, props []string) map[string]string {
	names, _ := cfn.Names(ty.Schema().Properties)
	out := map[string]string{}
	for _, p := range props {
		out[names.ToField[p]] = p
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
				// A create-only value the resource had, dropped from a
				// replaced object, is a change of it too.
				for k, c := range w {
					if _, ok := v[k]; !ok && c != nil && sets.CreateOnly.Has(ptr+"/"+k) {
						out = append(out, "removed create-only "+ptr+"/"+k)
					}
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
	var none, skipped, unsent, inside []string
	for _, typeName := range slices.Sorted(maps.Keys(changes)) {
		ch := changes[typeName]
		if len(ch.fields) == 0 {
			why := "every property is create-only or read-only"
			if len(ch.skipped) > 0 {
				why = "no mutable property got a second value (below)"
			}
			none = append(none, fmt.Sprintf("| %s | %s |", typeName, why))
		}
		for _, v := range slices.Compact(slices.Sorted(slices.Values(ch.unsent))) {
			unsent = append(unsent, fmt.Sprintf("| %s | %s |", typeName, v))
		}
		for _, v := range slices.Compact(slices.Sorted(slices.Values(ch.inside))) {
			inside = append(inside, fmt.Sprintf("| %s | %s |", typeName, v))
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
	b.WriteString("\n\n## Values left unchanged inside a changed property\n\n")
	b.WriteString("| Type | Value | Why |\n| --- | --- | --- |\n")
	b.WriteString(strings.Join(inside, "\n"))
	b.WriteString("\n")
	b.WriteString("\n## Write-only values inside a property AWS returns\n\n")
	b.WriteString("The test changes each of these alone and checks that it is sent. Those it\n")
	b.WriteString("could not change are listed. A Secret reference is not: it has its own digest.\n\n")
	b.WriteString("| Type | Value | Why |\n| --- | --- | --- |\n")
	b.WriteString(strings.Join(unsent, "\n"))
	b.WriteString("\n")
	return []byte(b.String())
}
