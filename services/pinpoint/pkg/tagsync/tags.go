// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Package tagsync reads an app's or a template's tags and puts them right:
// neither has an update that takes them.
package tagsync

import (
	"context"
	"errors"
	"sort"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/pinpoint"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/pinpoint/types"
)

type api interface {
	ListTagsForResource(context.Context, *svcsdk.ListTagsForResourceInput, ...func(*svcsdk.Options)) (*svcsdk.ListTagsForResourceOutput, error)
	TagResource(context.Context, *svcsdk.TagResourceInput, ...func(*svcsdk.Options)) (*svcsdk.TagResourceOutput, error)
	UntagResource(context.Context, *svcsdk.UntagResourceInput, ...func(*svcsdk.Options)) (*svcsdk.UntagResourceOutput, error)
}

// Read returns the tags AWS has, nil for none.
func Read(ctx context.Context, client api, metrics *ackmetrics.Metrics, meta *ackv1alpha1.ResourceMetadata) (map[string]*string, error) {
	if meta == nil || meta.ARN == nil {
		return nil, errors.New("no ARN in status to read the tags of")
	}
	out, err := client.ListTagsForResource(ctx, &svcsdk.ListTagsForResourceInput{ResourceArn: (*string)(meta.ARN)})
	metrics.RecordAPICall("GET", "ListTagsForResource", err)
	if err != nil || out.TagsModel == nil || len(out.TagsModel.Tags) == 0 {
		return nil, err
	}
	tags := map[string]*string{}
	for k, v := range out.TagsModel.Tags {
		tags[k] = &v
	}
	return tags, nil
}

// Tags removes the tags in latest that desired lacks, and sets those that
// are new or have another value.
func Tags(
	ctx context.Context,
	client api,
	metrics *ackmetrics.Metrics,
	meta *ackv1alpha1.ResourceMetadata,
	desired, latest map[string]*string,
) error {
	if meta == nil || meta.ARN == nil {
		return errors.New("no ARN in status to tag")
	}
	arn := (*string)(meta.ARN)
	set := map[string]string{}
	for k, v := range desired {
		if old, ok := latest[k]; !ok || value(old) != value(v) {
			set[k] = value(v)
		}
	}
	var gone []string
	for k := range latest {
		if _, ok := desired[k]; !ok {
			gone = append(gone, k)
		}
	}
	sort.Strings(gone)
	if len(gone) > 0 {
		_, err := client.UntagResource(ctx, &svcsdk.UntagResourceInput{ResourceArn: arn, TagKeys: gone})
		metrics.RecordAPICall("UPDATE", "UntagResource", err)
		if err != nil {
			return err
		}
	}
	if len(set) > 0 {
		_, err := client.TagResource(ctx, &svcsdk.TagResourceInput{ResourceArn: arn, TagsModel: &svcsdktypes.TagsModel{Tags: set}})
		metrics.RecordAPICall("UPDATE", "TagResource", err)
		if err != nil {
			return err
		}
	}
	return nil
}

func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
