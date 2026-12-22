// Copyright Amazon.com Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License"). You may
// not use this file except in compliance with the License. A copy of the
// License is located at
//
//     http://aws.amazon.com/apache2.0/
//
// or in the "license" file accompanying this file. This file is distributed
// on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either
// express or implied. See the License for the specific language governing
// permissions and limitations under the License.

// Modified by High Five Labs for ack-extensions: from
// aws-controllers-k8s/cloudwatchlogs-controller pull request #61 (head
// 19597c9) pkg/resource/log_group/hook.go. A LogGroup with no
// spec.metricFilters leaves the group's filters alone; the read returns the
// declared filter where the cloud's matches it, in the declared order, so
// AWS's defaults and ordering are not a difference.

package log_group

import (
	"context"
	"errors"
	"maps"

	ackrtlog "github.com/aws-controllers-k8s/runtime/pkg/runtime/log"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"

	svcapitypes "github.com/highfivelabs/ack-extensions/services/cloudwatchlogs/apis/v1alpha1"
)

// updateMetricFilters puts the filters that are new or changed
// (PutMetricFilter creates or replaces), then deletes those the spec no
// longer names, so that a put AWS rejects does not leave the group without
// the filter it replaces. At the group's filter limit it deletes first.
func (rm *resourceManager) updateMetricFilters(ctx context.Context, desired, latest *resource) (err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.updateMetricFilters")
	defer func(err error) { exit(err) }(err)

	toPut, toRemove := compareMetricFilters(desired.ko.Spec.MetricFilters, latest.ko.Spec.MetricFilters)
	err = rm.putMetricFilters(ctx, desired.ko.Spec.Name, toPut)
	var full *svcsdktypes.LimitExceededException
	if err != nil && !errors.As(err, &full) {
		return err
	}
	for _, f := range toRemove {
		_, derr := rm.sdkapi.DeleteMetricFilter(ctx, &svcsdk.DeleteMetricFilterInput{
			LogGroupName: desired.ko.Spec.Name,
			FilterName:   f.FilterName,
		})
		rm.metrics.RecordAPICall("UPDATE", "DeleteMetricFilter", derr)
		if derr != nil {
			return derr
		}
	}
	if err != nil {
		return rm.putMetricFilters(ctx, desired.ko.Spec.Name, toPut)
	}
	return nil
}

func (rm *resourceManager) putMetricFilters(
	ctx context.Context,
	group *string,
	filters []*svcapitypes.PutMetricFilterInput,
) error {
	for _, f := range filters {
		input := &svcsdk.PutMetricFilterInput{
			LogGroupName:  group,
			FilterName:    f.FilterName,
			FilterPattern: aws.String(aws.ToString(f.FilterPattern)),
		}
		for _, t := range f.MetricTransformations {
			if t == nil {
				continue
			}
			out := svcsdktypes.MetricTransformation{
				MetricName:      t.MetricName,
				MetricNamespace: t.MetricNamespace,
				MetricValue:     t.MetricValue,
				DefaultValue:    t.DefaultValue,
				Unit:            svcsdktypes.StandardUnit(aws.ToString(t.Unit)),
			}
			if len(t.Dimensions) > 0 {
				out.Dimensions = aws.ToStringMap(t.Dimensions)
			}
			input.MetricTransformations = append(input.MetricTransformations, out)
		}
		_, err := rm.sdkapi.PutMetricFilter(ctx, input)
		rm.metrics.RecordAPICall("UPDATE", "PutMetricFilter", err)
		if err != nil {
			return err
		}
	}
	return nil
}

