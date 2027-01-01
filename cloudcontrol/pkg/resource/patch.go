// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
)

// Op is one RFC 6902 operation.
type Op struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

// CreateOnlyChange is a desired create-only value that differs from AWS's.
// Cloud Control cannot update it; the CRD's CEL rules refuse the edit, so
// this is reached only by adoption, or a create-only path inside an array.
type CreateOnlyChange struct {
	Property         string
	Desired, Current any
}

func (c *CreateOnlyChange) Error() string {
	return fmt.Sprintf("%s is create-only (CloudFormation createOnlyProperties) and differs from AWS (desired %v, AWS %v): it cannot be updated; delete and re-create the object to change it", c.Property, c.Desired, c.Current)
}

func sortedMapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Patch computes the JSON Patch that takes the observed model to the
// desired one, both CloudFormation-cased and normalised:
//
//   - only top-level properties desired sets are touched (a property it
//     leaves out is the server's);
//   - never a read-only property; never a create-only one (a difference
//     there is a CreateOnlyChange error);
//   - an object is merged: desired's keys over the observed value, so a
//     nested server default is kept rather than removed;
//   - an array is replaced whole, never patched by position (insertionOrder:
//     false arrays, and the tag property, are compared as multisets first,
//     so a reordering alone is no change);
//   - a write-only property (never returned) is sent when writeOnlyChanged,
//     unless it is also create-only.
func Patch(s *cfn.Schema, desired, observed map[string]any, writeOnlyChanged bool) ([]Op, error) {
	sets := s.Sets()
	var ops []Op
	for _, k := range sortedMapKeys(desired) {
		dv := desired[k]
		ptr := cfn.Pointer(k)
		if dv == nil || sets.ReadOnly.Has(ptr) {
			continue
		}
		prop := s.ComparedProperty(k)
		if sets.WriteOnly.Has(ptr) {
			if writeOnlyChanged && !sets.CreateOnly.Has(ptr) {
				ops = append(ops, Op{Op: "add", Path: "/" + k, Value: dv})
			}
			continue
		}
		ov, present := observed[k]
		if sets.CreateOnly.Has(ptr) {
			// A write-only value inside it is never returned and cannot be
			// sent: no difference, and a Secret's, resolved in desired, must
			// not be in the error below.
			dv, ov = withoutNestedWriteOnly(s, k, dv), withoutNestedWriteOnly(s, k, ov)
		}
		if present && s.Satisfies(prop, dv, ov) {
			continue
		}
		if sets.CreateOnly.Has(ptr) {
			if !present && sets.WriteOnly.Covers(ptr) {
				continue
			}
			return nil, &CreateOnlyChange{Property: k, Desired: dv, Current: ov}
		}
		if c := addedCreateOnly(s, k, dv, ov); c != nil {
			return nil, c
		}
		if !present {
			ops = append(ops, Op{Op: "add", Path: "/" + k, Value: dv})
			continue
		}
		ops = append(ops, Op{Op: "replace", Path: "/" + k, Value: mergeOver(s, sets.ReadOnly, ptr, prop, dv, ov)})
	}
	if len(ops) > 0 {
		ops = withAlwaysSent(s, desired, ops)
	}
	return ops, nil
}

// addedCreateOnly is a create-only value inside an object or list the resource
// does not have: sending the property would add it after the create, which
// Cloud Control cannot do. A new element of a list it does have may bring its
// own.
func addedCreateOnly(s *cfn.Schema, name string, desired, observed any) *CreateOnlyChange {
	sets := s.Sets()
	for _, ptr := range s.CreateOnlyProperties {
		path := strings.Split(strings.ReplaceAll(strings.TrimPrefix(ptr, "/properties/"), "/properties/", "/"), "/")
		if len(path) < 2 || path[0] != name || sets.WriteOnly.Covers(ptr) {
			continue
		}
		if v, ok := added(desired, observed, path[1:], observed == nil); ok {
			return &CreateOnlyChange{Property: strings.Join(path, "/"), Desired: v}
		}
	}
	return nil
}

