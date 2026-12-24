// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestPatchNeverTouchesReadOnlyOrCreateOnly(t *testing.T) {
	s := registry.ByTypeName("AWS::EC2::TransitGatewayRouteTable").Schema()
	desired := map[string]any{"TransitGatewayId": "tgw-1", "Tags": []any{map[string]any{"Key": "a", "Value": "2"}}}
	observed := map[string]any{"TransitGatewayId": "tgw-1", "TransitGatewayRouteTableId": "tgw-rtb-1", "Tags": []any{map[string]any{"Key": "a", "Value": "1"}}}
	ops, err := Patch(s, desired, observed, false)
	if err != nil {
		t.Fatal(err)
	}
	if js(ops) != `[{"op":"replace","path":"/Tags","value":[{"Key":"a","Value":"2"}]}]` {
		t.Errorf("ops %s", js(ops))
	}
	// A create-only difference is an error, not an op.
	desired["TransitGatewayId"] = "tgw-2"
	_, err = Patch(s, desired, observed, false)
	var co *CreateOnlyChange
	if !errors.As(err, &co) || co.Property != "TransitGatewayId" {
		t.Errorf("want a CreateOnlyChange, got %v", err)
	}
}

func TestPatchUnorderedAndMerge(t *testing.T) {
	s := registry.ByTypeName("AWS::GuardDuty::Detector").Schema()
	observed := map[string]any{
		"Id": "d", "Enable": true,
		"DataSources": map[string]any{"S3Logs": map[string]any{"Enable": true}, "Kubernetes": map[string]any{"AuditLogs": map[string]any{"Enable": true}}},
		"Features":    []any{map[string]any{"Name": "B", "Status": "ENABLED"}, map[string]any{"Name": "A", "Status": "ENABLED"}},
	}
	desired := map[string]any{
		"Enable":      true,
		"DataSources": map[string]any{"S3Logs": map[string]any{"Enable": false}},
		"Features":    []any{map[string]any{"Name": "A", "Status": "ENABLED"}, map[string]any{"Name": "B", "Status": "ENABLED"}},
	}
	ops, err := Patch(s, desired, observed, false)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"op":"replace","path":"/DataSources","value":{"Kubernetes":{"AuditLogs":{"Enable":true}},"S3Logs":{"Enable":false}}}]`
	if js(ops) != want {
		t.Errorf("ops %s\nwant %s", js(ops), want)
	}
}

// Switching a oneOf object to another alternative sends that one alone.
func TestPatchSwitchesAlternative(t *testing.T) {
	s := registry.ByTypeName("AWS::Redshift::ScheduledAction").Schema()
	observed := map[string]any{"ScheduledActionName": "a", "TargetAction": map[string]any{"PauseCluster": map[string]any{"ClusterIdentifier": "c"}}}
	desired := map[string]any{"ScheduledActionName": "a", "TargetAction": map[string]any{"ResumeCluster": map[string]any{"ClusterIdentifier": "c"}}}
	ops, err := Patch(s, desired, observed, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"op":"replace","path":"/TargetAction","value":{"ResumeCluster":{"ClusterIdentifier":"c"}}}]`; js(ops) != want {
		t.Errorf("ops %s\nwant %s", js(ops), want)
	}
}

