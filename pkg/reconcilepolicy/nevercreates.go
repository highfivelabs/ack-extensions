// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconcilepolicy

import (
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
)

// NeverCreates reports whether a read of res that finds nothing ends the
// reconcile without the create path: res is observed (or paused, which
// does not read), adopted by ACK (services.k8s.aws/adopted), adopting
// under ACK's adoption-policy adopt, or read-only under ACK's read-only
// annotation. It follows ACK's reconciler (Sync) at the version go.mod
// pins, feature gates included: an annotation whose gate is off is
// ignored there, and here.
//
// The singleton kinds (a default VPC and its default security group,
// network ACL and route table; an account's alias and password policy)
// use it. Their create path takes the singleton over, so an object that
// has not found the singleton yet reads nothing and is created. Where the
// runtime never creates, it reads the singleton instead. Everywhere else
// it still reads nothing: an object without ACK's finalizer whose read
// finds its resource is refused by the runtime as not managed.
func NeverCreates(gates ackfeaturegate.FeatureGates, rd acktypes.AWSResourceDescriptor, res acktypes.AWSResource) bool {
	if res == nil || res.MetaObject() == nil {
		return false
	}
	if Policy(res) != Manage || ackrt.IsAdopted(res) {
		return true
	}
	if gates.IsEnabled(ackfeaturegate.ReadOnlyResources) && ackrt.IsReadOnly(res) {
		return true
	}
	if gates.IsEnabled(ackfeaturegate.ResourceAdoption) && !rd.IsManaged(res) && ackrt.NeedAdoption(res) {
		p, err := ackrt.GetAdoptionPolicy(res)
		return err == nil && p == ackrt.AdoptionPolicy_Adopt
	}
	return false
}
