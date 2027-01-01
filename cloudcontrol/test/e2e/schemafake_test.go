// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/test/fake"
	"github.com/highfivelabs/ack-extensions/pkg/test/awsemulator"
)

// TestEveryKindOnSchemaFake runs every kind moto has no backend for (marked
// unproven in cloudcontrol/types.yaml) through one manager on the schema
// fake (fake.SchemaStore; docs/testing.md): an object made from its CRD
// alone (every required field, the smallest valid value), synced and ready
// with its identifier in the status, the model Cloud Control received equal
// to the spec, no update on resyncs of the unchanged object, then a second
// value of each mutable value it can build sent in exactly one update that carries
// nothing create-only (schemafake_update_test.go; what is left unchanged is
// in cloudcontrol/zz_generated.update-test.md), and the delete carried
// through. No per-type code: a type added to types.yaml is in this
// test at once. It proves our side (the CRD, the mapping, the reconciler),
// not the service's: the kinds stay unproven on the fake.
func TestEveryKindOnSchemaFake(t *testing.T) {
	if target(t) == "real" {
		t.Skip("the schema fake is a fake; a live run tests the kinds through their own tests (docs/live-runs.md)")
	}
	if awsemulator.Selected(t) {
		t.Skip("ACK_TEST_BACKEND=aws-emulator: TestEveryKindOnAWSEmulator runs every kind there (docs/aws-emulator.md)")
	}
	// In batches, one after another, each with its own API server holding
	// only its kinds' CRDs and its own manager: every CRD at once takes the
	// API server past 9 GB and the run past a 16 GB CI machine (HFL-1954).
	changes := map[string]*change{}
	total, finished := 0, 0
	for i := range sweepBatches {
		t.Run(fmt.Sprintf("batch-%d", i+1), func(t *testing.T) {
			lo, hi := i*len(registry.Types)/sweepBatches, (i+1)*len(registry.Types)/sweepBatches
			total += sweepKinds(t, lo, hi, changes)
			finished++ // not reached when the batch stops at a t.Fatal
		})
	}
	if total == 0 {
		t.Skip("no type runs on the schema fake")
	}
	t.Logf("%d kinds on the schema fake", total)
	// The list of what is not changed stays current. It covers every kind,
	// so it is left alone after -run picks one batch or a batch stops early.
	if finished == sweepBatches && len(changes) == total {
		list := updateList(changes)
		path := filepath.Join(repoRoot(t), updateReport)
		if os.Getenv("ACK_TEST_WRITE") == "1" {
			if err := os.WriteFile(path, list, 0o644); err != nil {
				t.Fatal(err)
			}
		} else if have, err := os.ReadFile(path); err != nil || string(have) != string(list) {
			t.Errorf("%s is stale; regenerate it with ACK_TEST_WRITE=1", updateReport)
		}
	}
}

// sweepBatches is how many batches TestEveryKindOnSchemaFake runs the
// registry in.
const sweepBatches = 4

