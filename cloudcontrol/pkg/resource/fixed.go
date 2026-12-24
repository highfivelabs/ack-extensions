// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
)

// HiddenFixedChange is an edit to a create-only value AWS never returns.
// Nothing else can see it: the read has no value to compare, and the update
// may not send one.
type HiddenFixedChange struct{ Fields []string }

func (c *HiddenFixedChange) Error() string {
	return fmt.Sprintf("spec.%s changed since the resource was made, and is create-only (CloudFormation createOnlyProperties), so the resource keeps the value it was made with: put the value back, or delete and re-create the object to change it",
		strings.Join(c.Fields, " or spec."))
}

// hiddenFixed are the type's HiddenFixed fields as the spec has them.
func (m *manager) hiddenFixed(r *resource) (fields []string, values map[string]any) {
	values = map[string]any{}
	spec, _ := cfn.Normalise(r.spec()).(map[string]any)
	for _, ptr := range m.t.HiddenFixed {
		f := cfn.FieldName(strings.TrimPrefix(ptr, "/properties/"))
		fields = append(fields, f)
		if v, ok := spec[f]; ok {
			values[f] = v
		}
	}
	return fields, values
}

// hiddenFixedDigest is "" for a type without such properties; a spec that
// leaves them all out has a digest too, so adding one later is seen.
func (m *manager) hiddenFixedDigest(r *resource) string {
	if len(m.t.HiddenFixed) == 0 {
		return ""
	}
	_, values := m.hiddenFixed(r)
	b, _ := json.Marshal(values)
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// checkHiddenFixed refuses an edit to one of them. A resource with no digest
// yet (an adopted one) takes the declared values as its own, once the object
// manages it: AWS cannot say what it was made with.
func (m *manager) checkHiddenFixed(r, latest *resource) error {
	now := m.hiddenFixedDigest(r)
	if now == "" || r.IsBeingDeleted() || now == r.fixedDigest() {
		return nil
	}
	if r.fixedDigest() == "" {
		if reconcilepolicy.Policy(r) == reconcilepolicy.Manage && !ackrt.IsReadOnly(r) {
			latest.setFixedDigest(now)
		}
		return nil
	}
	fields, _ := m.hiddenFixed(r)
	return &HiddenFixedChange{Fields: fields}
}
