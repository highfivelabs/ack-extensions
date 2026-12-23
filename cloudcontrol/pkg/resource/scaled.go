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
}

func keepScaledSizes(typeName string, desired, observed map[string]any) {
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
		for _, k := range []string{"InstanceCount", "TargetOnDemandCapacity", "TargetSpotCapacity"} {
			if w[k] != nil && h[k] != nil {
				w[k] = h[k]
			}
		}
	}
	size(want["CoreInstanceGroup"], have["CoreInstanceGroup"])
	size(want["CoreInstanceFleet"], have["CoreInstanceFleet"])
	for _, k := range []string{"TaskInstanceGroups", "TaskInstanceFleets"} {
		w, _ := want[k].([]any)
		h, _ := have[k].([]any)
		for i := range w {
			size(w[i], sameGroup(w[i], i, h))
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
