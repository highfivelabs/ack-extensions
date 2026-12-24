// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package delegated_administrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	ackorg "github.com/aws-controllers-k8s/organizations-controller/apis/v1alpha1"
	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/organizations/apis/v1alpha1"
)

const service = "guardduty.amazonaws.com"

// org stands for Organizations: one service's delegated administrators, in
// the order it lists them. It records which were deregistered.
type org struct{ admins, deregistered []string }

func (o *org) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct{ AccountId, ServicePrincipal string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	out := map[string]any{}
	_, op, _ := strings.Cut(r.Header.Get("X-Amz-Target"), ".")
	switch {
	case in.ServicePrincipal != service:
		w.WriteHeader(http.StatusBadRequest)
		out["__type"] = "InvalidInputException"
	case op == "ListDelegatedAdministrators":
		list := []map[string]string{}
		for _, id := range o.admins {
			list = append(list, map[string]string{"Id": id, "Arn": arn(id)})
		}
		out["DelegatedAdministrators"] = list
	case op == "RegisterDelegatedAdministrator" && slices.Contains(o.admins, in.AccountId):
		w.WriteHeader(http.StatusBadRequest)
		out["__type"] = "AccountAlreadyRegisteredException"
	case op == "RegisterDelegatedAdministrator":
		o.admins = append(o.admins, in.AccountId)
	case op == "DeregisterDelegatedAdministrator":
		o.deregistered = append(o.deregistered, in.AccountId)
	}
	_ = json.NewEncoder(w).Encode(out)
}

func arn(account string) string {
	return "arn:aws:organizations::111111111111:account/o-1/" + account
}

func managerFor(t *testing.T, api http.Handler) acktypes.AWSResourceManager {
	t.Helper()
	s := httptest.NewServer(api)
	t.Cleanup(s.Close)
	rm, err := newResourceManagerFactory().ManagerFor(ackcfg.Config{}, fakeaws.MustParse(s.URL, fakeaws.Loopback).Config("us-east-1"),
		logr.Discard(), ackmetrics.NewMetrics("organizations"), nil, "111111111111", "us-east-1", "")
	if err != nil {
		t.Fatal(err)
	}
	return rm
}

func account(id string, synced corev1.ConditionStatus) client.Object {
	return &ackorg.Account{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "account"},
		Status: ackorg.AccountStatus{AccountID: &id, Conditions: []*ackv1alpha1.Condition{{Type: ackv1alpha1.ConditionTypeResourceSynced, Status: synced}}}}
}

func reader(objs ...client.Object) client.Reader {
	scheme := runtime.NewScheme()
	_ = svcapitypes.AddToScheme(scheme)
	_ = ackorg.AddToScheme(scheme)
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

// administrator is a managed DelegatedAdministrator that names its account
// by reference.
func administrator() *svcapitypes.DelegatedAdministrator {
	return &svcapitypes.DelegatedAdministrator{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "a", Finalizers: []string{FinalizerString}},
		Spec: svcapitypes.DelegatedAdministratorSpec{ServicePrincipal: aws.String(service),
			AccountRef: &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String("account")}}},
	}
}

// made is an administrator as the controller leaves it once it has
// registered "mine" and synced.
func made(t *testing.T, rm acktypes.AWSResourceManager) *svcapitypes.DelegatedAdministrator {
	t.Helper()
	ctx := context.Background()
	res, _, err := rm.ResolveReferences(ctx, reader(account("mine", "True")), &resource{administrator()})
	if err != nil {
		t.Fatal(err)
	}
	created, err := rm.Create(ctx, res)
	if err != nil {
		t.Fatal(err)
	}
	read, err := rm.ReadOne(ctx, created)
	if err != nil {
		t.Fatal(err)
	}
	return rm.ClearResolvedReferences(read).(*resource).ko
}

// remove deletes as ACK's runtime does: it ignores an error from resolving
// the reference, and takes NotFound from the read as already deleted.
func remove(rm acktypes.AWSResourceManager, ko *svcapitypes.DelegatedAdministrator, objs ...client.Object) (gone bool, err error) {
	ctx := context.Background()
	now := metav1.Now()
	ko.DeletionTimestamp = &now
	res, _, _ := rm.ResolveReferences(ctx, reader(objs...), &resource{ko})
	observed, err := rm.ReadOne(ctx, res)
	if errors.Is(err, ackerr.NotFound) {
		return true, nil
	}
	if err == nil {
		_, err = rm.Delete(ctx, observed)
	}
	return err == nil, err
}

// A delete deregisters the account the object registered, or nothing.
func TestDeleteDeregistersOnlyItsOwn(t *testing.T) {
	for _, c := range []struct {
		name         string
		objs         []client.Object
		explicit     string // spec.accountID instead of accountRef
		deregistered bool   // before the delete, by someone else
	}{
		{name: "the reference resolves", objs: []client.Object{account("mine", "True")}},
		{name: "the account is gone"},
		{name: "the account is not synced", objs: []client.Object{account("mine", "False")}},
		{name: "accountRef now names another account", objs: []client.Object{account("someone-elses", "True")}},
		{name: "accountID is given and is another", explicit: "someone-elses"},
		{name: "already deregistered", deregistered: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := &org{admins: []string{"someone-elses"}}
			rm := managerFor(t, api)
			ko := made(t, rm)
			want := []string{"mine"}
			if c.deregistered {
				api.admins, want = []string{"someone-elses"}, nil
			}
			if c.explicit != "" {
				ko.Spec.AccountRef, ko.Spec.AccountID = nil, &c.explicit
			}
			gone, err := remove(rm, ko, c.objs...)
			if err != nil || !gone || !slices.Equal(api.deregistered, want) {
				t.Errorf("gone %v (%v), deregistered %q; want %q", gone, err, api.deregistered, want)
			}
		})
	}
}