// sweepKinds runs the sweep for registry.Types[lo:hi], records in changes
// what each kind's update changes, and returns how many of them run on the
// schema fake.
func sweepKinds(t *testing.T, lo, hi int, changes map[string]*change) int {
	var refs []string
	for _, ty := range registry.Types[lo:hi] {
		refs = append(refs, ty.Ref())
	}
	// This sweep runs a single manager. Starting every informer at once can
	// delay lease renewal on a busy CI runner, so run without a lease here.
	// Info, not debug: the test holds the manager's whole log.
	e := startWith(t, []string{"--enable-leader-election=false", "--log-level", "info"}, nil, refs...)
	srv, ok := e.cc.(*fake.Server)
	if !ok {
		t.Fatalf("the call log is a %T, not the fake", e.cc)
	}
	root := repoRoot(t)

	type item struct {
		ty    *registry.Type
		store *fake.SchemaStore
		u     *unstructured.Unstructured
		spec  map[string]any
		id    string
		bad   bool
	}
	var items []*item
	for j, ty := range registry.Types[lo:hi] {
		i := lo + j // names are by place in the whole registry
		store, ok := srv.Backend(ty.TypeName).(*fake.SchemaStore)
		if !ok {
			continue
		}
		spec, secrets := exampleSpec(t, root, ty, fmt.Sprintf("e2e-%d", i))
		for _, s := range secrets {
			if err := e.c.Create(e.ctx, s); err != nil {
				t.Fatal(err)
			}
		}
		u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		u.SetGroupVersionKind(ty.GVK())
		u.SetNamespace(envNS)
		u.SetName(fmt.Sprintf("%s-%d", strings.ToLower(ty.Kind), i))
		it := &item{ty: ty, store: store, u: u, spec: spec}
		if err := e.c.Create(e.ctx, u.DeepCopy()); err != nil {
			t.Errorf("%s: the API server refused the example object: %v\nspec: %s", ty.TypeName, err, js(spec))
			it.bad = true
		}
		items = append(items, it)
	}
	if len(items) == 0 {
		return 0
	}

	// Synced and ready, all at once: the manager reconciles them together.
	pending := func(f func(*item) error) map[*item]error {
		out := map[*item]error{}
		for _, it := range items {
			if it.bad {
				continue
			}
			if err := f(it); err != nil {
				out[it] = err
			}
		}
		return out
	}
	waitAll := func(what string, timeout time.Duration, f func(*item) error) {
		var left map[*item]error
		for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(time.Second) {
			if left = pending(f); len(left) == 0 {
				return
			}
		}
		for it, err := range left {
			t.Errorf("%s: %s: %v", it.ty.TypeName, what, err)
			it.bad = true
		}
	}
	waitAll("synced and ready", 4*time.Minute, func(it *item) error {
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(it.u.GroupVersionKind())
		if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(it.u), got); err != nil {
			return err
		}
		if s, msg := condition(got, ackv1alpha1.ConditionTypeTerminal); s == "True" {
			return fmt.Errorf("terminal: %s", msg)
		}
		s, msg := condition(got, ackv1alpha1.ConditionTypeResourceSynced)
		r, _ := condition(got, ackv1alpha1.ConditionTypeReady)
		if s != "True" || r != "True" {
			return fmt.Errorf("synced=%q ready=%q: %s", s, r, msg)
		}
		it.id, _, _ = unstructured.NestedString(got.Object, "status", "cloudControl", "identifier")
		if it.id == "" {
			return fmt.Errorf("no status.cloudControl.identifier")
		}
		return nil
	})

	// What Cloud Control received is the spec, in the type's names.
	for _, it := range items {
		if it.bad {
			continue
		}
		got, ok := it.store.Model(it.id)
		if !ok {
			t.Errorf("%s: the fake has no resource %q", it.ty.TypeName, it.id)
			continue
		}
		sc := it.ty.Schema()
		want, _ := sc.ToCFN(sc.Root(), cfn.Normalise(it.spec)).(map[string]any)
		skip := map[string]bool{}
		for _, p := range it.ty.SecretPaths() {
			skip[p[0]] = true
		}
		if sc.Tagging != nil && sc.Tagging.TagProperty != "" {
			skip[strings.TrimPrefix(sc.Tagging.TagProperty, "/properties/")] = true
		}
		for k, v := range want {
			if skip[k] {
				continue
			}
			if !reflect.DeepEqual(jsonRound(v), jsonRound(got[k])) {
				t.Errorf("%s: Cloud Control got %s = %s, the spec says %s", it.ty.TypeName, k, js(got[k]), js(v))
			}
		}
	}

	// Resyncs (every 5 seconds here) of unchanged objects make no update.
	time.Sleep(20 * time.Second)
	for _, it := range items {
		if it.bad {
			continue
		}
		if n := len(e.calls("UpdateResource", it.ty.TypeName)); n != 0 {
			t.Errorf("%s: %d update(s) of an unchanged object: %v", it.ty.TypeName, n, e.calls("UpdateResource", it.ty.TypeName))
		}
	}

	// Every mutable property changes (schemafake_update_test.go).
	want := map[*item]map[string]any{}
	before := map[*item]map[string]any{}
	for _, it := range items {
		if it.bad {
			continue
		}
		ch, err := planUpdate(e, t, root, it.ty, it.u)
		if err != nil {
			t.Errorf("%s: plan the update: %v", it.ty.TypeName, err)
			it.bad = true
			continue
		}
		changes[it.ty.TypeName] = ch
		if len(ch.fields) == 0 {
			continue
		}
		for _, s := range ch.secrets {
			if err := e.c.Create(e.ctx, s); err != nil {
				t.Fatal(err)
			}
		}
		before[it], _ = it.store.Model(it.id)
		if err := e.patchSpec(it.u, ch.spec); err != nil {
			t.Errorf("%s: update: %v", it.ty.TypeName, err)
			it.bad = true
			continue
		}
		cur := &unstructured.Unstructured{}
		cur.SetGroupVersionKind(it.u.GroupVersionKind())
		if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(it.u), cur); err != nil {
			t.Fatal(err)
		}
		spec, _, _ := unstructured.NestedMap(cur.Object, "spec")
		want[it] = expected(t, it.ty, spec, before[it], ch)
		// A change the API server pruned, or a size the reconciler keeps,
		// would land without an update.
		for prop, v := range want[it] {
			if reflect.DeepEqual(jsonRound(v), jsonRound(before[it][prop])) {
				t.Errorf("%s: the second value of %s is the one it has", it.ty.TypeName, prop)
			}
		}
	}
	// The change reaches the fake.
	waitAll("updated", 3*time.Minute, func(it *item) error {
		w, ok := want[it]
		if !ok {
			return nil
		}
		model, _ := it.store.Model(it.id)
		if err := landed(it.ty, model, w); err != nil {
			cur := &unstructured.Unstructured{}
			cur.SetGroupVersionKind(it.u.GroupVersionKind())
			if e.c.Get(e.ctx, client.ObjectKeyFromObject(it.u), cur) == nil {
				_, terminal := condition(cur, ackv1alpha1.ConditionTypeTerminal)
				_, msg := condition(cur, ackv1alpha1.ConditionTypeResourceSynced)
				return fmt.Errorf("%w (terminal %q, synced %q)", err, terminal, msg)
			}
			return err
		}
		return nil
	})
	// One update did it, the next resyncs make no other, and it sent nothing
	// create-only or read-only.
	time.Sleep(12 * time.Second)
	updated := 0
	for _, it := range items {
		if it.bad || want[it] == nil {
			continue
		}
		cur := &unstructured.Unstructured{}
		cur.SetGroupVersionKind(it.u.GroupVersionKind())
		if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(it.u), cur); err != nil {
			t.Fatal(err)
		}
		synced, msg := condition(cur, ackv1alpha1.ConditionTypeResourceSynced)
		ready, _ := condition(cur, ackv1alpha1.ConditionTypeReady)
		if synced != "True" || ready != "True" {
			t.Errorf("%s: after the update: synced=%q ready=%q: %s", it.ty.TypeName, synced, ready, msg)
		}
		calls := e.calls("UpdateResource", it.ty.TypeName)
		if len(calls) != 1 {
			t.Errorf("%s: %d updates for one change: %v", it.ty.TypeName, len(calls), calls)
		}
		for _, c := range calls {
			sent, err := sentFixed(it.ty, c.Body, before[it])
			if err != nil {
				t.Errorf("%s: %v in %s", it.ty.TypeName, err, c.Body)
			}
			if len(sent) > 0 {
				t.Errorf("%s: the update sent %s: %s", it.ty.TypeName, strings.Join(sent, ", "), c.Body)
			}
		}
		updated++
	}
	t.Logf("%d kinds updated", updated)
	// A change to write-only values inside a property AWS returns, and to
	// nothing else, is sent.
	nested := map[*item]map[string]any{}
	counts := map[*item]int{}
	for _, it := range items {
		if it.bad || changes[it.ty.TypeName] == nil {
			continue
		}
		patch, props, err := planNested(e, t, root, it.ty, it.u, changes[it.ty.TypeName])
		if err != nil {
			t.Errorf("%s: plan the write-only update: %v", it.ty.TypeName, err)
			continue
		}
		if len(props) == 0 {
			continue
		}
		counts[it] = len(e.calls("UpdateResource", it.ty.TypeName))
		if err := e.patchSpec(it.u, patch); err != nil {
			t.Errorf("%s: write-only update: %v", it.ty.TypeName, err)
			continue
		}
		cur := &unstructured.Unstructured{}
		cur.SetGroupVersionKind(it.u.GroupVersionKind())
		if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(it.u), cur); err != nil {
			t.Fatal(err)
		}
		spec, _, _ := unstructured.NestedMap(cur.Object, "spec")
		have, _ := it.store.Model(it.id)
		nested[it] = expected(t, it.ty, spec, have, &change{fields: fieldsOf(it.ty, props), skipped: map[string]string{}})
	}
	waitAll("write-only values sent", 3*time.Minute, func(it *item) error {
		w, ok := nested[it]
		if !ok {
			return nil
		}
		model, _ := it.store.Model(it.id)
		return landed(it.ty, model, w)
	})
	time.Sleep(12 * time.Second)
	for it := range nested {
		if n := len(e.calls("UpdateResource", it.ty.TypeName)) - counts[it]; !it.bad && n != 1 {
			t.Errorf("%s: %d updates for one write-only change", it.ty.TypeName, n)
		}
	}
	t.Logf("%d kinds had a write-only value changed alone", len(nested))
	// An object added with a create-only value is reported, and nothing is sent.
	added := map[*item]bool{}
	for _, it := range items {
		if it.bad || changes[it.ty.TypeName] == nil || len(changes[it.ty.TypeName].adds) == 0 {
			continue
		}
		adds := changes[it.ty.TypeName].adds
		counts[it] = len(e.calls("UpdateResource", it.ty.TypeName))
		err := e.patchSpec(it.u, adds)
		for _, f := range slices.Sorted(maps.Keys(adds)) {
			if err == nil {
				break
			}
			err = e.patchSpec(it.u, map[string]any{f: adds[f]})
		}
		if err != nil {
			t.Errorf("%s: add an object with create-only values: %v", it.ty.TypeName, err)
			continue
		}
		added[it] = true
	}
	waitAll("added create-only values refused", time.Minute, func(it *item) error {
		if !added[it] {
			return nil
		}
		cur := &unstructured.Unstructured{}
		cur.SetGroupVersionKind(it.u.GroupVersionKind())
		if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(it.u), cur); err != nil {
			return err
		}
		if s, msg := condition(cur, ackv1alpha1.ConditionTypeTerminal); s != "True" || !strings.Contains(msg, "create-only") {
			return fmt.Errorf("terminal=%q: %s", s, msg)
		}
		return nil
	})
	for it := range added {
		if n := len(e.calls("UpdateResource", it.ty.TypeName)) - counts[it]; n != 0 {
			t.Errorf("%s: %d update(s) sent for an added create-only value", it.ty.TypeName, n)
		}
	}
	t.Logf("%d kinds had an added create-only value refused", len(added))
	// The delete reaches Cloud Control and the object goes.
	for _, it := range items {
		if it.bad || it.ty.NeverDelete {
			continue
		}
		if err := e.c.Delete(e.ctx, it.u.DeepCopy()); err != nil {
			t.Errorf("%s: delete: %v", it.ty.TypeName, err)
			it.bad = true
		}
	}
	waitAll("deleted", 3*time.Minute, func(it *item) error {
		if it.ty.NeverDelete {
			return nil
		}
		cur := &unstructured.Unstructured{}
		cur.SetGroupVersionKind(it.u.GroupVersionKind())
		err := e.c.Get(e.ctx, client.ObjectKeyFromObject(it.u), cur)
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("object still there (err %v)", err)
		}
		if _, ok := it.store.Model(it.id); ok {
			return fmt.Errorf("the fake still has %q", it.id)
		}
		return nil
	})
	return len(items)
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

