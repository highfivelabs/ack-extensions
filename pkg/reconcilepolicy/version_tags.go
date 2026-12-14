// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconcilepolicy

import (
	"context"
	"reflect"
	"strings"

	acktags "github.com/aws-controllers-k8s/runtime/pkg/tags"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
)

// VersionTagKeys identifies configured defaults that vary between releases.
func VersionTagKeys(defaults []string) []string {
	var keys []string
	for _, entry := range defaults {
		k, v, ok := strings.Cut(entry, "=")
		if ok && strings.Contains(v, acktags.ControllerVersionTagFormat) {
			keys = append(keys, strings.TrimSpace(k))
		}
	}
	return keys
}

// tagField finds the generated tag representation without converting or
// replacing the resource, which can hold resolved references and secrets.
func tagField(res acktypes.AWSResource) reflect.Value {
	spec := reflect.ValueOf(res.RuntimeObject()).Elem().FieldByName("Spec")
	if !spec.IsValid() {
		return reflect.Value{}
	}
	if tags := spec.FieldByName("Tags"); tags.IsValid() {
		return tags
	}
	// S3 Bucket uses Spec.Tagging.TagSet.
	tagging := spec.FieldByName("Tagging")
	if tagging.Kind() == reflect.Pointer && !tagging.IsNil() {
		return tagging.Elem().FieldByName("TagSet")
	}
	return reflect.Value{}
}

func tagValue(tags reflect.Value, key string) (reflect.Value, int) {
	switch tags.Kind() {
	case reflect.Map:
		return tags.MapIndex(reflect.ValueOf(key)), -1
	case reflect.Slice:
		for i := 0; i < tags.Len(); i++ {
			tag := tags.Index(i)
			v := reflect.Indirect(tag)
			if !v.IsValid() {
				continue
			}
			k := reflect.Indirect(v.FieldByName("Key"))
			if k.IsValid() && k.String() == key {
				return tag, i
			}
		}
	}
	return reflect.Value{}, -1
}

// EnsureTags remembers which version tags are implicit on this reconcile.
// Cloud Control handles its own schema-defined tag representations.
func (m *manager) EnsureTags(ctx context.Context, res acktypes.AWSResource, md acktypes.ServiceControllerMetadata) error {
	if m.tenantRoleMissing {
		return nil
	}
	m.implicitVersionTags = nil
	if len(m.versionTagKeys) != 0 {
		tags := tagField(res)
		if tags.IsValid() {
			for _, key := range m.versionTagKeys {
				if v, _ := tagValue(tags, key); !v.IsValid() {
					m.implicitVersionTags = append(m.implicitVersionTags, key)
				}
			}
		}
	}
	return m.AWSResourceManager.EnsureTags(ctx, res, md)
}

// Existing resources keep the creator's version tag. EnsureTags still
// supplies the running version if the read finds nothing and ACK creates.
func (m *manager) restoreVersionTags(desired, observed acktypes.AWSResource) {
	if len(m.implicitVersionTags) == 0 {
		return
	}
	want, have := tagField(desired), tagField(observed)
	for _, key := range m.implicitVersionTags {
		if v, i := tagValue(want, key); v.IsValid() {
			existing, _ := tagValue(have, key)
			switch {
			case want.Kind() == reflect.Map:
				want.SetMapIndex(reflect.ValueOf(key), existing)
			case existing.IsValid():
				want.Index(i).Set(existing)
			default:
				want.Set(reflect.AppendSlice(want.Slice(0, i), want.Slice(i+1, want.Len())))
			}
		}
	}
}
