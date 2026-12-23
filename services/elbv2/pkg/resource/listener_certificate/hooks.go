// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package listener_certificate

import (
	"context"
	"errors"
	"fmt"

	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackrtlog "github.com/aws-controllers-k8s/runtime/pkg/runtime/log"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	smithy "github.com/aws/smithy-go"

	svcapitypes "github.com/highfivelabs/ack-extensions/services/elbv2/apis/v1alpha1"
)

// listenerRef names ACK's Listener; the generated references code reads
// it, and the generator writes no RBAC marker for a kind of the same
// service that is not ours.
// +kubebuilder:rbac:groups=elbv2.services.k8s.aws,resources=listeners,verbs=get;list
// +kubebuilder:rbac:groups=elbv2.services.k8s.aws,resources=listeners/status,verbs=get;list

// certificates is the one certificate of the spec, as the list that
// AddListenerCertificates and RemoveListenerCertificates take.
func certificates(ko *svcapitypes.ListenerCertificate) []svcsdktypes.Certificate {
	return []svcsdktypes.Certificate{{CertificateArn: ko.Spec.CertificateARN}}
}

// customFind reports the certificate as present only when the listener
// lists it as an extra (SNI) certificate. Every page is read first.
//
// The listener's default certificate belongs to the listener (ACK's
// Listener.spec.certificates), so an object naming it is a terminal error,
// whether or not it is also listed as an extra one. When such an object is
// being deleted it reads as not found instead: the runtime then releases
// it and removes nothing.
func (rm *resourceManager) customFind(
	ctx context.Context,
	r *resource,
) (latest *resource, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.customFind")
	defer func() { exit(err) }()

	listener, certificate := aws.ToString(r.ko.Spec.ListenerARN), aws.ToString(r.ko.Spec.CertificateARN)
	if listener == "" || certificate == "" {
		return nil, ackerr.NotFound
	}
	input := &svcsdk.DescribeListenerCertificatesInput{ListenerArn: r.ko.Spec.ListenerARN}
	extra, isDefault := false, false
	for {
		resp, err := rm.sdkapi.DescribeListenerCertificates(ctx, input)
		rm.metrics.RecordAPICall("READ_MANY", "DescribeListenerCertificates", err)
		if err != nil {
			if listenerNotFound(err) {
				return nil, ackerr.NotFound
			}
			return nil, err
		}
		for _, c := range resp.Certificates {
			if aws.ToString(c.CertificateArn) != certificate {
				continue
			}
			if aws.ToBool(c.IsDefault) {
				isDefault = true
			} else {
				extra = true
			}
		}
		if aws.ToString(resp.NextMarker) == "" {
			break
		}
		input.Marker = resp.NextMarker
	}
	if isDefault {
		if r.IsBeingDeleted() {
			return nil, ackerr.NotFound
		}
		return nil, ackerr.NewTerminalError(fmt.Errorf(
			"certificate %s is the default certificate of listener %s: the listener owns it, and ListenerCertificate neither adds nor removes it", certificate, listener))
	}
	if !extra {
		return nil, ackerr.NotFound
	}
	ko := r.ko.DeepCopy()
	rm.setStatusDefaults(ko)
	return &resource{ko}, nil
}

func listenerNotFound(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "ListenerNotFound"
}

// goneIsDeleted makes the delete a success when the listener, and with it
// the certificate list, is already gone.
func goneIsDeleted(err error) error {
	if listenerNotFound(err) {
		return nil
	}
	return err
}
