// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"errors"
	"strings"
	"testing"

	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// nestedAPI shows a user without its password, and takes updates that finish
// later with outcome.
type nestedAPI struct {
	CloudControlAPI
	patches []string
	outcome cctypes.OperationStatus
}

func (a *nestedAPI) GetResource(context.Context, *cloudcontrol.GetResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error) {
	return &cloudcontrol.GetResourceOutput{ResourceDescription: &cctypes.ResourceDescription{
		Identifier: aws.String("d-1"), Properties: aws.String(`{"User":{"Name":"a"}}`),
	}}, nil
}

func (a *nestedAPI) UpdateResource(_ context.Context, in *cloudcontrol.UpdateResourceInput, _ ...func(*cloudcontrol.Options)) (*cloudcontrol.UpdateResourceOutput, error) {
	a.patches = append(a.patches, aws.ToString(in.PatchDocument))
	return &cloudcontrol.UpdateResourceOutput{ProgressEvent: &cctypes.ProgressEvent{
		RequestToken: aws.String("t"), Operation: cctypes.OperationUpdate, OperationStatus: cctypes.OperationStatusInProgress,
	}}, nil
}

func (a *nestedAPI) GetResourceRequestStatus(context.Context, *cloudcontrol.GetResourceRequestStatusInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceRequestStatusOutput, error) {
	return &cloudcontrol.GetResourceRequestStatusOutput{ProgressEvent: &cctypes.ProgressEvent{
		RequestToken: aws.String("t"), Operation: cctypes.OperationUpdate, OperationStatus: a.outcome,
		ErrorCode: cctypes.HandlerErrorCodeInvalidRequest,
	}}, nil
}

