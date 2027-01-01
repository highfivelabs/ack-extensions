// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"fmt"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/test/fake"
	"github.com/highfivelabs/ack-extensions/pkg/test/awsemulator"
)

// The kinds with a top-level write-only property beside a property that holds
// both a write-only and a create-only value: a change to the first alone is
// sent, and the create-only value is not taken for one to add.
func TestTopLevelWriteOnlyChangeOnSchemaFake(t *testing.T) {
	if target(t) == "real" || awsemulator.Selected(t) {
		t.Skip("the schema fake only")
	}
	cases := []struct {
		typeName      string
		spec, changed map[string]any
	}{{
		typeName: "AWS::Batch::ComputeEnvironment",
		spec: map[string]any{
			"type":         "MANAGED",
			"updatePolicy": map[string]any{"jobExecutionTimeoutMinutes": int64(30)},
			"computeResources": map[string]any{
				"type": "SPOT", "maxvCpus": int64(4), "subnets": []any{"subnet-1"},
				"spotIamFleetRole": "fleet", "updateToLatestImageVersion": true,
			},
		},
		changed: map[string]any{"updatePolicy": map[string]any{"jobExecutionTimeoutMinutes": int64(60)}},
	}, {
		typeName: "AWS::Glue::Table",
		spec: map[string]any{
			"catalogId": "111122223333", "databaseName": "db",
			"openTableFormatInput": map[string]any{"icebergInput": map[string]any{"version": "1"}},
			"tableInput":           map[string]any{"name": "t"},
		},
		changed: map[string]any{"openTableFormatInput": map[string]any{"icebergInput": map[string]any{"version": "2"}}},
	}}
	var refs []string
	for _, c := range cases {
		refs = append(refs, registry.ByTypeName(c.typeName).Ref())
	}
	e := startWith(t, nil, nil, refs...)
	srv, ok := e.cc.(*fake.Server)
	if !ok {
		t.Fatalf("the call log is a %T, not the fake", e.cc)
	}
	for i, c := range cases {
		ty := registry.ByTypeName(c.typeName)
		store, ok := srv.Backend(c.typeName).(*fake.SchemaStore)
		if !ok {
			t.Fatalf("%s is not on the schema fake", c.typeName)
		}
		u := &unstructured.Unstructured{Object: map[string]any{"spec": runtime.DeepCopyJSON(c.spec)}}
		u.SetGroupVersionKind(ty.GVK())
		u.SetNamespace(envNS)
		u.SetName(fmt.Sprintf("beside-%d", i))
		if err := e.c.Create(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		got := e.waitSynced(t, u)
		id, _, _ := unstructured.NestedString(got.Object, "status", "cloudControl", "identifier")
		if err := e.patchSpec(u, c.changed); err != nil {
			t.Fatal(err)
		}
		eventually(t, time.Minute, c.typeName+" updated", func() error {
			cur := &unstructured.Unstructured{}
			cur.SetGroupVersionKind(ty.GVK())
			if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(u), cur); err != nil {
				return err
			}
			if s, msg := condition(cur, ackv1alpha1.ConditionTypeTerminal); s == "True" {
				return fmt.Errorf("terminal: %s", msg)
			}
			if len(e.calls("UpdateResource", c.typeName)) == 0 {
				return fmt.Errorf("no update yet")
			}
			if s, msg := condition(cur, ackv1alpha1.ConditionTypeResourceSynced); s != "True" {
				return fmt.Errorf("synced=%q: %s", s, msg)
			}
			return nil
		})
		// Later resyncs send nothing more.
		time.Sleep(12 * time.Second)
		calls := e.calls("UpdateResource", c.typeName)
		if len(calls) != 1 {
			t.Errorf("%s: %d updates for one change: %v", c.typeName, len(calls), calls)
		}
		model, _ := store.Model(id)
		t.Logf("%s: sent %s, now %s", c.typeName, calls[0].Body, js(model))
	}
}
