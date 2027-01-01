// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/pkg/slot"
)

// SlotTags is the slot guard's TagsFunc for the Cloud Control kinds
// (pkg/slot, docs/slot-moves.md): the observed tags of a kind whose
// schema has a top-level Key/Value tag list, the one EnsureTags writes
// ACK's default tags into. ReadOne fills spec from Cloud Control's model,
// so these are AWS's tags. Any other kind: false, unguarded
// (cloudcontrol/slot-untagged.txt).
func SlotTags(_ schema.GroupKind, observed acktypes.AWSResource) (map[string]string, bool) {
	r, ok := observed.(*resource)
	if !ok {
		return nil, false
	}
	tp := r.schema().TagProperty()
	if tp == "" {
		return nil, false
	}
	return slot.KeyValueTags(r.spec()[cfn.FieldName(tp)]), true
}

var _ slot.TagReader = &manager{}

// ReadTags is the resource as Cloud Control returns it, tags included, with
// none of ReadOne's checks and no Secret read.
func (m *manager) ReadTags(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	r := res.(*resource)
	latest := r.DeepCopy().(*resource)
	// observe keeps the declared spec of an object being deleted.
	latest.u.SetDeletionTimestamp(nil)
	id := latest.identifier()
	if id == "" {
		id = m.identifierFromSpec(latest)
	}
	if id == "" {
		return latest, ackerr.NotFound
	}
	out, err := m.api.GetResource(ctx, &cloudcontrol.GetResourceInput{TypeName: m.typeName(), Identifier: aws.String(id)})
	if err != nil {
		if isNotFound(err) {
			return latest, ackerr.NotFound
		}
		return m.onError(latest, err)
	}
	if out.ResourceDescription == nil || out.ResourceDescription.Properties == nil {
		return m.onError(latest, errors.New("no properties in Cloud Control's answer, so the slot holding the resource is not known"))
	}
	var props map[string]any
	if err := json.Unmarshal([]byte(*out.ResourceDescription.Properties), &props); err != nil {
		return m.onError(latest, fmt.Errorf("properties in Cloud Control's answer are not JSON: %w", err))
	}
	m.observe(latest, r, id, props, false)
	return latest, nil
}
