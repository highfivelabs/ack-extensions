// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"strings"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcondition "github.com/aws-controllers-k8s/runtime/pkg/condition"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

type vpcRead struct {
	CloudControlAPI
	calls int
}

func (a *vpcRead) GetResource(_ context.Context, in *cloudcontrol.GetResourceInput, _ ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error) {
	a.calls++
	return &cloudcontrol.GetResourceOutput{ResourceDescription: &cctypes.ResourceDescription{
		Identifier: in.Identifier,
		Properties: aws.String(`{"VpcId":"vpc-1"}`),
	}}, nil
}

func TestACKOwnerConflict(t *testing.T) {
	for _, tc := range []struct {
		name, ownerNamespace, wantIdentifier string
		afterAdoption                        bool
	}{
		{name: "owner in another namespace", ownerNamespace: "other"},
		{name: "owner created after adoption", ownerNamespace: "env", afterAdoption: true, wantIdentifier: "vpc-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			ty := registry.ByTypeName("AWS::EC2::VPC")
			r := &resource{t: ty, u: &unstructured.Unstructured{}}
			r.u.SetNamespace("env")
			r.u.SetAnnotations(map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt"})
			// The runtime supplies this identifier from adoption-fields.
			r.setIdentifier("vpc-1")
			api := &vpcRead{}
			c := fake.NewClientBuilder().Build()
			m := &manager{t: ty, s: ty.Schema(), api: api, reader: c}
			owner := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "ec2.services.k8s.aws/v1alpha1",
				"kind":       "VPC",
				"status":     map[string]any{"vpcID": "vpc-1"},
			}}
			owner.SetName("ack-owner")
			owner.SetNamespace(tc.ownerNamespace)
			if tc.afterAdoption {
				latest, err := m.ReadOne(ctx, r)
				if err != nil {
					t.Fatalf("initial adoption read: %v", err)
				}
				r = latest.(*resource)
				d := &descriptor{t: ty}
				d.MarkManaged(r)
				d.MarkAdopted(r)
			}
			if err := c.Create(ctx, owner); err != nil {
				t.Fatal(err)
			}

			readsBeforeConflict := api.calls
			latest, err := m.ReadOne(ctx, r)
			if err == nil || !strings.Contains(err.Error(), tc.ownerNamespace+"/ack-owner") {
				t.Fatalf("read with an ACK owner: %v, want a conflict naming the owner", err)
			}
			if synced := ackcondition.Synced(latest); synced == nil || synced.Status != corev1.ConditionFalse || aws.ToString(synced.Reason) != "ACKOwnerConflict" {
				t.Errorf("synced condition = %+v, want False with reason ACKOwnerConflict", synced)
			}
			if got := latest.(*resource).identifier(); got != tc.wantIdentifier {
				t.Errorf("identifier = %q, want %q", got, tc.wantIdentifier)
			}
			if api.calls != readsBeforeConflict {
				t.Error("read Cloud Control while the ACK owner existed")
			}

			if tc.afterAdoption {
				blockedDelete, err := m.Delete(ctx, r)
				if err == nil || !strings.Contains(err.Error(), tc.ownerNamespace+"/ack-owner") {
					t.Fatalf("delete with an ACK owner: %v, want a conflict naming the owner", err)
				}
				ready := ackcondition.Ready(blockedDelete)
				if ready == nil || ready.Status != corev1.ConditionFalse || aws.ToString(ready.Reason) != "ACKOwnerConflict" {
					t.Errorf("Ready on delete = %+v, want False with reason ACKOwnerConflict", ready)
				}
				if err := c.Delete(ctx, owner); err != nil {
					t.Fatal(err)
				}
				// ACK clears the previous conditions before the next reconcile.
				ackcondition.Clear(latest)
				resumed, err := m.ReadOne(ctx, latest)
				if err != nil {
					t.Fatalf("read after the ACK owner was removed: %v", err)
				}
				if got := resumed.(*resource).identifier(); got != "vpc-1" || api.calls != readsBeforeConflict+1 {
					t.Errorf("after the conflict clears: identifier = %q, reads = %d", got, api.calls)
				}
			}
		})
	}
}

func TestACKIdentifierFieldsCoverReplacements(t *testing.T) {
	for _, ty := range registry.Types {
		if ty.ReplacesACK != "" && ackIdentifierFields[ty.ReplacesACK] == "" {
			t.Errorf("%s replaces %s but has no ACK status identifier mapping", ty.TypeName, ty.ReplacesACK)
		}
	}
}

// A refresh schedule's identifier has a part inside an object: it is read
// from the spec and from adoption-fields like any other.
func TestNestedIdentifier(t *testing.T) {
	ty := registry.ByTypeName("AWS::QuickSight::RefreshSchedule")
	m := &manager{t: ty, s: ty.Schema()}
	const want = "111111111111|data|daily"
	r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"awsAccountId": "111111111111", "dataSetId": "data",
		"schedule": map[string]any{"scheduleId": "daily"},
	}}}}
	if got := m.identifierFromSpec(r); got != want {
		t.Errorf("from the spec: %q, want %q", got, want)
	}
	r = &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"schedule": map[string]any{"refreshType": "FULL_REFRESH"},
	}}}}
	if got := m.identifierFromSpec(r); got != "" {
		t.Errorf("without it: %q, want none", got)
	}
	fields := map[string]string{"awsAccountId": "111111111111", "dataSetId": "data"}
	if err := r.PopulateResourceFromAnnotation(fields); err == nil || !strings.Contains(err.Error(), "schedule.scheduleId") {
		t.Errorf("adoption-fields without it: %v", err)
	}
	fields["schedule.scheduleId"] = "daily"
	if err := r.PopulateResourceFromAnnotation(fields); err != nil {
		t.Fatal(err)
	}
	if r.identifier() != want || m.identifierFromSpec(r) != want {
		t.Errorf("adopted: identifier %q, spec %v", r.identifier(), r.spec())
	}
	if v, _, _ := unstructured.NestedString(r.spec(), "schedule", "refreshType"); v != "FULL_REFRESH" {
		t.Error("the rest of the object is lost")
	}
}
