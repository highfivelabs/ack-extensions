// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import "reflect"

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
	managed := desired["ManagedScalingPolicy"] != nil
	size := func(want, have any) {
		w, _ := want.(map[string]any)
		h, _ := have.(map[string]any)
		if w == nil || h == nil || !managed && w["AutoScalingPolicy"] == nil {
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
		if len(w) != len(h) {
			continue
		}
		for i := range w {
			wi, _ := w[i].(map[string]any)
			hi, _ := h[i].(map[string]any)
			if reflect.DeepEqual(wi["Name"], hi["Name"]) {
				size(wi, hi)
			}
		}
	}
}
