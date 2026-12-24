// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	ackelbv2 "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
)

// Listener is ACK's kind (elbv2.services.k8s.aws), which
// ListenerCertificate.spec.listenerRef names. ACK's generator writes a
// reference to a kind of the same service as a type of this package, so
// this alias lets the generated references code read ACK's object. It is
// not a kind of ours: it has no CRD here and is registered in the scheme
// from ACK's module (cmd/controller/handwritten.go).
type Listener = ackelbv2.Listener