func TestNestedWriteOnlyIsSentWhenItChanges(t *testing.T) {
	s, err := cfn.Parse([]byte(`{
	  "typeName": "AWS::Test::Thing",
	  "properties": {"User": {"type": "object", "properties": {"Name": {"type": "string"}, "Password": {"type": "string"}}}},
	  "writeOnlyProperties": ["/properties/User/Password"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	ty := registry.ByTypeName("AWS::GuardDuty::Detector")
	api := &nestedAPI{}
	m := &manager{t: ty, s: s, cfg: ackcfg.Config{FeatureGates: ackfeaturegate.GetDefaultFeatureGates()}, api: api}
	// An object from before the digest: managed, with an identifier.
	desired := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{}}}
	desired.setIdentifier("d-1")
	desired.u.SetFinalizers([]string{(&descriptor{t: ty}).finalizer()})
	spec := func(password string) {
		desired.setSpec(map[string]any{"user": map[string]any{"name": "a", "password": password}})
	}
	password := func(r *resource) any {
		u, _ := r.spec()["user"].(map[string]any)
		return u["password"]
	}
	read := func() (*resource, error) {
		t.Helper()
		found, err := m.ReadOne(context.Background(), desired)
		r := found.(*resource)
		desired.SetStatus(r)
		return r, err
	}
	mustRead := func() *resource {
		t.Helper()
		r, err := read()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	spec("one")
	first := mustRead()
	digest := first.nestedDigest()
	if password(first) != "one" || !strings.HasPrefix(digest, digestScheme+":") || strings.Contains(digest, "one") {
		t.Fatalf("upgrade: want the value recorded and no difference; spec %v, digest %q", first.spec(), digest)
	}
	if mustRead().nestedDigest() != digest {
		t.Fatal("an unchanged object got a new digest")
	}

	spec("two")
	changed := mustRead()
	if password(changed) != nil || changed.nestedDigest() != digest {
		t.Fatalf("the change was not seen: spec %v", changed.spec())
	}
	out, err := m.Update(context.Background(), desired, changed, nil)
	if err == nil || len(api.patches) != 1 || !strings.Contains(api.patches[0], `"Password":"two"`) {
		t.Fatalf("the change was not sent: %v, %v", api.patches, err)
	}
	desired.SetStatus(out.(*resource))

	// The request fails later: the change is not reported as made.
	api.outcome = cctypes.OperationStatusFailed
	failed, err := read()
	if err == nil || failed.nestedDigest() != digest {
		t.Fatalf("failed update: digest %q, want the old one back; err %v", failed.nestedDigest(), err)
	}
	retry := mustRead()
	if password(retry) != nil {
		t.Fatalf("the failed change is reported as made: %v", retry.spec())
	}
	out, _ = m.Update(context.Background(), desired, retry, nil)
	desired.SetStatus(out.(*resource))

	api.outcome = cctypes.OperationStatusSuccess
	done := mustRead()
	if password(done) != "two" || done.nestedDigest() == digest {
		t.Fatalf("after success: spec %v, digest %q", done.spec(), done.nestedDigest())
	}
	if _, _, ok := done.previousDigests(); ok {
		t.Error("the previous digests were kept")
	}
}

func TestPatchRefusesAnAddedCreateOnlyValue(t *testing.T) {
	s, err := cfn.Parse([]byte(`{
	  "typeName": "AWS::Test::Thing",
	  "properties": {
	    "Config": {"type": "object", "properties": {"A": {"type": "object", "properties": {"Id": {"type": "string"}, "N": {"type": "integer"}}}, "N": {"type": "integer"}}},
	    "Nodes": {"type": "array", "items": {"type": "object", "properties": {"Id": {"type": "string"}}}}
	  },
	  "createOnlyProperties": ["/properties/Config/A/Id", "/properties/Nodes/*/Id"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	obj := func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	added := obj("A", obj("Id", "x", "N", 1.0))
	node := func(id string) any { return obj("Id", id) }
	for _, c := range []struct {
		name              string
		desired, observed map[string]any
		refused           bool
	}{
		{"an object added to one that is there", obj("Config", added), obj("Config", obj("N", 1.0)), true},
		{"the whole property added", obj("Config", added), obj(), true},
		{"a value beside it changes", obj("Config", obj("A", obj("Id", "x", "N", 2.0))), obj("Config", added), false},
		{"an added object without one", obj("Config", obj("A", obj("N", 1.0))), obj("Config", obj()), false},
		{"a new element of a list", obj("Nodes", []any{node("x"), node("y")}), obj("Nodes", []any{node("x")}), false},
		{"a list added", obj("Nodes", []any{node("x")}), obj(), true},
	} {
		ops, err := Patch(s, c.desired, c.observed, false)
		var co *CreateOnlyChange
		if errors.As(err, &co) != c.refused || c.refused && len(ops) != 0 {
			t.Errorf("%s: ops %v, err %v, want refused=%v", c.name, ops, err, c.refused)
		}
	}
}

func TestNestedWriteOnlyDigestInput(t *testing.T) {
	s, err := cfn.Parse([]byte(`{
	  "typeName": "AWS::Test::Thing",
	  "properties": {"User": {"type": "object", "properties": {"Name": {"type": "string"}, "Password": {"type": "string"}}}},
	  "writeOnlyProperties": ["/properties/User/Password"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	ty := registry.ByTypeName("AWS::GuardDuty::Detector")
	gates := ackfeaturegate.GetDefaultFeatureGates()
	gates[ackfeaturegate.IgnoreFieldDrift] = ackfeaturegate.Feature{Enabled: true}
	m := &manager{t: ty, s: s, cfg: ackcfg.Config{FeatureGates: gates}}
	input := func(name, password string, ignored string) string {
		r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{}}}
		r.setSpec(map[string]any{"user": map[string]any{"name": name, "password": password}})
		if ignored != "" {
			r.u.SetAnnotations(map[string]string{"services.k8s.aws/ignore-field-drift": ignored})
		}
		return string(m.nestedWriteOnlyInput(r))
	}
	if input("declared", "p", "spec.user.name") != input("observed", "p", "spec.user.name") {
		t.Error("an ignored field changes the input, so Update and ReadOne would disagree")
	}
	if input("a", "p", "spec.user.password") != "{}" {
		t.Error("an ignored write-only value is still in the input")
	}
	d := m.newDigest([]byte("x"))
	if !m.recorded(d) || !digestMatches(d, []byte("x")) || digestMatches(d, []byte("y")) || digestMatches(d, []byte("y")) {
		t.Error("the digest does not tell the inputs apart")
	}
	s.WriteOnlyProperties = append(s.WriteOnlyProperties, "/properties/User/Name")
	if m.recorded(d) {
		t.Error("a digest over other paths must be recorded again, not compared")
	}
}