// A budget's filter expression takes one operator: changing it sends the new
// one alone.
func TestPatchReplacesBudgetFilterWhole(t *testing.T) {
	s := registry.ByTypeName("AWS::Budgets::Budget").Schema()
	budget := func(filter map[string]any) map[string]any {
		return map[string]any{"Budget": map[string]any{"BudgetType": "COST", "TimeUnit": "MONTHLY", "FilterExpression": filter}}
	}
	leaf := map[string]any{"Key": "SERVICE", "Values": []any{"x"}}
	ops, err := Patch(s, budget(map[string]any{"Tags": leaf}), budget(map[string]any{"Dimensions": leaf}), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := js(ops); strings.Contains(got, "Dimensions") || !strings.Contains(got, "Tags") {
		t.Errorf("ops %s", got)
	}
}

// A rotation rule switches form whole, and rotateImmediatelyOnUpdate goes
// with every update.
func TestPatchRotationSchedule(t *testing.T) {
	s := registry.ByTypeName("AWS::SecretsManager::RotationSchedule").Schema()
	desired := map[string]any{"SecretId": "s", "RotateImmediatelyOnUpdate": false, "RotationRules": map[string]any{"ScheduleExpression": "rate(10 days)"}}
	observed := map[string]any{"SecretId": "s", "RotationRules": map[string]any{"AutomaticallyAfterDays": 30}}
	ops, err := Patch(s, desired, observed, false)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"op":"replace","path":"/RotationRules","value":{"ScheduleExpression":"rate(10 days)"}},{"op":"add","path":"/RotateImmediatelyOnUpdate","value":false}]`
	if js(ops) != want {
		t.Errorf("ops %s\nwant %s", js(ops), want)
	}
}

func TestPatchWriteOnly(t *testing.T) {
	s := registry.ByTypeName("AWS::IAM::SAMLProvider").Schema()
	desired := map[string]any{"Name": "x", "SamlMetadataDocument": "m", "AddPrivateKey": "secret"}
	observed := map[string]any{"Name": "x", "SamlMetadataDocument": "m", "Arn": "arn"}
	ops, err := Patch(s, desired, observed, true)
	if err != nil {
		t.Fatal(err)
	}
	// AddPrivateKey is write-only and create-only: never patched.
	if len(ops) != 0 {
		t.Errorf("ops %s", js(ops))
	}
}

func TestToken(t *testing.T) {
	ty := registry.ByTypeName("AWS::IAM::SAMLProvider")
	r := (&descriptor{t: ty}).ResourceFromRuntimeObject((&descriptor{t: ty}).EmptyRuntimeObject()).(*resource)
	r.u.SetUID("u1")
	a, b := token(r, "create", []byte("x")), token(r, "create", []byte("x"))
	if a != b || len(a) != 64 {
		t.Errorf("tokens %q %q", a, b)
	}
	r.setRequest(request{Token: "t1", Status: "FAILED"})
	if token(r, "create", []byte("x")) == a {
		t.Errorf("a retry after a failure must get a new token")
	}
	// The same patch as an earlier update that succeeded (a drift put
	// back) is a new request, not a replay of the old one.
	r.setRequest(request{Token: "t2", Operation: "UPDATE", Status: "SUCCESS"})
	u1 := token(r, "update", []byte("p"))
	r.setRequest(request{Token: "t3", Operation: "UPDATE", Status: "SUCCESS"})
	if u2 := token(r, "update", []byte("p")); u2 == u1 {
		t.Errorf("the same patch after another successful update got the old token")
	}
	// A request retried while its status still holds the one before is
	// the same request.
	if token(r, "update", []byte("p")) != token(r, "update", []byte("p")) {
		t.Errorf("a retry of the same request got a new token")
	}
}

// Every write-only property of a bot goes with an edit to anything else:
// its update handler may delete a locale the desired state lacks.
func TestBotUpdateKeepsItsLocales(t *testing.T) {
	s := registry.ByTypeName("AWS::Lex::Bot").Schema()
	desired := map[string]any{"Description": "new"}
	for _, ptr := range s.WriteOnlyProperties {
		desired[strings.TrimPrefix(ptr, "/properties/")] = "declared"
	}
	ops, err := Patch(s, desired, map[string]any{"Description": "old"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1+len(s.WriteOnlyProperties) {
		t.Errorf("%d operations, want the description and the %d write-only properties: %v", len(ops), len(s.WriteOnlyProperties), ops)
	}
	// Nothing to change, nothing to send.
	if ops, err = Patch(s, desired, map[string]any{"Description": "new"}, false); err != nil || len(ops) != 0 {
		t.Errorf("unchanged: %v, %v", ops, err)
	}
}

// AWS rewrites some values as the type's schema says. A create-only one it
// rewrote was refused as a change, which left the object terminal once made;
// another was sent again on every resync.
func TestRewrittenValuesAreNoChange(t *testing.T) {
	const vmc = "arn:aws:odb:us-east-1:111111111111:"
	for _, c := range []struct {
		typ           string
		declared, aws map[string]any
		terminal      bool
	}{
		{typ: "AWS::Neptune::DBCluster", declared: map[string]any{"DBClusterIdentifier": "MyCluster"}, aws: map[string]any{"DBClusterIdentifier": "mycluster"}},
		{typ: "AWS::Neptune::DBCluster", declared: map[string]any{"DBClusterIdentifier": "MyCluster"}, aws: map[string]any{"DBClusterIdentifier": "other"}, terminal: true},
		{typ: "AWS::Cassandra::Type",
			declared: map[string]any{"Fields": []any{map[string]any{"FieldName": "a", "FieldType": "TEXT"}}},
			aws:      map[string]any{"Fields": []any{map[string]any{"FieldName": "a", "FieldType": "text"}}}},
		{typ: "AWS::Cassandra::Type",
			declared: map[string]any{"Fields": []any{map[string]any{"FieldName": "a", "FieldType": "TEXT"}}},
			aws:      map[string]any{"Fields": []any{map[string]any{"FieldName": "a", "FieldType": "int"}}}, terminal: true},
		{typ: "AWS::ODB::CloudVmCluster",
			declared: map[string]any{"OdbNetworkId": vmc + "odb-network/n-1", "CloudExadataInfrastructureId": vmc + "cloud-exadata-infrastructure/e-1"},
			aws:      map[string]any{"OdbNetworkId": "n-1", "CloudExadataInfrastructureId": "e-1"}},
		{typ: "AWS::EC2::IPAMPool", declared: map[string]any{"AddressFamily": "IPv4"}, aws: map[string]any{"AddressFamily": "ipv4"}},
	} {
		ops, err := Patch(registry.ByTypeName(c.typ).Schema(), c.declared, c.aws, false)
		if (err != nil) != c.terminal || len(ops) != 0 {
			t.Errorf("%s: declared %v, AWS %v: operations %v, error %v", c.typ, c.declared, c.aws, ops, err)
		}
	}
}

// A bot taken on without its locales is not updated: AWS does not return
// them, and the update could remove them. One made without any, or taken on
// with them, is.
func TestAdoptedBotNeedsItsLocales(t *testing.T) {
	ty := registry.ByTypeName("AWS::Lex::Bot")
	bot := func(description string, locales bool, annotations map[string]string) *resource {
		spec := map[string]any{"name": "b", "description": description}
		if locales {
			spec["botLocales"] = []any{map[string]any{"localeId": "en_US", "nluConfidenceThreshold": 0.4}}
		}
		r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{"spec": spec}}}
		r.u.SetAnnotations(annotations)
		r.setIdentifier("BOT1")
		return r
	}
	adopted := map[string]string{ackv1alpha1.AnnotationAdopted: "true"}
	adopting := map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt"}
	madeHere := bot("new", false, adopting)
	(&descriptor{t: ty}).MarkManaged(madeHere)
	writeOnly := bot("old", false, adopted)
	writeOnly.u.Object["spec"].(map[string]any)["autoBuildBotLocales"] = true
	for name, c := range map[string]struct {
		desired *resource
		sent    int
	}{
		"made here, policy kept":                  {madeHere, 1},
		"adopted, only a write-only value edited": {writeOnly, 0},
		"adopted without them":                    {bot("new", false, adopted), 0},
		"adopting without them":                   {bot("new", false, adopting), 0},
		"adopted with them":                       {bot("new", true, adopted), 2},
		"made without them":                       {bot("new", false, nil), 1},
		"adopted, nothing to do":                  {bot("old", false, adopted), 0},
	} {
		api := &patches{}
		m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), api: api}
		latest := bot("old", false, nil)
		latest.setDigest("before")
		if name == "adopted, nothing to do" {
			latest.setDigest(emptyWriteOnlyDigest)
		}
		out, err := m.Update(context.Background(), c.desired, latest, nil)
		if len(api.ops) != c.sent {
			t.Errorf("%s: %d operations, want %d: %v", name, len(api.ops), c.sent, api.ops)
		}
		refused := c.sent == 0 && name != "adopted, nothing to do"
		if (err != nil) != refused {
			t.Errorf("%s: error %v", name, err)
		}
		if refused && !strings.Contains(fmt.Sprint(out.(*resource).u.Object["status"]), "spec.botLocales or spec.botFileS3Location") {
			t.Errorf("%s: the status does not say what to declare", name)
		}
		// A refused edit is not recorded as sent, so the next pass refuses too.
		if refused && out.(*resource).digest() != "before" {
			t.Errorf("%s: the digest of values never sent is stored", name)
		}
	}
}
