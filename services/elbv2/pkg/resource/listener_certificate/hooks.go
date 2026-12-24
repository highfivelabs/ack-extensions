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

// attached is the listener and the certificate this object put together, as
// status records them; empty before that.
func attached(ko *svcapitypes.ListenerCertificate) (listener, certificate string) {
	return aws.ToString(ko.Status.AttachedListenerARN), aws.ToString(ko.Status.AttachedCertificateARN)
}

// setAttached records the spec's listener and certificate as attached.
func setAttached(ko *svcapitypes.ListenerCertificate) {
	ko.Status.AttachedListenerARN, ko.Status.AttachedCertificateARN = ko.Spec.ListenerARN, ko.Spec.CertificateARN
}

// removeAttached makes the delete remove what this object attached. The
// references may name something else by then, or nothing: ACK's runtime
// deletes also when they do not resolve, as when the Certificate is deleted
// first.
func removeAttached(input *svcsdk.RemoveListenerCertificatesInput, ko *svcapitypes.ListenerCertificate) {
	input.Certificates = certificates(ko)
	if listener, certificate := attached(ko); listener != "" && certificate != "" {
		input.ListenerArn = aws.String(listener)
		input.Certificates = []svcsdktypes.Certificate{{CertificateArn: aws.String(certificate)}}
	}
}

// customFind reports the certificate as present only when the listener
// lists it as an extra (SNI) certificate.
//
// The listener's default certificate belongs to the listener (ACK's
// Listener.spec.certificates), so an object naming it is a terminal error,
// whether or not it is also listed as an extra one. When such an object is
// being deleted it reads as not found instead: the runtime then releases
// it and removes nothing.
//
// An object being deleted looks for what it attached. For any other, a
// reference that has come to mean another listener or certificate (the
// referenced object was replaced under the same name) is a terminal error
// while the attached certificate is still there: going on would leave it on
// its listener with no object to remove it.
func (rm *resourceManager) customFind(
	ctx context.Context,
	r *resource,
) (latest *resource, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.customFind")
	defer func() { exit(err) }()

	listener, certificate := aws.ToString(r.ko.Spec.ListenerARN), aws.ToString(r.ko.Spec.CertificateARN)
	if oldListener, oldCertificate := attached(r.ko); oldListener != "" && oldCertificate != "" {
		if r.IsBeingDeleted() {
			listener, certificate = oldListener, oldCertificate
		} else if oldListener != listener || oldCertificate != certificate {
			extra, _, err := rm.listed(ctx, oldListener, oldCertificate)
			if err != nil {
				return nil, err
			}
			if extra {
				return nil, ackerr.NewTerminalError(fmt.Errorf(
					"a reference now means certificate %s on listener %s, and this object attached certificate %s to listener %s: delete this object, which removes that, and make another", certificate, listener, oldCertificate, oldListener))
			}
		}
	}
	if listener == "" || certificate == "" {
		return nil, ackerr.NotFound
	}
	extra, isDefault, err := rm.listed(ctx, listener, certificate)
	if err != nil {
		return nil, err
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
	if !r.IsBeingDeleted() {
		setAttached(ko)
	}
	return &resource{ko}, nil
}

// listed is whether the listener has the certificate as an extra one, and
// as its default. Every page is read. A listener that is gone has neither.
func (rm *resourceManager) listed(ctx context.Context, listener, certificate string) (extra, isDefault bool, err error) {
	input := &svcsdk.DescribeListenerCertificatesInput{ListenerArn: aws.String(listener)}
	for {
		resp, err := rm.sdkapi.DescribeListenerCertificates(ctx, input)
		rm.metrics.RecordAPICall("READ_MANY", "DescribeListenerCertificates", err)
		if err != nil {
			if listenerNotFound(err) {
				return false, false, nil
			}
			return false, false, err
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
			return extra, isDefault, nil
		}
		input.Marker = resp.NextMarker
	}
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
