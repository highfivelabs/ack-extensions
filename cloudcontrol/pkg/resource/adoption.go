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

// checkACKOwner stops reconciliation while an upstream ACK object owns
// the resource. The retain annotation leaves ACK reconciliation enabled.
func (m *manager) checkACKOwner(ctx context.Context, r *resource, id string) error {
	gk := schema.ParseGroupKind(m.t.ReplacesACK)
	field := ackIdentifierFields[m.t.ReplacesACK]
	if field == "" || m.reader == nil {
		return ackOwnerBlocked(r, "ACKOwnerCheckFailed", fmt.Errorf("cannot check ACK ownership for %s: no identifier mapping or Kubernetes reader", gk))
	}
	objects := &unstructured.UnstructuredList{}
	objects.SetGroupVersionKind(schema.GroupVersionKind{Group: gk.Group, Version: "v1alpha1", Kind: gk.Kind + "List"})
	err := m.reader.List(ctx, objects)
	if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
		return nil // The upstream CRD is absent.
	}
	if err != nil {
		return ackOwnerBlocked(r, "ACKOwnerCheckFailed", fmt.Errorf("cannot check ACK ownership for %s: %w", gk, err))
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
		return ackOwnerBlocked(r, "ACKOwnerConflict", fmt.Errorf(
			"cannot reconcile %s while ACK %s %s/%s exists; set services.k8s.aws/deletion-policy=retain on the ACK object and remove it first",
			id, gk.Kind, obj.GetNamespace(), obj.GetName()))
	}
	return nil
}

func ackOwnerBlocked(r *resource, reason string, err error) error {
	// The runtime supplies a tentative identifier during adoption. Preserve
	// a managed object's identifier so it can resume using the same resource.
	if !(&descriptor{t: r.t}).IsManaged(r) {
		r.setIdentifier("")
	}
	message := err.Error()
	ackcondition.SetSynced(r, corev1.ConditionFalse, &message, &reason)
	// The runtime derives Ready from Synced during normal sync. Its delete
	// path persists the returned conditions directly.
	ackcondition.SetReady(r, corev1.ConditionFalse, &message, &reason)
	return err
}

func (m *manager) adoptedResourceMissing(r *resource, id string) error {
	return m.missing(r, "ResourceNotFound", fmt.Errorf("adopted Cloud Control %s %q was not found", m.t.TypeName, id))
}

// resourceEnded is the read of a resource this object made that is gone,
// for a type that can end by itself (registry.Type.EndsItself). Making it
// again would start, and bill, a new one each time it ends.
func (m *manager) resourceEnded(r *resource, id string) error {
	why := ""
	if q := r.request(); q.Operation == "CREATE" && q.ErrorCode != "" {
		why = fmt.Sprintf(" (its create failed: %s: %s)", q.ErrorCode, q.Message)
	}
	return m.missing(r, "ResourceEnded", fmt.Errorf(
		"%s %q ended or was deleted%s, and is not made again: to start a new one, delete this object and create it again", m.t.TypeName, id, why))
}

// missing records a resource that is gone and must not be made again.
func (m *manager) missing(r *resource, reason string, err error) error {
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
	message := err.Error()
	ackcondition.SetSynced(r, corev1.ConditionFalse, &message, &reason)
	// ACK's NotFound sentinel discards latest on an adoption, and otherwise
	// makes the resource. A regular error keeps the conditions and writes
	// status without creating anything.
	return err
}
