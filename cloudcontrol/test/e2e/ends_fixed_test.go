// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/test/fake"
)

func (e *env) schemaStore(t *testing.T, typeName string) *fake.SchemaStore {
	t.Helper()
	srv, ok := e.cc.(*fake.Server)
	if !ok {
		t.Skip("runs on the schema fake only")
	}
	b, ok := srv.Backend(typeName).(*fake.SchemaStore)
	if !ok {
		t.Fatalf("%s is not on the schema fake", typeName)
	}
	return b
}

func object(typeName, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	u.SetGroupVersionKind(registry.ByTypeName(typeName).GVK())
	u.SetNamespace(envNS)
	u.SetName(name)
	return u
}

// An EMR cluster that ended (its last step done, or idle too long) is
// reported and not started again; deleting the object lets it go, and a new
// object starts a new one.
func TestEndedClusterIsNotStartedAgain(t *testing.T) {
	const typ = "AWS::EMR::Cluster"
	e := start(t, "Cluster.emr")
	store := e.schemaStore(t, typ)
	cluster := func() *unstructured.Unstructured {
		return object(typ, "nightly", map[string]any{
			"name": "nightly", "serviceRole": "emr-service", "jobFlowRole": "emr-nodes", "releaseLabel": "emr-7.5.0",
			"instances":             map[string]any{"keepJobFlowAliveWhenNoSteps": false},
			"autoTerminationPolicy": map[string]any{"idleTimeout": int64(3600)},
			"additionalInfo":        map[string]any{"note": "a"},
		})
	}
	u := cluster()
	if err := e.c.Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	id, _, _ := unstructured.NestedString(e.waitSynced(t, u).Object, "status", "cloudControl", "identifier")
	if id == "" {
		t.Fatal("no identifier")
	}
	if err := store.Delete(e.ctx, id); err != nil {
		t.Fatal(err)
	}
	ended := func() error {
		got := e.get(t, u)
		status, reason := conditionReason(got, ackv1alpha1.ConditionTypeResourceSynced)
		ready, msg := condition(got, ackv1alpha1.ConditionTypeReady)
		if status != "False" || reason != "ResourceEnded" || ready != "False" || !strings.Contains(msg, id) {
			return fmt.Errorf("Synced=%s (%s) Ready=%s: %s", status, reason, ready, msg)
		}
		return nil
	}
	eventually(t, 30*time.Second, "the ended cluster is reported", ended)
	// An edit does not start one either.
	if err := e.update(t, u, func(u *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(u.Object, int64(7200), "spec", "autoTerminationPolicy", "idleTimeout")
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Second)
	if err := ended(); err != nil {
		t.Errorf("later: %v", err)
	}
	if n := len(e.calls("CreateResource", typ)); n != 1 {
		t.Fatalf("%d creates, want 1: the ended cluster was started again", n)
	}
	if err := e.c.Delete(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	e.waitGone(t, u)
	u = cluster()
	if err := e.c.Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	e.waitSynced(t, u)
	if n := len(e.calls("CreateResource", typ)); n != 2 {
		t.Errorf("%d creates, want 2: a new object starts a new cluster", n)
	}
}

// A backup access point's policy is fixed when it is made and never
// returned. An edit is refused and named, and clears when it is put back.
func TestAccessPointPolicyEditIsRefused(t *testing.T) {
	const typ = "AWS::Backup::BackupAccessPoint"
	e := start(t, "BackupAccessPoint.backup")
	e.schemaStore(t, typ)
	policy := func(account string) map[string]any {
		return map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{
			"Effect": "Allow", "Action": "s3:GetObject", "Resource": "*",
			"Principal": map[string]any{"AWS": account},
		}}}
	}
	u := object(typ, "restore", map[string]any{
		"name": "restore", "recoveryPointArn": "arn:aws:backup:us-west-2:000000000000:recovery-point:1",
		"accessPointPolicy": policy("111111111111"),
	})
	if err := e.c.Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	e.waitSynced(t, u)
	set := func(p map[string]any) {
		t.Helper()
		if err := e.update(t, u, func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedMap(u.Object, p, "spec", "accessPointPolicy")
		}); err != nil {
			t.Fatal(err)
		}
	}
	set(policy("222222222222"))
	eventually(t, 30*time.Second, "the edit is refused", func() error {
		got := e.get(t, u)
		terminal, msg := condition(got, ackv1alpha1.ConditionTypeTerminal)
		synced, _ := condition(got, ackv1alpha1.ConditionTypeResourceSynced)
		if terminal != "True" || synced == "True" || !strings.Contains(msg, "spec.accessPointPolicy changed") {
			return fmt.Errorf("Terminal=%s Synced=%s: %s", terminal, synced, msg)
		}
		return nil
	})
	set(policy("111111111111"))
	eventually(t, 30*time.Second, "the value put back clears it", func() error {
		got := e.get(t, u)
		terminal, msg := condition(got, ackv1alpha1.ConditionTypeTerminal)
		if synced, _ := condition(got, ackv1alpha1.ConditionTypeResourceSynced); terminal == "True" || synced != "True" {
			return fmt.Errorf("Terminal=%s Synced=%s: %s", terminal, synced, msg)
		}
		return nil
	})
	if n := len(e.calls("UpdateResource", typ)); n != 0 {
		t.Errorf("%d updates, want none", n)
	}
}