func jsonRound(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// exampleSpec is the smallest spec the kind's CRD accepts: every required
// field, at the least value its schema allows. Secret references get a
// Secret each, returned to be made first.
func exampleSpec(t *testing.T, root string, ty *registry.Type, name string) (map[string]any, []client.Object) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "cloudcontrol", "config", ty.CRDFile()))
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(b, &crd); err != nil {
		t.Fatalf("%s: %v", ty.TypeName, err)
	}
	specSchema := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	spec, _ := synth(&specSchema, "spec").(map[string]any)
	if spec == nil {
		spec = map[string]any{}
	}
	// A required ID property with a reference (the overlay) is no longer
	// required by the CRD on its own; the example gives the ID itself.
	required := map[string]bool{}
	for _, r := range ty.Schema().Required {
		required["/properties/"+r] = true
	}
	for _, ref := range ty.References {
		if _, ok := spec[ref.Field]; !ok && required[ref.Property] {
			p := specSchema.Properties[ref.Field]
			spec[ref.Field] = synth(&p, "spec."+ref.Field)
		}
	}
	// A primary identifier inside an object is the caller's to give, even
	// where the schema does not require it (a refresh schedule's ID).
	readOnly := ty.Schema().Sets().ReadOnly
	for _, p := range ty.Schema().PrimaryIdentifierNames() {
		if !strings.Contains(p, "/") || readOnly.Covers(cfn.Pointer(p)) {
			continue
		}
		node, parent := specSchema, spec
		fields := ty.Schema().FieldPath(strings.Split(p, "/"))
		for i, f := range fields {
			node = node.Properties[f]
			if _, ok := parent[f]; !ok {
				parent[f] = synth(&node, "spec."+strings.Join(fields[:i+1], "."))
			}
			if i < len(fields)-1 {
				parent = parent[f].(map[string]any)
			}
		}
	}
	var secrets []client.Object
	for i, p := range ty.SecretPaths() {
		fields := ty.Schema().FieldPath(p)
		parent := spec
		for _, f := range fields[:len(fields)-1] {
			next, _ := parent[f].(map[string]any)
			if next == nil {
				parent = nil
				break
			}
			parent = next
		}
		leaf := fields[len(fields)-1]
		if parent == nil {
			continue
		}
		if _, ok := parent[leaf]; !ok {
			continue
		}
		sn := fmt.Sprintf("%s-secret-%d", name, i)
		parent[leaf] = map[string]any{"name": sn, "key": "value"}
		secrets = append(secrets, secret(sn, map[string]string{"value": "not-a-real-secret"}))
	}
	return spec, secrets
}

