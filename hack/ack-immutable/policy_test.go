// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// The install's create-only admission policies (BND-507) against a real API
// server. The expected cases come from docs/immutable-create-only.md and the
// ec2 hook patch, not from the policies, so a field the generator drops
// fails here. Each kind has a stand-in CRD that keeps any field.
package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"
)

const (
	policyFile = "../../config/admission/create-only.yaml"
	tableFile  = "../../docs/immutable-create-only.md"
)

// lists are the guarded fields that are lists of strings: AWS may answer them
// in another order.
var lists = map[string]bool{
	"ec2.Instance.securityGroups": true, "eks.FargateProfile.subnets": true,
	"rds.DBProxy.vpcSubnetIDs": true,
}

// rebuilt are objects and lists of objects the released controllers write back
// from AWS's answer in another shape: guarding one would refuse the
// controller's own write.
var rebuilt = []string{
	"ec2.FlowLog.destinationOptions", "ec2.Instance.cpuOptions", "ec2.Instance.launchTemplate",
	"ec2.Instance.networkInterfaces", "eks.Capability.configuration.argoCD.awsIDC",
	"eks.Cluster.outpostConfig", "eks.FargateProfile.selectors",
	"lambda.EventSourceMapping.selfManagedEventSource",
}

type kindID struct{ service, kind string }

func (k kindID) plural() string {
	p := strings.ToLower(k.kind)
	switch {
	case p == "dhcpoptions":
		return p
	case strings.HasSuffix(p, "s"):
		return p + "es"
	case strings.HasSuffix(p, "y") && !strings.HasSuffix(p, "ay") && !strings.HasSuffix(p, "ey"):
		return strings.TrimSuffix(p, "y") + "ies"
	}
	return p + "s"
}

// expected is every create-only field the table marks, with whether AWS
// stores it in lower case, and the fields the ec2 hook patch refuses.
func expected(t *testing.T) map[kindID]map[string]bool {
	t.Helper()
	out := map[kindID]map[string]bool{}
	add := func(k kindID, field string, lower bool) {
		if out[k] == nil {
			out[k] = map[string]bool{}
		}
		out[k][field] = out[k][field] || lower
	}
	raw, err := os.ReadFile(tableFile)
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile("(?m)^\\| (\\w+) \\| (\\w+) \\| `[^`]*` \\| `([^`]+)` \\| (marked[^|]*) \\|$")
	for _, m := range row.FindAllStringSubmatch(string(raw), -1) {
		add(kindID{m[1], m[2]}, m[3], strings.Contains(m[4], "any case"))
	}
	if len(out) < 20 {
		t.Fatalf("%s: only %d kinds with marked fields", tableFile, len(out))
	}
	// The ec2 hook patch also refuses these; VPC.instanceTenancy is only
	// conditionally create-only, so the table does not mark it.
	add(kindID{"ec2", "VPC"}, "instanceTenancy", false)
	return out
}

func load(t *testing.T) (policies []*admissionv1.ValidatingAdmissionPolicy, bindings map[string]*admissionv1.ValidatingAdmissionPolicyBinding) {
	t.Helper()
	raw, err := os.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	bindings = map[string]*admissionv1.ValidatingAdmissionPolicyBinding{}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var meta metav1.TypeMeta
		if err := yaml.Unmarshal([]byte(doc), &meta); err != nil {
			t.Fatal(err)
		}
		switch meta.Kind {
		case "ValidatingAdmissionPolicy":
			p := &admissionv1.ValidatingAdmissionPolicy{}
			if err := yaml.UnmarshalStrict([]byte(doc), p); err != nil {
				t.Fatal(err)
			}
			policies = append(policies, p)
		case "ValidatingAdmissionPolicyBinding":
			b := &admissionv1.ValidatingAdmissionPolicyBinding{}
			if err := yaml.UnmarshalStrict([]byte(doc), b); err != nil {
				t.Fatal(err)
			}
			bindings[b.Spec.PolicyName] = b
		default:
			t.Fatalf("%s: a %q document", policyFile, meta.Kind)
		}
	}
	return policies, bindings
}

func standIn(k kindID) *apiextensionsv1.CustomResourceDefinition {
	group := k.service + ".services.k8s.aws"
	preserve := true
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: k.plural() + "." + group},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: group,
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: k.plural(), Kind: k.kind},
			Scope: apiextensionsv1.NamespaceScoped,
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name: "v1alpha1", Served: true, Storage: true,
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
					Type: "object", XPreserveUnknownFields: &preserve,
				}},
			}},
		},
	}
}

type api struct {
	t *testing.T
	c client.Client
	n int
}

// create makes an object of the kind with the spec; fields are dotted paths.
func (a *api) create(k kindID, fields map[string]any, finalizers ...string) *unstructured.Unstructured {
	a.t.Helper()
	a.n++
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"other": "x"}}}
	u.SetAPIVersion(k.service + ".services.k8s.aws/v1alpha1")
	u.SetKind(k.kind)
	u.SetNamespace("default")
	u.SetName("o" + strconv.Itoa(a.n))
	u.SetFinalizers(finalizers)
	for f, v := range fields {
		set(a.t, u, f, v)
	}
	if err := a.c.Create(context.Background(), u); err != nil {
		a.t.Fatalf("%v: create: %v", k, err)
	}
	return u
}

func set(t *testing.T, u *unstructured.Unstructured, field string, v any) {
	t.Helper()
	path := append([]string{"spec"}, strings.Split(field, ".")...)
	if v == nil {
		unstructured.RemoveNestedField(u.Object, path...)
		return
	}
	if err := unstructured.SetNestedField(u.Object, v, path...); err != nil {
		t.Fatal(err)
	}
}

