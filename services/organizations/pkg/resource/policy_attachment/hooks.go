// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package policy_attachment

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/organizations"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/organizations/types"
	smithy "github.com/aws/smithy-go"

	svcapitypes "github.com/highfivelabs/ack-extensions/services/organizations/apis/v1alpha1"
)

// targetRef names ACK's OrganizationalUnit; the generated references code
// reads it, and the generator writes no RBAC marker for a kind of the same
// service that is not ours.
// +kubebuilder:rbac:groups=organizations.services.k8s.aws,resources=organizationalunits,verbs=get;list
// +kubebuilder:rbac:groups=organizations.services.k8s.aws,resources=organizationalunits/status,verbs=get;list

// attached is the policy and the target this object attached, as its status
// records them.
func attached(ko *svcapitypes.PolicyAttachment) (policy, target string) {
	return aws.ToString(ko.Status.AttachedPolicyID), aws.ToString(ko.Status.AttachedTargetID)
}

func setAttached(ko *svcapitypes.PolicyAttachment) {
	ko.Status.AttachedPolicyID, ko.Status.AttachedTargetID = ko.Spec.PolicyID, ko.Spec.TargetID
}

// forgetAttached runs before a create: until it succeeds, nothing is known
// to be this object's.
func forgetAttached(ko *svcapitypes.PolicyAttachment) {
	ko.Status.AttachedPolicyID, ko.Status.AttachedTargetID = nil, nil
}

// recordOwn records an attachment a read found, unless it is another's: a
// delete detaches what is recorded.
func recordOwn(ko *svcapitypes.PolicyAttachment) {
	if containsFinalizer(ko, FinalizerString) || ackrt.NeedAdoption(&resource{ko}) {
		setAttached(ko)
	} else {
		forgetAttached(ko)
	}
}

// own is r with the policy and the target to read. The generated read takes
// the first target listed when it has none to match, and the delete then
// detaches that one, so both must be known here.
//
// ACK's runtime ignores a reference that does not resolve when it deletes,
// and a reference can come to mean another policy or target. What a delete
// detaches is therefore what this object attached, wherever its references
// lead by then. The error is never NotFound when that is not known: the
// runtime would take the attachment as already gone.
func (rm *resourceManager) own(ctx context.Context, r *resource) (*resource, error) {
	ko := r.ko
	policy, target := aws.ToString(ko.Spec.PolicyID), aws.ToString(ko.Spec.TargetID)
	oldPolicy, oldTarget := attached(ko)
	recorded := oldPolicy != "" && oldTarget != "" && containsFinalizer(ko, FinalizerString)
	switch {
	case recorded && r.IsBeingDeleted():
		ko = ko.DeepCopy()
		ko.Spec.PolicyID, ko.Spec.TargetID = &oldPolicy, &oldTarget
		return &resource{ko}, nil
	case policy == "" || target == "":
		return nil, errors.New("which policy this object attached, or to which target, is not known, so nothing is read or detached: give spec.policyID and spec.targetID in place of the references")
	case r.IsBeingDeleted() && ko.Spec.PolicyRef != nil:
		// Made before the status recorded these, or never synced: nothing
		// says that the policy policyRef means now is the one attached.
		return nil, errors.New("the status does not say which policy this object attached, so nothing is detached: give spec.policyID in place of policyRef, and spec.targetID in place of targetRef")
	case r.IsBeingDeleted() && ko.Spec.TargetRef != nil && !arnNames(ko, target):
		return nil, fmt.Errorf("targetRef means %s, and the status does not name that target, so nothing is detached: give spec.targetID in place of targetRef", target)
	case !recorded || (oldPolicy == policy && oldTarget == target):
		return r, nil
	}
	// A reference changed. The new attachment is made only if the old one
	// is gone, and one that is there already is not this object's.
	if is, err := rm.isAttached(ctx, oldPolicy, oldTarget); err != nil {
		return nil, err
	} else if is {
		return nil, ackerr.NewTerminalError(fmt.Errorf("a reference now means policy %s on target %s, and this object attached policy %s to target %s: delete this object, which detaches that, and make another", policy, target, oldPolicy, oldTarget))
	}
	if is, err := rm.isAttached(ctx, policy, target); err != nil {
		return nil, err
	} else if is {
		return nil, ackerr.NewTerminalError(fmt.Errorf("a reference now means policy %s on target %s, which is attached already, and nothing records that this object did it: delete this object, which leaves that attached, and make another", policy, target))
	}
	return nil, ackerr.NotFound
}

// arnNames reports whether the ARN in the status, a target's, is id's.
func arnNames(ko *svcapitypes.PolicyAttachment, id string) bool {
	m := ko.Status.ACKResourceMetadata
	return m != nil && m.ARN != nil && strings.HasSuffix(string(*m.ARN), "/"+id)
}

func (rm *resourceManager) isAttached(ctx context.Context, policy, target string) (bool, error) {
	input := &svcsdk.ListTargetsForPolicyInput{PolicyId: &policy}
	resp, err := rm.sdkapi.ListTargetsForPolicy(ctx, input)
	rm.metrics.RecordAPICall("READ_MANY", "ListTargetsForPolicy", err)
	if err == nil {
		err = rm.readAllTargets(ctx, input, resp)
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "PolicyNotFoundException" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(resp.Targets, func(t svcsdktypes.PolicyTargetSummary) bool {
		return aws.ToString(t.TargetId) == target
	}), nil
}

// readAllTargets reads the rest of ListTargetsForPolicy's pages into resp,
// so the generated match on targetID sees every target: Organizations
// returns at most 20 a page.
func (rm *resourceManager) readAllTargets(
	ctx context.Context,
	input *svcsdk.ListTargetsForPolicyInput,
	resp *svcsdk.ListTargetsForPolicyOutput,
) error {
	for resp.NextToken != nil && *resp.NextToken != "" {
		next := *input
		next.NextToken = resp.NextToken
		page, err := rm.sdkapi.ListTargetsForPolicy(ctx, &next)
		rm.metrics.RecordAPICall("READ_MANY", "ListTargetsForPolicy", err)
		if err != nil {
			return err
		}
		resp.Targets = append(resp.Targets, page.Targets...)
		resp.NextToken = page.NextToken
	}
	return nil
}

// alreadyDetached reports whether DetachPolicy failed because there is
// nothing left to detach: the policy is not attached, or the policy or the
// target is gone.
func alreadyDetached(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrorCode() {
	case "PolicyNotAttachedException", "PolicyNotFoundException", "TargetNotFoundException",
		"AccountNotFoundException", "OrganizationalUnitNotFoundException":
		return true
	}
	return false
}
