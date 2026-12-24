// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/scheduler"
	smithy "github.com/aws/smithy-go"

	svcapitypes "github.com/highfivelabs/ack-extensions/services/scheduler/apis/v1alpha1"
)

// defaultGroup is the group Scheduler takes a request without one to mean.
const defaultGroup = "default"

// recordedGroup is the group in the ARN the create and each read put in the
// status, arn:...:schedule/<group>/<name>; "" when there is none for this
// name.
func recordedGroup(ko *svcapitypes.Schedule) string {
	if ko.Status.ACKResourceMetadata == nil || ko.Status.ACKResourceMetadata.ARN == nil {
		return ""
	}
	a, err := arn.Parse(string(*ko.Status.ACKResourceMetadata.ARN))
	if err != nil {
		return ""
	}
	parts := strings.Split(a.Resource, "/")
	if len(parts) != 3 || parts[0] != "schedule" || parts[2] != aws.ToString(ko.Spec.Name) {
		return ""
	}
	return parts[1]
}

// forgetARN runs before a create: until it succeeds, nothing is known to be
// this object's.
func forgetARN(ko *svcapitypes.Schedule) {
	if ko.Status.ACKResourceMetadata != nil {
		ko.Status.ACKResourceMetadata.ARN = nil
	}
}

// own is r with the group to read. Scheduler takes a request without a group
// to mean the default one, so a groupRef that did not resolve must not reach
// it: a schedule of the same name there is someone else's.
//
// ACK's runtime ignores a reference that does not resolve when it deletes,
// and groupRef can come to mean another group. What a delete removes is
// therefore the schedule in the recorded ARN, wherever groupRef leads by
// then. The error is never NotFound when that is not known: the runtime
// would take the schedule as already gone.
func (rm *resourceManager) own(ctx context.Context, r *resource) (*resource, error) {
	ko := r.ko
	group := aws.ToString(ko.Spec.GroupName)
	if group == "" && ko.Spec.GroupRef == nil {
		group = defaultGroup
	}
	old := recordedGroup(ko)
	recorded := old != "" && containsFinalizer(ko, FinalizerString)
	switch {
	case recorded && old == group:
		return r, nil
	case recorded && r.IsBeingDeleted():
		if old == defaultGroup {
			// An earlier version recorded this of someone else's schedule
			// when groupRef did not resolve. The status and the spec look the
			// same when this object made its schedule in the default group
			// and the spec was given a group later.
			return nil, errors.New("the status names a schedule in the default group, and the spec another group, so which one this object made is not known and nothing is deleted: if it is the one in the default group, take groupRef and groupName out of the spec; if not, delete the other in AWS and give this object the annotation " + ackv1alpha1.AnnotationDeletionPolicy + ": retain")
		}
		ko = ko.DeepCopy()
		ko.Spec.GroupName = &old
		return &resource{ko}, nil
	case group == "":
		return nil, errors.New("the group of this schedule is not known, so nothing is read or deleted: give spec.groupName in place of groupRef")
	case !recorded && r.IsBeingDeleted() && ko.Spec.GroupRef != nil:
		return nil, fmt.Errorf("groupRef means %s, and the status does not say that this object made a schedule there, so nothing is deleted: give spec.groupName in place of groupRef", group)
	case !recorded:
		return r, nil
	}
	// The group changed. The schedule is made in the new one only if the old
	// one is gone, and one that is there already is not this object's.
	if is, err := rm.exists(ctx, old, ko.Spec.Name); err != nil {
		return nil, err
	} else if is && old == defaultGroup {
		return nil, ackerr.NewTerminalError(fmt.Errorf("the group is now %s, and this object made its schedule in the default group: take groupRef and groupName out of the spec, and to move the schedule, then delete this object and make another", group))
	} else if is {
		return nil, ackerr.NewTerminalError(fmt.Errorf("the group is now %s, and this object made its schedule in group %s: delete this object, which deletes that, and make another", group, old))
	}
	if is, err := rm.exists(ctx, group, ko.Spec.Name); err != nil {
		return nil, err
	} else if is {
		return nil, ackerr.NewTerminalError(fmt.Errorf("the group is now %s, which has a schedule %s already, and nothing records that this object made it: delete this object, which leaves that schedule, and make another", group, aws.ToString(ko.Spec.Name)))
	}
	return nil, ackerr.NotFound
}

func (rm *resourceManager) exists(ctx context.Context, group string, name *string) (bool, error) {
	_, err := rm.sdkapi.GetSchedule(ctx, &svcsdk.GetScheduleInput{GroupName: &group, Name: name})
	rm.metrics.RecordAPICall("READ_ONE", "GetSchedule", err)
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "ResourceNotFoundException" {
		return false, nil
	}
	return err == nil, err
}