// An object made before the status recorded what it registered.
func TestDeleteWithNothingRecorded(t *testing.T) {
	for _, c := range []struct {
		name, arn, explicit string
		objs                []client.Object
		want                []string // nil: refused, nothing deregistered
	}{
		{name: "the reference resolves", arn: arn("mine"), objs: []client.Object{account("mine", "True")}, want: []string{"mine"}},
		{name: "the account is gone", arn: arn("mine")},
		{name: "no ARN either, and the account is gone"},
		{name: "no ARN either, and the reference resolves", objs: []client.Object{account("mine", "True")}},
		{name: "the account is not the one in the ARN", arn: arn("other"), objs: []client.Object{account("mine", "True")}},
		{name: "the ID is given", arn: arn("other"), explicit: "mine", want: []string{"mine"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := &org{admins: []string{"someone-elses", "mine"}}
			ko := administrator()
			if c.arn != "" {
				ko.Status.ACKResourceMetadata = &ackv1alpha1.ResourceMetadata{ARN: (*ackv1alpha1.AWSResourceName)(&c.arn)}
			}
			if c.explicit != "" {
				ko.Spec.AccountRef, ko.Spec.AccountID = nil, &c.explicit
			}
			gone, err := remove(managerFor(t, api), ko, c.objs...)
			if gone != (c.want != nil) || (err == nil) != gone || !slices.Equal(api.deregistered, c.want) {
				t.Errorf("gone %v (%v), deregistered %q; want %q", gone, err, api.deregistered, c.want)
			}
		})
	}
}

// A read never takes an administrator it was not asked for.
func TestReadNeedsTheAccount(t *testing.T) {
	ko := administrator()
	ko.Finalizers = nil
	got, err := managerFor(t, &org{admins: []string{"someone-elses"}}).ReadOne(context.Background(), &resource{ko})
	if err == nil || errors.Is(err, ackerr.NotFound) {
		t.Errorf("read %+v (%v), want an error", got, err)
	}
}

// A reference that comes to mean another account does not make the object
// take over a registration it never made, which its delete would then
// remove.
func TestChangedReference(t *testing.T) {
	for _, c := range []struct {
		name    string
		admins  []string // after the reference changed to "new"
		refused bool
	}{
		{name: "the old account is still registered", admins: []string{"mine"}, refused: true},
		{name: "both are registered", admins: []string{"mine", "new"}, refused: true},
		{name: "only the new one is, by someone else", admins: []string{"new"}, refused: true},
		{name: "neither is registered"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			api := &org{}
			rm := managerFor(t, api)
			ko := made(t, rm)
			api.admins = c.admins
			res, _, err := rm.ResolveReferences(ctx, reader(account("new", "True")), &resource{ko})
			if err != nil {
				t.Fatal(err)
			}
			_, err = rm.ReadOne(ctx, res)
			if c.refused {
				if !errors.Is(err, ackerr.Terminal) {
					t.Fatalf("read: %v, want a refusal", err)
				}
				return
			}
			if !errors.Is(err, ackerr.NotFound) {
				t.Fatalf("read: %v, want NotFound, so that the new account is registered", err)
			}
			created, err := rm.Create(ctx, res)
			if err != nil {
				t.Fatal(err)
			}
			next := rm.ClearResolvedReferences(created).(*resource).ko
			if gone, err := remove(rm, next); !gone || !slices.Equal(api.deregistered, []string{"new"}) {
				t.Errorf("gone %v (%v), deregistered %q", gone, err, api.deregistered)
			}
		})
	}
}

// What was only read, or failed to register, is not recorded as this
// object's.
func TestRecordsOnlyItsOwn(t *testing.T) {
	ctx := context.Background()
	rm := managerFor(t, &org{admins: []string{"mine"}})
	read := func(change func(*svcapitypes.DelegatedAdministrator)) *svcapitypes.DelegatedAdministrator {
		ko := administrator()
		ko.Spec.AccountRef, ko.Spec.AccountID = nil, aws.String("mine")
		change(ko)
		got, err := rm.ReadOne(ctx, &resource{ko})
		if err != nil {
			t.Fatal(err)
		}
		return got.(*resource).ko
	}
	for name, c := range map[string]struct {
		change func(*svcapitypes.DelegatedAdministrator)
		want   string
	}{
		"managed":   {func(*svcapitypes.DelegatedAdministrator) {}, "mine"},
		"another's": {func(ko *svcapitypes.DelegatedAdministrator) { ko.Finalizers = nil }, ""},
		"adopting": {func(ko *svcapitypes.DelegatedAdministrator) {
			ko.Finalizers, ko.Annotations = nil, map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt-or-create"}
		}, "mine"},
	} {
		if got := aws.ToString(read(c.change).Status.RegisteredAccountID); got != c.want {
			t.Errorf("%s: recorded %q, want %q", name, got, c.want)
		}
	}
	failed, err := rm.Create(ctx, &resource{read(func(*svcapitypes.DelegatedAdministrator) {})})
	if err == nil {
		t.Fatal("registered twice")
	}
	if got := aws.ToString(failed.(*resource).ko.Status.RegisteredAccountID); got != "" {
		t.Errorf("a failed create kept %q", got)
	}
}
