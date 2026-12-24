// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"

	"github.com/highfivelabs/ack-extensions/services/pinpoint/pkg/tagsync"
)

// customUpdate changes an app's tags, all of it that can change.
func (rm *resourceManager) customUpdate(
	ctx context.Context,
	desired, latest *resource,
	delta *ackcompare.Delta,
) (*resource, error) {
	if delta.DifferentAt("Spec.Tags") {
		if err := tagsync.Tags(ctx, rm.sdkapi, rm.metrics, latest.ko.Status.ACKResourceMetadata, desired.ko.Spec.Tags, latest.ko.Spec.Tags); err != nil {
			return nil, err
		}
	}
	updated := desired.DeepCopy()
	updated.SetStatus(latest)
	return rm.concreteResource(updated), nil
}