// added is desired's value at path, when something on the way there is missing
// from observed.
func added(desired, observed any, path []string, missing bool) (any, bool) {
	if len(path) == 0 {
		return desired, missing && desired != nil
	}
	if path[0] == "*" {
		list, _ := desired.([]any)
		if have, _ := observed.([]any); len(have) > 0 || !missing {
			return nil, false
		}
		for _, e := range list {
			if v, ok := added(e, nil, path[1:], true); ok {
				return v, true
			}
		}
		return nil, false
	}
	d, _ := desired.(map[string]any)
	o, _ := observed.(map[string]any)
	if d[path[0]] == nil {
		return nil, false
	}
	return added(d[path[0]], o[path[0]], path[1:], missing || (len(path) > 1 && o[path[0]] == nil))
}

// alwaysSent are write-only properties whose absence from an update means
// something else than "unchanged": the read model cannot carry them, so they
// go with every update.
var alwaysSent = map[string][]string{
	// Left out, the handler rotates the secret at once.
	"AWS::SecretsManager::RotationSchedule": {"RotateImmediatelyOnUpdate"},
	// The handler may delete locales, with their intents and slots, and a
	// replica, so an update without them could empty the bot; the others say
	// what the locales are built from. Not seen on AWS yet.
	"AWS::Lex::Bot": {
		"BotLocales", "BotFileS3Location", "AutoBuildBotLocales", "TestBotAliasSettings",
		"TestBotAliasTags", "Replication", "BotMembers",
	},
}

// declaredOnceAdopted are write-only properties of which an adopted resource's
// object must declare one: AWS does not say what they are, so the adoption
// cannot fill them in, and an update without them may remove what they made.
var declaredOnceAdopted = map[string][]string{
	"AWS::Lex::Bot": {"BotLocales", "BotFileS3Location"},
}

// undeclaredOnceAdopted refuses the update of an adopted resource that lacks
// them.
func undeclaredOnceAdopted(typeName string, desired map[string]any) error {
	needed := declaredOnceAdopted[typeName]
	if len(needed) == 0 || slices.ContainsFunc(needed, func(k string) bool { return desired[k] != nil }) {
		return nil
	}
	var fields []string
	for _, k := range needed {
		fields = append(fields, "spec."+cfn.FieldName(k))
	}
	return ackerr.NewTerminalError(fmt.Errorf("the resource was adopted and AWS does not return its %s: an update without it could remove what is there, so none is sent; declare it as it is in AWS, or only observe the resource (krm.hfl.dev/reconcile-policy: observe)",
		strings.Join(fields, " or ")))
}

func withAlwaysSent(s *cfn.Schema, desired map[string]any, ops []Op) []Op {
	for _, k := range alwaysSent[s.TypeName] {
		if desired[k] != nil && !slices.ContainsFunc(ops, func(o Op) bool { return o.Path == "/"+k }) {
			ops = append(ops, Op{Op: "add", Path: "/" + k, Value: desired[k]})
		}
	}
	return ops
}

// replacedWhole are objects AWS takes one member of, which their schema does
// not say (no oneOf): merging an observed member into the desired one would
// send two.
var replacedWhole = map[string]bool{
	"AWS::Budgets::Budget/properties/Budget/FilterExpression": true,
	// RotateSecret takes a schedule expression or a number of days.
	"AWS::SecretsManager::RotationSchedule/properties/RotationRules": true,
}

// mergeOver lays desired over observed for objects with declared
// properties, recursively, leaving out observed read-only properties;
// anything else is desired's value.
func mergeOver(s *cfn.Schema, readOnly cfn.PointerSet, ptr string, p *cfn.Prop, desired, observed any) any {
	d, ok1 := desired.(map[string]any)
	o, ok2 := observed.(map[string]any)
	props := s.ObjectProperties(p)
	if !ok1 || !ok2 || props == nil || replacedWhole[s.TypeName+ptr] {
		return desired
	}
	out := map[string]any{}
	other := s.OtherAlternatives(p, d)
	for k, v := range o {
		if !other[k] && !readOnly.Covers(ptr+"/"+k) {
			out[k] = v
		}
	}
	for k, v := range d {
		if v == nil {
			continue
		}
		out[k] = mergeOver(s, readOnly, ptr+"/"+k, props[k], v, o[k])
	}
	return out
}
