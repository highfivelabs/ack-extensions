// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"fmt"

	ackcondition "github.com/aws-controllers-k8s/runtime/pkg/condition"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
)

// ACK's identifiers come from status. The casing follows each ACK CRD,
// including the difference between its ID fields and our Id fields.
var ackIdentifierFields = map[string]string{
	"VPC.ec2.services.k8s.aws":           "vpcID",
	"Subnet.ec2.services.k8s.aws":        "subnetID",
	"SecurityGroup.ec2.services.k8s.aws": "id",
	"RouteTable.ec2.services.k8s.aws":    "routeTableID",
	"NATGateway.ec2.services.k8s.aws":    "natGatewayID",
}

// checkACKOwner refuses to take ownership while the upstream ACK object is
// present, even with retain set. Retain controls deletion, while ACK would
// still reconcile the resource as long as its object exists.
func (m *manager) checkACKOwner(ctx context.Context, r *resource, id string) error {
	gk := schema.ParseGroupKind(m.t.ReplacesACK)
	field := ackIdentifierFields[m.t.ReplacesACK]
	if field == "" || m.reader == nil {
		return adoptionBlocked(r, "ACKOwnerCheckFailed", fmt.Errorf("cannot check ACK ownership for %s: no identifier mapping or Kubernetes reader", gk))
	}
	objects := &unstructured.UnstructuredList{}
	objects.SetGroupVersionKind(schema.GroupVersionKind{Group: gk.Group, Version: "v1alpha1", Kind: gk.Kind + "List"})
	err := m.reader.List(ctx, objects, client.InNamespace(r.u.GetNamespace()))
	if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
		return nil // The upstream CRD is absent.
	}
	if err != nil {
		return adoptionBlocked(r, "ACKOwnerCheckFailed", fmt.Errorf("cannot check ACK ownership for %s: %w", gk, err))
	}
	for _, obj := range objects.Items {
		ownerID, _, _ := unstructured.NestedString(obj.Object, "status", field)
		if ownerID != id {
			continue
		}
		account, _, _ := unstructured.NestedString(obj.Object, "status", "ackResourceMetadata", "ownerAccountID")
		region, _, _ := unstructured.NestedString(obj.Object, "status", "ackResourceMetadata", "region")
		if (m.account != "" && account != "" && account != string(m.account)) ||
			(m.region != "" && region != "" && region != string(m.region)) {
			continue
		}
		return adoptionBlocked(r, "ACKOwnerConflict", fmt.Errorf(
			"cannot adopt %s while ACK %s %s/%s exists; set services.k8s.aws/deletion-policy=retain on the ACK object and remove it first",
			id, gk.Kind, obj.GetNamespace(), obj.GetName()))
	}
	return nil
}

func adoptionBlocked(r *resource, reason string, err error) error {
	// The identifier from adoption-fields has not been adopted yet.
	r.setIdentifier("")
	message := err.Error()
	ackcondition.SetSynced(r, corev1.ConditionFalse, &message, &reason)
	return err
}

func (m *manager) adoptedResourceMissing(r *resource, id string) error {
	// Keep the lookup key so future reads still target this resource, and
	// clear the observed fields so other objects cannot use stale outputs.
	names, _ := cfn.Names(m.s.Properties)
	readOnly := m.s.Sets().ReadOnly
	st := r.status()
	for property, field := range names.ToField {
		if readOnly.Has(cfn.Pointer(property)) {
			delete(st, field)
		}
	}
	r.setMetadata(m.account, m.region, "")
	err := fmt.Errorf("adopted Cloud Control %s %q was not found", m.t.TypeName, id)
	message := err.Error()
	reason := "ResourceNotFound"
	ackcondition.SetSynced(r, corev1.ConditionFalse, &message, &reason)
	// ACK's NotFound sentinel discards latest on an adoption. A regular
	// error keeps the conditions and writes status without creating anything.
	return err
}
