// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// A property with a write-only value nested in it is the object's only while
// AWS shows everything else the object asks for.
func TestKeepNestedWriteOnly(t *testing.T) {
	s, err := cfn.Parse([]byte(`{
	  "typeName": "AWS::Test::Thing",
	  "properties": {"Rules": {"type": "array", "insertionOrder": false, "items": {
	    "type": "object", "properties": {"Port": {"type": "integer"}, "Secret": {"type": "string"}}}}},
	  "writeOnlyProperties": ["/properties/Rules/*/Secret"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	m := &manager{t: &registry.Type{}, s: s}
	rule := func(port int, secret bool) []any {
		r := map[string]any{"port": int64(port)}
		if secret {
			r["secret"] = "s"
		}
		return []any{r}
	}
	for _, c := range []struct {
		name     string
		observed any
		keep     bool
	}{
		{"AWS shows what the object asks for", []any{map[string]any{"Port": float64(443)}}, true},
		{"AWS shows another value", []any{map[string]any{"Port": float64(80)}}, false},
		{"AWS shows nothing", nil, false},
	} {
		props := map[string]any{}
		if c.observed != nil {
			props["Rules"] = c.observed
		}
		spec := map[string]any{}
		m.keepNestedWriteOnly(spec, map[string]any{"rules": rule(443, true)}, props, false)
		if _, kept := spec["rules"]; kept != c.keep {
			t.Errorf("%s: kept=%v, want %v", c.name, kept, c.keep)
		}
	}
}

// A create-only property stays the object's whatever AWS answers: nothing
// could be sent for it.
func TestKeepNestedWriteOnlyCreateOnly(t *testing.T) {
	s, err := cfn.Parse([]byte(`{
	  "typeName": "AWS::Test::Thing",
	  "properties": {"Source": {"type": "object", "properties": {"Bucket": {"type": "string"}, "Secret": {"type": "string"}}}},
	  "createOnlyProperties": ["/properties/Source"],
	  "writeOnlyProperties": ["/properties/Source/Secret"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	m := &manager{t: &registry.Type{}, s: s}
	spec := map[string]any{}
	m.keepNestedWriteOnly(spec, map[string]any{"source": map[string]any{"bucket": "a", "secret": "s"}}, map[string]any{}, false)
	if _, kept := spec["source"]; !kept {
		t.Error("a create-only property AWS omits must stay the object's")
	}
}

type writeOnlyReader struct {
	CloudControlAPI
}

func (writeOnlyReader) GetResource(context.Context, *cloudcontrol.GetResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error) {
	return &cloudcontrol.GetResourceOutput{ResourceDescription: &cctypes.ResourceDescription{
		Identifier: aws.String("d-1"), Properties: aws.String(`{"Enable":true}`),
	}}, nil
}

func TestAdoptionBaselinesWriteOnlyDigest(t *testing.T) {
	s, err := cfn.Parse([]byte(`{
	  "typeName": "AWS::Test::Thing",
	  "properties": {"Enable": {"type": "boolean"}, "Password": {"type": "string"}},
	  "writeOnlyProperties": ["/properties/Password"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	ty := registry.ByTypeName("AWS::GuardDuty::Detector")
	gates := ackfeaturegate.GetDefaultFeatureGates()
	m := &manager{t: ty, s: s, cfg: ackcfg.Config{FeatureGates: gates}, api: writeOnlyReader{}}
	desired := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{}}}
	desired.setIdentifier("d-1")
	desired.setSpec(map[string]any{"enable": true, "password": "initial"})
	desired.u.SetAnnotations(map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt-or-create"})
	read := func() *resource {
		t.Helper()
		found, err := m.ReadOne(context.Background(), desired)
		if err != nil {
			t.Fatal(err)
		}
		return found.(*resource)
	}

	baseline := read()
	if baseline.digest() == "" || baseline.spec()["password"] != "initial" {
		t.Fatalf("existing resource did not baseline its write-only value: digest %q, spec %v", baseline.digest(), baseline.spec())
	}
	desired.SetStatus(baseline)
	desired.u.SetAnnotations(map[string]string{ackv1alpha1.AnnotationAdopted: "true"})
	desired.setSpec(map[string]any{"enable": true, "password": "rotated"})
	if next := read(); next.spec()["password"] != nil || next.digest() != baseline.digest() {
		t.Fatalf("rotation was not detected: digest %q, spec %v", next.digest(), next.spec())
	}
}
