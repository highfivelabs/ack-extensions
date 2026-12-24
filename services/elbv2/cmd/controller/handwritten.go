// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

// What main.go (generated) cannot know: the ACK kinds our kinds reference.

import (
	ackelbv2apitypes "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"

	"github.com/highfivelabs/ack-extensions/services/elbv2/pkg/ackmirrors"
)

func init() {
	// listenerRef names ACK's Listener (elbv2.services.k8s.aws) and
	// certificateRef ACK's Certificate (acm.services.k8s.aws, mirrored), both read
	// through the manager's client.
	_ = ackelbv2apitypes.AddToScheme(scheme)
	_ = ackmirrors.AddToScheme(scheme)
}
