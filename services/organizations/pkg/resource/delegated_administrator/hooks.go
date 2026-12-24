// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package delegated_administrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/organizations"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/organizations/types"
	smithy "github.com/aws/smithy-go"

	svcapitypes "github.com/highfivelabs/ack-extensions/services/organizations/apis/v1alpha1"
)

// accountRef names ACK's Account; the generated references code reads it,
// and the generator writes no RBAC marker for a kind of the same service
// that is not ours.
// +kubebuilder:rbac:groups=organizations.services.k8s.aws,resources=accounts,verbs=get;list
// +kubebuilder:rbac:groups=organizations.services.k8s.aws,resources=accounts/status,verbs=get;list

// recordOwn records the account of a registration a read found, unless it is
// another's: a delete deregisters what is recorded.
func recordOwn(ko *svcapitypes.DelegatedAdministrator) {
	ko.Status.RegisteredAccountID = nil
	if containsFinalizer(ko, FinalizerString) || ackrt.NeedAdoption(&resource{ko}) {
		ko.Status.RegisteredAccountID = ko.Spec.AccountID
	}
}

// own is r with the account to read. The generated read takes the first
// administrator listed when it has no account to match, and the delete then
// deregisters that one, so the account must be known here.
//
// ACK's runtime ignores a reference that does not resolve when it deletes,
// and accountRef can come to mean another account. What a delete
// deregisters is therefore the account this object registered, wherever
// accountRef leads by then. The error is never NotFound when that is not
// known: the runtime would take the registration as already gone.
func (rm *resourceManager) own(ctx context.Context, r *resource) (*resource, error) {
	ko := r.ko
	account, old := aws.ToString(ko.Spec.AccountID), aws.ToString(ko.Status.RegisteredAccountID)
	recorded := old != "" && containsFinalizer(ko, FinalizerString)
	switch {
	case recorded && r.IsBeingDeleted():
		ko = ko.DeepCopy()
		ko.Spec.AccountID = &old
		return &resource{ko}, nil
	case account == "":
		return nil, errors.New("which account this object registered is not known, so nothing is read or deregistered: give spec.accountID in place of accountRef")
	case r.IsBeingDeleted() && ko.Spec.AccountRef != nil && !arnNames(ko, account):
		// Made before the status recorded the account, or never synced.
		return nil, fmt.Errorf("accountRef means %s, and the status does not name that account, so nothing is deregistered: give spec.accountID in place of accountRef", account)
	case !recorded || old == account:
		return r, nil
	}
	// The account changed. The new one is registered only if the old one no
	// longer is, and one that is registered already is not this object's.
	input := &svcsdk.ListDelegatedAdministratorsInput{ServicePrincipal: ko.Spec.ServicePrincipal}
	resp, err := rm.sdkapi.ListDelegatedAdministrators(ctx, input)
	rm.metrics.RecordAPICall("READ_MANY", "ListDelegatedAdministrators", err)
	if err == nil {
		err = rm.readAllAdministrators(ctx, input, resp)
	}
	if err != nil {
		return nil, err
	}
	registered := func(id string) bool {
		return slices.ContainsFunc(resp.DelegatedAdministrators, func(a svcsdktypes.DelegatedAdministrator) bool {
			return aws.ToString(a.Id) == id
		})
	}
	if registered(old) {
		return nil, ackerr.NewTerminalError(fmt.Errorf("accountRef now means account %s, and this object registered account %s: delete this object, which deregisters that, and make another", account, old))
	}
	if registered(account) {
		return nil, ackerr.NewTerminalError(fmt.Errorf("accountRef now means account %s, which is registered already, and nothing records that this object did it: delete this object, which leaves that registered, and make another", account))
	}
	return nil, ackerr.NotFound
}

// arnNames reports whether the ARN in the status, an account's, is id's.
func arnNames(ko *svcapitypes.DelegatedAdministrator, id string) bool {
	m := ko.Status.ACKResourceMetadata
	return m != nil && m.ARN != nil && strings.HasSuffix(string(*m.ARN), "/"+id)
}

// readAllAdministrators reads the rest of ListDelegatedAdministrators'
// pages into resp, so the generated match on accountID sees every one.
func (rm *resourceManager) readAllAdministrators(
	ctx context.Context,
	input *svcsdk.ListDelegatedAdministratorsInput,
	resp *svcsdk.ListDelegatedAdministratorsOutput,
) error {
	for resp.NextToken != nil && *resp.NextToken != "" {
		next := *input
		next.NextToken = resp.NextToken
		page, err := rm.sdkapi.ListDelegatedAdministrators(ctx, &next)
		rm.metrics.RecordAPICall("READ_MANY", "ListDelegatedAdministrators", err)
		if err != nil {
			return err
		}
		resp.DelegatedAdministrators = append(resp.DelegatedAdministrators, page.DelegatedAdministrators...)
		resp.NextToken = page.NextToken
	}
	return nil
}

// alreadyDeregistered reports whether DeregisterDelegatedAdministrator
// failed because the account is no longer the service's delegated
// administrator, or no longer in the organization.
func alreadyDeregistered(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrorCode() {
	case "AccountNotRegisteredException", "AccountNotFoundException":
		return true
	}
	return false
}