// update tries the change on a copy of the object.
func (a *api) update(u *unstructured.Unstructured, fields map[string]any) error {
	a.t.Helper()
	c := u.DeepCopy()
	for f, v := range fields {
		set(a.t, c, f, v)
	}
	return a.c.Update(context.Background(), c, client.DryRunAll)
}

func (a *api) refused(u *unstructured.Unstructured, field string, change map[string]any) {
	a.t.Helper()
	err := a.update(u, change)
	if err == nil || !strings.Contains(err.Error(), "spec."+field) {
		a.t.Errorf("%s %v: want a refusal naming spec.%s, got %v", u.GetKind(), change, field, err)
	}
}

func (a *api) accepted(u *unstructured.Unstructured, change map[string]any) {
	a.t.Helper()
	if err := a.update(u, change); err != nil {
		a.t.Errorf("%s %v: want it accepted, got %v", u.GetKind(), change, err)
	}
}

func TestCreateOnlyPolicies(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; run through task test")
	}
	want := expected(t)
	policies, bindings := load(t)
	ref := func(name string) map[string]any { return map[string]any{"from": map[string]any{"name": name}} }
	ec2 := func(kind string) kindID { return kindID{"ec2", kind} }

	kinds := make([]kindID, 0, len(want))
	for k := range want {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(i, j int) bool {
		return kinds[i].service+kinds[i].kind < kinds[j].service+kinds[j].kind
	})
	if len(policies) != len(kinds) {
		t.Errorf("%d policies, want one for each of %d kinds", len(policies), len(kinds))
	}
	var crds []*apiextensionsv1.CustomResourceDefinition
	for _, k := range kinds {
		crds = append(crds, standIn(k))
	}
	env := &envtest.Environment{CRDs: crds}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("envtest: %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, p := range policies {
		b := bindings[p.Name]
		if b == nil || len(b.Spec.ValidationActions) != 1 || b.Spec.ValidationActions[0] != admissionv1.Deny {
			t.Fatalf("%s: want a binding that denies", p.Name)
		}
		for _, o := range []client.Object{p.DeepCopy(), b.DeepCopy()} {
			if err := c.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
	}
	a := &api{t: t, c: c}

	for _, k := range kinds {
		fields := make([]string, 0, len(want[k]))
		for f := range want[k] {
			fields = append(fields, f)
		}
		sort.Strings(fields)
		// The API server takes a moment to enforce a new policy.
		probe := a.create(k, map[string]any{fields[0]: "a"})
		deadline := time.Now().Add(30 * time.Second)
		for a.update(probe, map[string]any{fields[0]: "b"}) == nil && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		for _, f := range fields {
			if lists[k.service+"."+k.kind+"."+f] {
				l := a.create(k, map[string]any{f: []any{"a", "b"}})
				a.refused(l, f, map[string]any{f: []any{"a", "c"}})
				a.refused(l, f, map[string]any{f: []any{"a"}})
				a.accepted(l, map[string]any{f: []any{"b", "a"}})
				continue
			}
			set1 := a.create(k, map[string]any{f: "Abc"})
			a.refused(set1, f, map[string]any{f: "other"})
			a.accepted(set1, map[string]any{"other": "y"})
			if want[k][f] {
				// AWS stores it in one case and the controller writes that back;
				// the manifest, applied again, still has the user's.
				a.accepted(set1, map[string]any{f: "abc"})
				a.accepted(a.create(k, map[string]any{f: "abc"}), map[string]any{f: "Abc"})
			} else {
				a.refused(set1, f, map[string]any{f: "abc"})
			}
			// A value the controller fills in later (late initialization).
			a.accepted(a.create(k, nil), map[string]any{f: "a"})
		}
	}

	for _, r := range rebuilt {
		p := strings.SplitN(r, ".", 3)
		if want[kindID{p[0], p[1]}][p[2]] {
			t.Errorf("%s is guarded, and the controller rewrites it", r)
		}
	}
	for _, p := range policies {
		if p.Labels["aws.hfl.dev/policy"] != "create-only" || bindings[p.Name].Labels["aws.hfl.dev/policy"] != "create-only" {
			t.Errorf("%s: want the label that removes them all", p.Name)
		}
	}

	// A reference never lands in the ID field, so it has its own rule.
	byRef := a.create(ec2("RouteTable"), map[string]any{"vpcRef": ref("one")})
	a.refused(byRef, "vpcRef", map[string]any{"vpcRef": ref("two")})
	a.accepted(byRef, map[string]any{"other": "y"})
	// Swapping between the ID and the reference could move it unseen.
	a.refused(byRef, "vpcRef", map[string]any{"vpcRef": nil, "vpcID": "vpc-2"})
	byID := a.create(ec2("RouteTable"), map[string]any{"vpcID": "vpc-1"})
	a.refused(byID, "vpcID", map[string]any{"vpcID": nil, "vpcRef": ref("two")})
	a.refused(a.create(ec2("Subnet"), map[string]any{"vpcRef": ref("one")}), "vpcRef", map[string]any{"vpcRef": ref("two")})

	// The controller can still finish a deletion.
	gone := a.create(ec2("Subnet"), map[string]any{"cidrBlock": "a"}, "example.com/hold")
	if err := c.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(gone), gone); err != nil {
		t.Fatal(err)
	}
	a.accepted(gone, map[string]any{"cidrBlock": "b"})

	raw, err := os.ReadFile(filepath.Join(filepath.Dir(policyFile), "kustomization.yaml"))
	if err != nil || !strings.Contains(string(raw), "create-only.yaml") {
		t.Errorf("config/admission/kustomization.yaml does not install create-only.yaml (%v)", err)
	}
}
