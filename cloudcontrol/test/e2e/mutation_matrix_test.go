// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

//go:build matrix

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/test/fake"
)

// TestMutationMatrix is the Cloud Control column of docs/mutation-matrix.md
// (BND-502). tests/immutable/cloudcontrol.sh runs it in a copy of the
// repository where the EC2 types below, which this repository does not
// serve, are generated as kinds. They run on the schema fake, so it measures
// the operator (admission, what the object says, what it sends), never what
// EC2 does with what it is sent.
func TestMutationMatrix(t *testing.T) {
	type change struct {
		class, property string
		value           any
	}
	kinds := []struct {
		kind    string
		create  map[string]any
		changes []change
	}{
		{"VPC.ec2", map[string]any{"CidrBlock": "10.0.0.0/16", "InstanceTenancy": "default", "EnableDnsSupport": true}, []change{
			{"in-place", "EnableDnsSupport", false},
			{"create-only", "CidrBlock", "10.1.0.0/16"},
			{"conditional", "InstanceTenancy", "dedicated"},
		}},
		{"Subnet.ec2", map[string]any{"VpcId": "vpc-a", "CidrBlock": "10.0.1.0/24", "MapPublicIpOnLaunch": false}, []change{
			{"in-place", "MapPublicIpOnLaunch", true},
			{"create-only", "CidrBlock", "10.0.2.0/24"},
		}},
		{"SecurityGroup.ec2", map[string]any{"VpcId": "vpc-a", "GroupName": "old", "GroupDescription": "a"}, []change{
			{"in-place", "SecurityGroupIngress", []any{map[string]any{cfn.FieldName("IpProtocol"): "tcp", cfn.FieldName("FromPort"): int64(443), cfn.FieldName("ToPort"): int64(443), cfn.FieldName("CidrIp"): "10.0.0.0/8"}}},
			{"create-only", "GroupDescription", "b"},
			{"name", "GroupName", "new"},
		}},
		{"RouteTable.ec2", map[string]any{"VpcId": "vpc-a"}, []change{
			{"create-only", "VpcId", "vpc-b"},
		}},
		{"NatGateway.ec2", map[string]any{"SubnetId": "subnet-a", "ConnectivityType": "private"}, []change{
			{"create-only", "SubnetId", "subnet-b"},
		}},
	}
	var names []string
	for _, k := range kinds {
		names = append(names, k.kind)
	}
	e := start(t, names...)
	srv := e.cc.(*fake.Server)

	out := &strings.Builder{}
	out.WriteString("| Kind | Class | Change | Admission | Object after | Cloud after | Outcome |\n")
	out.WriteString("| --- | --- | --- | --- | --- | --- | --- |\n")

	says := func(u *unstructured.Unstructured) string {
		var p []string
		for _, c := range []ackv1alpha1.ConditionType{ackv1alpha1.ConditionTypeReady, ackv1alpha1.ConditionTypeResourceSynced} {
			s, _ := condition(u, c)
			p = append(p, strings.TrimPrefix(string(c), "ACK.")+"="+s)
		}
		if s, msg := condition(u, ackv1alpha1.ConditionTypeTerminal); s == "True" {
			p = append(p, "Terminal: "+msg)
		}
		return strings.ReplaceAll(strings.Join(p, ", "), "|", "\\|")
	}
	get := func(u *unstructured.Unstructured) *unstructured.Unstructured {
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(u.GroupVersionKind())
		if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(u), got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	synced := func(u *unstructured.Unstructured) string {
		for end := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
			got := get(u)
			s, _ := condition(got, ackv1alpha1.ConditionTypeResourceSynced)
			id, _, _ := unstructured.NestedString(got.Object, "status", "cloudControl", "identifier")
			if s == "True" && id != "" {
				return id
			}
			if time.Now().After(end) {
				t.Fatalf("%s never synced: %s", u.GetName(), says(got))
			}
		}
	}
	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	// A JSON merge patch of one spec field; the admission answer.
	patch := func(u *unstructured.Unstructured, field string, v any) string {
		b := js(map[string]any{"spec": map[string]any{field: v}})
		if err := e.c.Patch(e.ctx, u.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(b))); err != nil {
			msg := err.Error()
			return "refused: " + msg[strings.LastIndex(msg, "is invalid:")+len("is invalid: "):]
		}
		return "accepted"
	}

	n := 0
	mk := func(ref string, create map[string]any) (*registry.Type, *unstructured.Unstructured, *fake.SchemaStore, map[string]string) {
		n++
		ty := registry.ByRef(ref)
		fields, _ := cfn.Names(ty.Schema().Properties)
		spec := map[string]any{}
		for k, v := range create {
			spec[fields.ToField[k]] = v
		}
		u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		u.SetGroupVersionKind(ty.GVK())
		u.SetNamespace(envNS)
		u.SetName(fmt.Sprintf("m%d", n))
		if err := e.c.Create(e.ctx, u.DeepCopy()); err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		return ty, u, srv.Backend(ty.TypeName).(*fake.SchemaStore), fields.ToField
	}
	cloudValue := func(store *fake.SchemaStore, id, property string) string {
		m, ok := store.Model(id)
		if !ok {
			return "gone"
		}
		return js(m[property])
	}

	for _, k := range kinds {
		for _, c := range k.changes {
			ty, u, store, field := mk(k.kind, k.create)
			id := synced(u)
			updates := len(e.calls("UpdateResource", ty.TypeName))
			before := cloudValue(store, id, c.property)
			admission := patch(u, field[c.property], c.value)
			time.Sleep(15 * time.Second)
			got := get(u)
			after := cloudValue(store, id, c.property)
			ready, _ := condition(got, ackv1alpha1.ConditionTypeReady)
			outcome := "not applied, reported"
			switch {
			case admission != "accepted":
				outcome = "refused at admission"
			case after != before && ready == "True":
				outcome = "applied by the fake"
			case ready == "True":
				outcome = "**silent false success**"
			}
			fmt.Fprintf(out, "| %s | %s | `%s` | %s | %s | `%s` → `%s` (%d UpdateResource) | %s |\n", ty.Kind, c.class, c.property,
				admission, says(got), before, after, len(e.calls("UpdateResource", ty.TypeName))-updates, outcome)
		}
	}

	// The same Subnet, the cloud changed underneath: what a rule on the spec
	// cannot see (a reference that resolves elsewhere is the same
	// comparison), and whether the reported state is read again.
	out.WriteString("\n| Case | Object after | Cloud after |\n| --- | --- | --- |\n")
	drift := func(label, property string, value any) {
		ty, u, store, _ := mk("Subnet.ec2", kinds[1].create)
		id := synced(u)
		cur, _ := store.Model(id)
		next, _ := store.Model(id)
		next[property] = value
		if err := store.Update(context.Background(), id, cur, next); err != nil {
			t.Fatal(err)
		}
		updates := len(e.calls("UpdateResource", ty.TypeName))
		time.Sleep(20 * time.Second)
		fmt.Fprintf(out, "| %s | %s | `%s` = `%s` (%d UpdateResource) |\n", label, says(get(u)), property,
			cloudValue(store, id, property), len(e.calls("UpdateResource", ty.TypeName))-updates)
	}
	drift("create-only value differs in AWS", "CidrBlock", "10.9.9.0/24")
	drift("in-place value changed in AWS", "MapPublicIpOnLaunch", true)

	// A handler that answers SUCCESS and changes nothing.
	ty, u, store, field := mk("Subnet.ec2", kinds[1].create)
	id := synced(u)
	srv.Register(ty.Schema(), ignores{store})
	updates := len(e.calls("UpdateResource", ty.TypeName))
	patch(u, field["MapPublicIpOnLaunch"], true)
	var seen []string
	for i := 0; i < 6; i++ {
		time.Sleep(5 * time.Second)
		s := says(get(u))
		if len(seen) == 0 || seen[len(seen)-1] != s {
			seen = append(seen, s)
		}
	}
	fmt.Fprintf(out, "| AWS answers SUCCESS and ignores the change | %s | `MapPublicIpOnLaunch` = `%s` (%d UpdateResource in 30s) |\n",
		strings.Join(seen, " then "), cloudValue(store, id, "MapPublicIpOnLaunch"), len(e.calls("UpdateResource", ty.TypeName))-updates)

	t.Log("\n" + out.String())
	if f := os.Getenv("MATRIX_OUT"); f != "" {
		if err := os.WriteFile(f, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// ignores is a backend whose updates succeed and change nothing.
type ignores struct{ *fake.SchemaStore }

func (ignores) Update(context.Context, string, map[string]any, map[string]any) error { return nil }
