// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func adoptingVPC(name, id, policy string) *unstructured.Unstructured {
	u := objOf("AWS::EC2::VPC", name, map[string]any{})
	u.SetAnnotations(map[string]string{
		ackv1alpha1.AnnotationAdoptionPolicy: policy,
		ackv1alpha1.AnnotationAdoptionFields: fmt.Sprintf(`{"identifier": %q}`, id),
	})
	return u
}

func TestAdoptedVPCMissing(t *testing.T) {
	if target(t) == "real" {
		t.Skip("out-of-band deletion is tested on the fake")
	}
	e := start(t, "VPC.ec2")
	ec := ec2.NewFromConfig(e.moto)
	vpc, err := ec.CreateVpc(e.ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.52.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	id := aws.ToString(vpc.Vpc.VpcId)
	u := adoptingVPC("missing-vpc", id, "adopt")
	if err := e.c.Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	got := e.waitSynced(t, u)
	if current, _, _ := unstructured.NestedString(got.Object, "status", "vpcId"); current != id {
		t.Fatalf("before deletion status.vpcId = %q, want %q", current, id)
	}
	if _, err := ec.DeleteVpc(e.ctx, &ec2.DeleteVpcInput{VpcId: &id}); err != nil {
		t.Fatal(err)
	}

	eventually(t, 20*time.Second, "adopted VPC reports its disappearance", func() error {
		got := e.get(t, u)
		ready, msg := condition(got, ackv1alpha1.ConditionTypeReady)
		synced, _ := condition(got, ackv1alpha1.ConditionTypeResourceSynced)
		current, _, _ := unstructured.NestedString(got.Object, "status", "vpcId")
		anchor, _, _ := unstructured.NestedString(got.Object, "status", "cloudControl", "identifier")
		if ready != "False" || synced != "False" || !strings.Contains(msg, "not found") ||
			!strings.Contains(msg, id) || current != "" || anchor != id {
			return fmt.Errorf("Ready=%s Synced=%s message=%q vpcId=%q identifier=%q", ready, synced, msg, current, anchor)
		}
		return nil
	})
	if calls := e.calls("CreateResource", "AWS::EC2::VPC"); len(calls) != 0 {
		t.Fatalf("recreated the missing adopted VPC: %v", calls)
	}
	if err := e.c.Delete(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	e.waitGone(t, u)
}

func TestAdoptionRefusesACKOwner(t *testing.T) {
	if target(t) == "real" {
		t.Skip("on the fakes only: it runs ACK's controller")
	}
	e := start(t, "VPC.ec2")
	startACKEC2(t, e, otherNS)
	ack := ackObj("VPC", "existing-ack-owner", map[string]any{"cidrBlocks": []any{"10.53.0.0/16"}})
	ack.SetNamespace(otherNS)
	id := ackCreate(t, e, ack, "vpcID")

	assertRefused := func(t *testing.T, u *unstructured.Unstructured) {
		t.Helper()
		if err := e.c.Create(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, "adoption reports the ACK owner", func() error {
			got := e.get(t, u)
			ready, msg := condition(got, ackv1alpha1.ConditionTypeReady)
			_, reason := conditionReason(got, ackv1alpha1.ConditionTypeReady)
			if ready != "False" || reason != "ACKOwnerConflict" ||
				!strings.Contains(msg, otherNS+"/"+ack.GetName()) || !strings.Contains(msg, "retain") ||
				got.GetAnnotations()[ackv1alpha1.AnnotationAdopted] == "true" || len(got.GetFinalizers()) != 0 {
				return fmt.Errorf("Ready=%s message=%q annotations=%v finalizers=%v", ready, msg, got.GetAnnotations(), got.GetFinalizers())
			}
			return nil
		})
	}
	for _, policy := range []string{"adopt", "adopt-or-create"} {
		t.Run(policy, func(t *testing.T) {
			assertRefused(t, adoptingVPC(policy, id, policy))
		})
	}
	if t.Failed() {
		return
	}

	// Setting retain alone leaves ACK free to reconcile. The pending
	// adoption can take over once ACK's object has gone.
	if err := e.update(t, ack, func(o *unstructured.Unstructured) {
		a := o.GetAnnotations()
		if a == nil {
			a = map[string]string{}
		}
		a[ackv1alpha1.AnnotationDeletionPolicy] = "retain"
		o.SetAnnotations(a)
	}); err != nil {
		t.Fatal(err)
	}
	withRetain := adoptingVPC("with-retain", id, "adopt")
	assertRefused(t, withRetain)
	for _, refused := range []*unstructured.Unstructured{adoptingVPC("adopt-or-create", id, "adopt-or-create"), withRetain} {
		if err := e.c.Delete(e.ctx, refused); err != nil {
			t.Fatal(err)
		}
		e.waitGone(t, refused)
	}
	for _, action := range []string{"CreateResource", "UpdateResource", "DeleteResource"} {
		if calls := e.calls(action, "AWS::EC2::VPC"); len(calls) != 0 {
			t.Fatalf("a refused adoption sent %s: %v", action, calls)
		}
	}
	if err := e.c.Delete(e.ctx, ack); err != nil {
		t.Fatal(err)
	}
	e.waitGone(t, ack)
	got := e.waitSynced(t, adoptingVPC("adopt", id, "adopt"))
	if got.GetAnnotations()[ackv1alpha1.AnnotationAdopted] != "true" {
		t.Fatalf("adoption did not resume: %v", got.GetAnnotations())
	}
}

func TestAdoptedVPCReportsNewACKOwner(t *testing.T) {
	if target(t) == "real" {
		t.Skip("on the fakes only: simulates an ACK owner")
	}
	e := start(t, "VPC.ec2")
	ec := ec2.NewFromConfig(e.moto)
	vpc, err := ec.CreateVpc(e.ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.54.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	id := aws.ToString(vpc.Vpc.VpcId)
	// Install the ACK CRD before adoption so the only change is the new owner.
	if err := e.c.Create(e.ctx, standInCRD("ec2.services.k8s.aws", "VPC", "vpcs")); err != nil {
		t.Fatal(err)
	}
	u := adoptingVPC("adopted-vpc", id, "adopt")
	if err := e.c.Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	e.waitSynced(t, u)

	ack := ackObj("VPC", "new-ack-owner", nil)
	ack.SetNamespace(otherNS)
	if err := e.c.Create(e.ctx, ack); err != nil {
		t.Fatal(err)
	}
	e.setSynced(t, ack, "vpcID", id)
	eventually(t, 20*time.Second, "adopted VPC reports the new ACK owner", func() error {
		got := e.get(t, u)
		ready, reason := conditionReason(got, ackv1alpha1.ConditionTypeReady)
		_, msg := condition(got, ackv1alpha1.ConditionTypeReady)
		identifier, _, _ := unstructured.NestedString(got.Object, "status", "cloudControl", "identifier")
		if ready != "False" || reason != "ACKOwnerConflict" || !strings.Contains(msg, otherNS+"/"+ack.GetName()) || identifier != id {
			return fmt.Errorf("Ready=%s reason=%s message=%q identifier=%q", ready, reason, msg, identifier)
		}
		return nil
	})
	if err := e.c.Delete(e.ctx, ack); err != nil {
		t.Fatal(err)
	}
	e.waitSynced(t, u)
}
