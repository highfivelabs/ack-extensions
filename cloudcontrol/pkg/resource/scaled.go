// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

// scaledSizes, by type, puts AWS's size in the desired model wherever the
// object leaves the size to an autoscaler. The schema requires the size, so
// the object cannot leave it out; it is the size to start with. Compared as
// declared, each resync would undo the scaling, on a running resource. Both
// models are CloudFormation-cased; desired is changed in place.
var scaledSizes = map[string]func(desired, observed map[string]any){
	"AWS::EMR::Cluster": emrScaledSizes,
	// A group of its own knows its own policy only: under a cluster's managed
	// scaling, groups are declared on the cluster (docs/plan.md, 6.51f).
	"AWS::EMR::InstanceGroupConfig": func(desired, observed map[string]any) {
		if desired["AutoScalingPolicy"] != nil || observed["AutoScalingPolicy"] != nil {
			keepSizes(desired, observed)
		}
	},
}

// keepSizes puts the observed size where the desired one sets a size.
func keepSizes(desired, observed map[string]any) {
	for _, k := range []string{"InstanceCount", "TargetOnDemandCapacity", "TargetSpotCapacity"} {
		if desired[k] != nil && observed[k] != nil {
			desired[k] = observed[k]
		}
	}
}

// KeepScaledSizes applies the type's rule, if it has one; the update test
// expects the same sizes the reconciler keeps.
func KeepScaledSizes(typeName string, desired, observed map[string]any) {
	if f := scaledSizes[typeName]; f != nil {
		f(desired, observed)
	}
}

// emrScaledSizes: a managed scaling policy sizes every core and task group
// or fleet, and a group's own automatic scaling policy sizes that group. The
// primary node is never scaled.
func emrScaledSizes(desired, observed map[string]any) {
	want, _ := desired["Instances"].(map[string]any)
	have, _ := observed["Instances"].(map[string]any)
	if want == nil || have == nil {
		return
	}
	// A policy the object leaves out stays in AWS, and goes on sizing.
	managed := desired["ManagedScalingPolicy"] != nil || observed["ManagedScalingPolicy"] != nil
	size := func(want, have any) {
		w, _ := want.(map[string]any)
		h, _ := have.(map[string]any)
		if w == nil || h == nil || !managed && w["AutoScalingPolicy"] == nil && h["AutoScalingPolicy"] == nil {
			return
		}
		keepSizes(w, h)
	}
	size(want["CoreInstanceGroup"], have["CoreInstanceGroup"])
	size(want["CoreInstanceFleet"], have["CoreInstanceFleet"])
	for _, k := range []string{"TaskInstanceGroups", "TaskInstanceFleets"} {
		w, _ := want[k].([]any)
		h, _ := have[k].([]any)
		for i := range w {
			size(w[i], sameGroup(w[i], i, h))
		}
		if len(w) > 0 {
			want[k] = inOrderOf(w, h)
		}
	}
}

// sameGroup is the group in have that want is: the one of its name, or, for
// one without a name, the one in its place when that is of the same type.
func sameGroup(want any, i int, have []any) any {
	w, _ := want.(map[string]any)
	if w["Name"] != nil {
		for _, x := range have {
			if h, _ := x.(map[string]any); h["Name"] == w["Name"] {
				return x
			}
		}
		return nil
	}
	if i < len(have) {
		if h, _ := have[i].(map[string]any); h["InstanceType"] == w["InstanceType"] {
			return have[i]
		}
	}
	return nil
}

// inOrderOf puts want's groups in the order have lists them, by name: the
// order says nothing, and compared in place another one would be drift. It
// leaves want as it is unless each of its groups has a name of its own.
func inOrderOf(want, have []any) []any {
	left := map[any]any{}
	for _, x := range want {
		w, _ := x.(map[string]any)
		if w["Name"] == nil || left[w["Name"]] != nil {
			return want
		}
		left[w["Name"]] = x
	}
	var out []any
	for _, x := range have {
		h, _ := x.(map[string]any)
		if w := left[h["Name"]]; w != nil {
			out = append(out, w)
			delete(left, h["Name"])
		}
	}
	for _, x := range want {
		if left[x.(map[string]any)["Name"]] != nil {
			out = append(out, x)
		}
	}
	return out
}