// synth is the least value a structural schema node accepts.
func synth(p *apiextv1.JSONSchemaProps, path string) any {
	if len(p.Enum) > 0 {
		var v any
		_ = json.Unmarshal(p.Enum[0].Raw, &v)
		return v
	}
	switch p.Type {
	case "object":
		out := map[string]any{}
		if len(p.Properties) == 0 {
			if p.AdditionalProperties != nil && p.AdditionalProperties.Schema != nil {
				out["example"] = synth(p.AdditionalProperties.Schema, path+".example")
			}
			return out
		}
		req := append([]string(nil), p.Required...)
		sort.Strings(req)
		for _, k := range req {
			c := p.Properties[k]
			out[k] = synth(&c, path+"."+k)
		}
		return out
	case "array":
		n := int64(1)
		if p.MinItems != nil && *p.MinItems > n {
			n = *p.MinItems
		}
		var out []any
		for i := int64(0); i < n; i++ {
			var v any = map[string]any{}
			if p.Items != nil && p.Items.Schema != nil {
				v = synth(p.Items.Schema, fmt.Sprintf("%s[%d]", path, i))
			}
			if s, ok := v.(string); ok && i > 0 && len(p.Items.Schema.Enum) == 0 {
				v = fmt.Sprintf("%s%d", s, i)
			}
			out = append(out, v)
		}
		return out
	case "integer", "number":
		v := 1.0
		if p.Minimum != nil {
			v = *p.Minimum
			if p.ExclusiveMinimum {
				v++
			}
		}
		if p.Maximum != nil && v > *p.Maximum {
			v = *p.Maximum
		}
		if p.Type == "integer" {
			return int64(v)
		}
		return v
	case "boolean":
		return true
	case "string":
		s := "e2e" + strings.ReplaceAll(strings.ToLower(path[strings.LastIndex(path, ".")+1:]), "[", "")
		s = strings.ReplaceAll(s, "]", "")
		if p.Format == "date-time" {
			s = "2026-01-01T00:00:00Z"
		}
		if p.MinLength != nil {
			for int64(len(s)) < *p.MinLength {
				s += "x"
			}
		}
		if p.MaxLength != nil && int64(len(s)) > *p.MaxLength {
			s = s[:*p.MaxLength]
		}
		return s
	}
	// Free-form (x-kubernetes-preserve-unknown-fields): an empty object.
	if p.XPreserveUnknownFields != nil && *p.XPreserveUnknownFields {
		return map[string]any{}
	}
	return "e2e"
}
