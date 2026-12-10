// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PermissionSpec is one statement of a Lambda function's resource-based
// policy (AddPermission): it lets a service or account invoke the
// function, as S3 notifications, an ALB target group, EventBridge rules
// and SNS subscriptions need. The fields after functionName and qualifier
// are those of ACK's own AddPermissionInput (lambda-controller v1.19.0,
// Alias.spec.permissions). Lambda cannot change a statement, so every
// field is immutable.
//
// +kubebuilder:validation:XValidation:rule="[has(self.functionName), has(self.functionRef)].filter(x, x).size() == 1",message="exactly one of functionName and functionRef must be set"
// +kubebuilder:validation:XValidation:rule="!(has(self.sourceARN) && has(self.targetGroupRef))",message="sourceARN and targetGroupRef cannot both be set"
// +kubebuilder:validation:XValidation:rule="has(self.targetGroupRef) == has(oldSelf.targetGroupRef)",message="targetGroupRef cannot be added or removed once set"
type PermissionSpec struct {
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	FunctionName *string `json:"functionName,omitempty"`
	// An ACK lambda.services.k8s.aws Function whose spec.name is the
	// function.
	FunctionRef *ackv1alpha1.AWSResourceReferenceWrapper `json:"functionRef,omitempty"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	Qualifier *string `json:"qualifier,omitempty"`
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9-_]+$`
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	StatementID *string `json:"statementID"`
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	Action *string `json:"action"`
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	Principal *string `json:"principal"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	SourceARN *string `json:"sourceARN,omitempty"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	TargetGroupRef *ackv1alpha1.AWSResourceReferenceWrapper `json:"targetGroupRef,omitempty"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	SourceAccount *string `json:"sourceAccount,omitempty"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	EventSourceToken *string `json:"eventSourceToken,omitempty"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	PrincipalOrgID *string `json:"principalOrgID,omitempty"`
	// +kubebuilder:validation:Enum=NONE;AWS_IAM
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="Value is immutable once set"
	FunctionURLAuthType *string `json:"functionURLAuthType,omitempty"`
}

// PermissionStatus defines the observed state of Permission.
type PermissionStatus struct {
	// +kubebuilder:validation:Optional
	ACKResourceMetadata *ackv1alpha1.ResourceMetadata `json:"ackResourceMetadata"`
	// +kubebuilder:validation:Optional
	Conditions []*ackv1alpha1.Condition `json:"conditions"`
	// The statement as Lambda stores it in the policy (GetPolicy), JSON.
	// +kubebuilder:validation:Optional
	Statement *string `json:"statement,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=aws;hfl,shortName=hfllambdapermission
// +kubebuilder:printcolumn:name="FUNCTION",type=string,JSONPath=`.spec.functionName`
// +kubebuilder:printcolumn:name="PRINCIPAL",type=string,JSONPath=`.spec.principal`
// +kubebuilder:printcolumn:name="SYNCED",type="string",priority=0,JSONPath=".status.conditions[?(@.type==\"ACK.ResourceSynced\")].status"
// +kubebuilder:printcolumn:name="AGE",type="date",priority=0,JSONPath=".metadata.creationTimestamp"
type Permission struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              PermissionSpec   `json:"spec,omitempty"`
	Status            PermissionStatus `json:"status,omitempty"`
}

// PermissionList contains a list of Permission.
// +kubebuilder:object:root=true
type PermissionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Permission `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Permission{}, &PermissionList{})
}
