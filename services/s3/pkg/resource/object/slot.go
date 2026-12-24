// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package object

import (
	"context"

	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/highfivelabs/ack-extensions/pkg/slot"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/s3/apis/v1alpha1"
)

var _ slot.TagReader = &resourceManager{}

// ReadTags is the object with S3's tags in its spec, read without its
// content: neither a ConfigMap or Secret that is gone nor a refused
// download keeps an object that is being deleted (pkg/slot).
func (rm *resourceManager) ReadTags(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	r := rm.concreteResource(res)
	if rm.requiredFieldsMissingFromReadOneInput(r) {
		return r, ackerr.NotFound
	}
	tags, err := rm.readTags(ctx, r.ko)
	if err != nil {
		if notFound(err) {
			return r, ackerr.NotFound
		}
		return r, err
	}
	ko := r.ko.DeepCopy()
	ko.Spec.Tags = tags
	return &resource{ko}, nil
}

// readTags is the object's tags as S3 has them.
func (rm *resourceManager) readTags(ctx context.Context, ko *svcapitypes.Object) ([]*svcapitypes.Tag, error) {
	out, err := rm.sdkapi.GetObjectTagging(ctx, &svcsdk.GetObjectTaggingInput{Bucket: ko.Spec.BucketName, Key: ko.Spec.Key})
	rm.metrics.RecordAPICall("READ_ONE", "GetObjectTagging", err)
	if err != nil {
		return nil, err
	}
	var tags []*svcapitypes.Tag
	for _, t := range out.TagSet {
		tags = append(tags, &svcapitypes.Tag{Key: t.Key, Value: t.Value})
	}
	return tags, nil
}
