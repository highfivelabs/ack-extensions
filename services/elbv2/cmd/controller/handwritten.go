// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

// What main.go (generated) cannot know: the ACK kinds our kinds reference.

import (
	ackacmapitypes "github.com/aws-controllers-k8s/acm-controller/apis/v1alpha1"
	ackelbv2apitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
)

func init() {
	// listenerRef names ACK's Listener (elbv2.services.k8s.aws) and
	// certificateRef ACK's Certificate (acm.services.k8s.aws), both read
	// through the manager's client.
	_ = ackelbv2apitypes.AddToScheme(scheme)
	_ = ackacmapitypes.AddToScheme(scheme)
}
