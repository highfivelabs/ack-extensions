// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Package ackmirrors holds a minimal mirror of ACK's ACM Certificate
// (acm.services.k8s.aws/v1alpha1), reduced to what ListenerCertificate's
// certificateRef reads, so that acm-controller is not a Go module here (as
// services/elasticache/pkg/ackmirrors does for SNS). It is outside apis/ so
// that controller-gen makes no CRD for it.
package ackmirrors

import (
	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Certificate mirrors ACK's acm Certificate.
type Certificate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            CertificateStatus `json:"status,omitempty"`
}

// CertificateStatus has the status fields a reference reads.
type CertificateStatus struct {
	ACKResourceMetadata *ackv1alpha1.ResourceMetadata `json:"ackResourceMetadata,omitempty"`
	Conditions          []*ackv1alpha1.Condition      `json:"conditions"`
}

// DeepCopyObject implements runtime.Object.
func (in *Certificate) DeepCopyObject() runtime.Object {
	out := *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	return &out
}

// AddToScheme registers the mirror under ACK's group and version.
func AddToScheme(s *runtime.Scheme) error {
	gv := schema.GroupVersion{Group: "acm.services.k8s.aws", Version: "v1alpha1"}
	s.AddKnownTypes(gv, &Certificate{})
	metav1.AddToGroupVersion(s, gv)
	return nil
}