// getMetricFilters reads the group's filters for a spec that declares some;
// nil declared means the filters are not managed, and nothing is read.
func (rm *resourceManager) getMetricFilters(
	ctx context.Context,
	name *string,
	declared []*svcapitypes.PutMetricFilterInput,
) (_ []*svcapitypes.PutMetricFilterInput, err error) {
	if declared == nil {
		return nil, nil
	}
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.getMetricFilters")
	defer func(err error) { exit(err) }(err)

	var observed []*svcapitypes.PutMetricFilterInput
	input := &svcsdk.DescribeMetricFiltersInput{LogGroupName: name}
	for {
		resp, err := rm.sdkapi.DescribeMetricFilters(ctx, input)
		rm.metrics.RecordAPICall("READ_MANY", "DescribeMetricFilters", err)
		if err != nil {
			return nil, err
		}
		for _, f := range resp.MetricFilters {
			o := &svcapitypes.PutMetricFilterInput{FilterName: f.FilterName, FilterPattern: f.FilterPattern}
			for _, t := range f.MetricTransformations {
				out := &svcapitypes.MetricTransformation{
					MetricName:      t.MetricName,
					MetricNamespace: t.MetricNamespace,
					MetricValue:     t.MetricValue,
					DefaultValue:    t.DefaultValue,
				}
				if t.Unit != "" {
					out.Unit = aws.String(string(t.Unit))
				}
				if len(t.Dimensions) > 0 {
					out.Dimensions = aws.StringMap(t.Dimensions)
				}
				o.MetricTransformations = append(o.MetricTransformations, out)
			}
			observed = append(observed, o)
		}
		if resp.NextToken == nil {
			break
		}
		input.NextToken = resp.NextToken
	}
	return asDeclared(declared, observed), nil
}

// asDeclared is observed in declared's order, each filter that matches its
// declaration as declared. The result is never nil, so that filters declared
// and absent are still a difference.
func asDeclared(declared, observed []*svcapitypes.PutMetricFilterInput) []*svcapitypes.PutMetricFilterInput {
	out := []*svcapitypes.PutMetricFilterInput{}
	taken := map[string]bool{}
	for _, d := range declared {
		for _, o := range observed {
			name := aws.ToString(o.FilterName)
			if taken[name] || name != aws.ToString(d.FilterName) {
				continue
			}
			taken[name] = true
			if equalMetricFilters(d, o) {
				o = d.DeepCopy()
			}
			out = append(out, o)
		}
	}
	for _, o := range observed {
		if !taken[aws.ToString(o.FilterName)] {
			out = append(out, o)
		}
	}
	return out
}

func compareMetricFilters(desired, observed []*svcapitypes.PutMetricFilterInput) (toPut, toRemove []*svcapitypes.PutMetricFilterInput) {
	current := map[string]*svcapitypes.PutMetricFilterInput{}
	for _, o := range observed {
		current[aws.ToString(o.FilterName)] = o
	}
	wanted := map[string]bool{}
	for _, d := range desired {
		name := aws.ToString(d.FilterName)
		wanted[name] = true
		if o, ok := current[name]; !ok || !equalMetricFilters(d, o) {
			toPut = append(toPut, d)
		}
	}
	for _, o := range observed {
		if !wanted[aws.ToString(o.FilterName)] {
			toRemove = append(toRemove, o)
		}
	}
	return toPut, toRemove
}

// equalMetricFilters compares a declared filter with an observed one. AWS
// reports a unit left out as "None".
func equalMetricFilters(a, b *svcapitypes.PutMetricFilterInput) bool {
	if aws.ToString(a.FilterPattern) != aws.ToString(b.FilterPattern) ||
		len(a.MetricTransformations) != len(b.MetricTransformations) {
		return false
	}
	unit := func(u *string) string {
		if s := aws.ToString(u); s != "" {
			return s
		}
		return string(svcsdktypes.StandardUnitNone)
	}
	for i, x := range a.MetricTransformations {
		y := b.MetricTransformations[i]
		if aws.ToString(x.MetricName) != aws.ToString(y.MetricName) ||
			aws.ToString(x.MetricNamespace) != aws.ToString(y.MetricNamespace) ||
			aws.ToString(x.MetricValue) != aws.ToString(y.MetricValue) ||
			unit(x.Unit) != unit(y.Unit) ||
			(x.DefaultValue == nil) != (y.DefaultValue == nil) ||
			aws.ToFloat64(x.DefaultValue) != aws.ToFloat64(y.DefaultValue) ||
			!maps.Equal(aws.ToStringMap(x.Dimensions), aws.ToStringMap(y.Dimensions)) {
			return false
		}
	}
	return true
}
