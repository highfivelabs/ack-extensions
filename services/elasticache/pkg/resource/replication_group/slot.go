// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package replication_group

import (
	"context"

	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"

	"github.com/highfivelabs/ack-extensions/pkg/slot"
)

var _ slot.TagReader = &resourceManager{}

// ReadTags is the ordinary read, which leaves the auth token's Secret alone
// for an object that is being deleted; the slot guard asks about no other.
// Without this method the guard reads the object as if it were not being
// deleted, and that needs the Secret. The read has ElastiCache's tags except
// while the group is being created, modified or deleted, or its create
// failed: then it has the declared ones (HFL-1825).
func (rm *resourceManager) ReadTags(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	return rm.ReadOne(ctx, res)
}
