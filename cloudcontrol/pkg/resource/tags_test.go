// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"testing"

	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

func tag(k, v string) map[string]any { return map[string]any{"Key": k, "Value": v} }

// A type's tags are a set by key, whatever the schema's insertionOrder
// says: AWS::EC2::TransitGatewayPeeringAttachment's Tags leave
// insertionOrder out (so true), and a reordering alone must be no change.
// A changed value still is one.
func TestTagOrderIsNoChange(t *testing.T) {
	s := registry.ByTypeName("AWS::EC2::TransitGatewayPeeringAttachment").Schema()
	observed := map[string]any{"Id": "tgw-attach-1", "Tags": []any{tag("a", "1"), tag("b", "2")}}

	ops, err := Patch(s, map[string]any{"Tags": []any{tag("b", "2"), tag("a", "1")}}, observed, false)
	if err != nil || len(ops) != 0 {
		t.Errorf("reordered tags: ops %s, err %v; want none", js(ops), err)
	}
	ops, err = Patch(s, map[string]any{"Tags": []any{tag("b", "3"), tag("a", "1")}}, observed, false)
	if err != nil || len(ops) != 1 || ops[0].Path != "/Tags" {
		t.Errorf("changed tag value: ops %s, err %v; want one replace /Tags", js(ops), err)
	}

	ty := registry.ByTypeName("AWS::EC2::TransitGatewayPeeringAttachment")
	spec := func(tags ...any) *resource {
		return &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"tags": []any(tags)},
		}}}
	}
	ftag := func(k, v string) map[string]any { return map[string]any{"key": k, "value": v} }
	d := &descriptor{t: ty}
	if delta := d.Delta(spec(ftag("b", "2"), ftag("a", "1")), spec(ftag("a", "1"), ftag("b", "2"))); len(delta.Differences) != 0 {
		t.Errorf("reordered tags: delta %v; want none", delta.Differences)
	}
	if delta := d.Delta(spec(ftag("b", "3"), ftag("a", "1")), spec(ftag("a", "1"), ftag("b", "2"))); len(delta.Differences) != 1 {
		t.Errorf("changed tag value: delta %v; want one difference", delta.Differences)
	}
}

// ACK's default tags (--resource-tags) come as a map; EnsureTags appends
// them in key order, so every reconcile builds the same desired list.
func TestEnsureTagsKeyOrder(t *testing.T) {
	ty := registry.ByTypeName("AWS::EC2::TransitGatewayPeeringAttachment")
	cfg := ackcfg.Config{ResourceTags: []string{"e=5", "c=3", "a=1", "d=4", "b=2"}}
	m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), cfg: cfg}
	for i := 0; i < 50; i++ {
		r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"tags": []any{map[string]any{"key": "z", "value": "0"}}},
		}}}
		if err := m.EnsureTags(context.Background(), r, acktypes.ServiceControllerMetadata{ServiceAlias: "cloudcontrol"}); err != nil {
			t.Fatal(err)
		}
		var keys string
		for _, tg := range r.spec()["tags"].([]any) {
			keys += tg.(map[string]any)["key"].(string)
		}
		if keys != "zabcde" {
			t.Fatalf("run %d: tag keys in order %q, want %q (the object's own, then the defaults by key)", i, keys, "zabcde")
		}
	}
}

// An adopted resource's tags are the server's until the object lists them:
// the default tags are laid over what AWS holds, not used as the whole
// list (BND-509: the adoption's spec patch can be refused, or the resource
// has no tags of its own).
func TestAdoptedResourceWithUnlistedTags(t *testing.T) {
	ty := registry.ByTypeName("AWS::EC2::VPC")
	m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), cfg: ackcfg.Config{ResourceTags: []string{"a=1"}}}
	d := &descriptor{t: ty}
	tag := func(k, v string) any { return map[string]any{"key": k, "value": v} }
	object := func(adopt bool, spec map[string]any) *resource {
		r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{"spec": spec}}}
		if adopt {
			r.u.SetAnnotations(map[string]string{"services.k8s.aws/adoption-policy": "adopt"})
		}
		if err := m.EnsureTags(context.Background(), r, acktypes.ServiceControllerMetadata{ServiceAlias: "cloudcontrol"}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	tags := func(r *resource) map[string]any {
		out := map[string]any{}
		list, _ := r.spec()["tags"].([]any)
		for _, x := range list {
			tm := x.(map[string]any)
			out[tm["key"].(string)] = tm["value"]
		}
		return out
	}

	desired := object(true, map[string]any{})
	if v, ok := desired.spec()["tags"]; ok {
		t.Fatalf("spec got tags %v before AWS's were read", v)
	}
	server := object(false, map[string]any{})
	server.setSpec(map[string]any{"tags": []any{tag("team", "x"), tag("a", "0")}})
	if delta := d.Delta(desired, server); !delta.DifferentAt("Spec.tags") {
		t.Errorf("a default tag AWS holds with another value: delta %v", delta.Differences)
	}
	if got := tags(desired.withServerTags(server)); len(got) != 2 || got["team"] != "x" || got["a"] != "1" {
		t.Errorf("tags to send: %v, want AWS's with the default over them", got)
	}
	server.setSpec(map[string]any{"tags": []any{tag("team", "x"), tag("a", "1")}})
	if delta := d.Delta(desired, server); delta.DifferentAt("Spec") {
		t.Errorf("tags already there: delta %v", delta.Differences)
	}
	// Carried through the runtime's copies.
	if got := tags(desired.DeepCopy().(*resource).withServerTags(server)); got["team"] != "x" {
		t.Errorf("a copy lost the pending defaults: %v", got)
	}

	// Listed tags are the object's, adopted or not; so are a new object's.
	if got := tags(object(true, map[string]any{"tags": []any{tag("z", "9")}})); len(got) != 2 {
		t.Errorf("an adopted object's listed tags get the defaults: %v", got)
	}
	if got := tags(object(false, map[string]any{})); len(got) != 1 || got["a"] != "1" {
		t.Errorf("a new object's tags are %v, want the default", got)
	}
}
