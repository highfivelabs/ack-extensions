// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package policy_attachment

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

const arnPrefix = "arn:aws:organizations::111111111111:"

// org stands for Organizations: the targets of each policy, in the order it
// lists them. It records what was detached, as "policy target".
type org struct {
	targets  map[string][]string
	detached []string
}

func (o *org) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct{ PolicyId, TargetId string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	fail := func(code string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"__type": code})
	}
	targets, ok := o.targets[in.PolicyId]
	if !ok {
		fail("PolicyNotFoundException")
		return
	}
	out := map[string]any{}
	switch _, op, _ := strings.Cut(r.Header.Get("X-Amz-Target"), "."); op {
	case "ListTargetsForPolicy":
		list := []map[string]string{}
		for _, id := range targets {
			list = append(list, map[string]string{"TargetId": id, "Arn": arnPrefix + "ou/o-1/" + id})
		}
		out["Targets"] = list
	case "AttachPolicy":
		if slices.Contains(targets, in.TargetId) {
			fail("DuplicatePolicyAttachmentException")
			return
		}
		o.targets[in.PolicyId] = append(targets, in.TargetId)
	case "DetachPolicy":
		o.detached = append(o.detached, in.PolicyId+" "+in.TargetId)
	}
	_ = json.NewEncoder(w).Encode(out)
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

func synced(status corev1.ConditionStatus) []*ackv1alpha1.Condition {
	return []*ackv1alpha1.Condition{{Type: ackv1alpha1.ConditionTypeResourceSynced, Status: status}}
}

func ou(id string, status corev1.ConditionStatus) client.Object {
	return &ackorg.OrganizationalUnit{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "ou"},
		Status: ackorg.OrganizationalUnitStatus{ID: &id, Conditions: synced(status)}}
}

func policy(id string, status corev1.ConditionStatus) client.Object {
	return &svcapitypes.Policy{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "policy"},
		Status: svcapitypes.PolicyStatus{ID: &id, Conditions: synced(status)}}
}

func reader(objs ...client.Object) client.Reader {
	scheme := runtime.NewScheme()
	_ = svcapitypes.AddToScheme(scheme)
	_ = ackorg.AddToScheme(scheme)
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func ref(name string) *ackv1alpha1.AWSResourceReferenceWrapper {
	return &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: &name}}
}

// attachment is a managed PolicyAttachment that names both by reference.
func attachment() *svcapitypes.PolicyAttachment {
	return &svcapitypes.PolicyAttachment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "a", Finalizers: []string{FinalizerString}},
		Spec:       svcapitypes.PolicyAttachmentSpec{PolicyRef: ref("policy"), TargetRef: ref("ou")},
	}
}

// made is an attachment as the controller leaves it once it has attached
// p-mine to ou-mine and synced.
func made(t *testing.T, rm acktypes.AWSResourceManager) *svcapitypes.PolicyAttachment {
	t.Helper()
	ctx := context.Background()
	res, _, err := rm.ResolveReferences(ctx, reader(policy("p-mine", "True"), ou("ou-mine", "True")), &resource{attachment()})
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
// the references, and takes NotFound from the read as already deleted.
func remove(rm acktypes.AWSResourceManager, ko *svcapitypes.PolicyAttachment, objs ...client.Object) (gone bool, err error) {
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

// A delete detaches what the object attached, or nothing.
func TestDeleteDetachesOnlyItsOwn(t *testing.T) {
	explicit := func(policy, target string) func(*svcapitypes.PolicyAttachment) {
		return func(ko *svcapitypes.PolicyAttachment) {
			ko.Spec = svcapitypes.PolicyAttachmentSpec{PolicyID: &policy, TargetID: &target}
		}
	}
	for _, c := range []struct {
		name     string
		change   func(*svcapitypes.PolicyAttachment)
		objs     []client.Object
		detached bool // before the delete, by someone else
	}{
		{name: "both references resolve", objs: []client.Object{policy("p-mine", "True"), ou("ou-mine", "True")}},
		{name: "the target is gone", objs: []client.Object{policy("p-mine", "True")}},
		{name: "the target is not synced", objs: []client.Object{policy("p-mine", "True"), ou("ou-mine", "False")}},
		{name: "the policy is gone", objs: []client.Object{ou("ou-mine", "True")}},
		{name: "both are gone"},
		{name: "targetRef now names another target", objs: []client.Object{policy("p-mine", "True"), ou("r-SOMEONE-ELSES", "True")}},
		{name: "policyRef now names another policy", objs: []client.Object{policy("p-another", "True"), ou("ou-mine", "True")}},
		{name: "the IDs are given and are others", change: explicit("p-another", "r-SOMEONE-ELSES")},
		{name: "already detached", detached: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := &org{targets: map[string][]string{"p-mine": {"r-SOMEONE-ELSES"}, "p-another": {"r-SOMEONE-ELSES", "ou-mine"}}}
			rm := managerFor(t, api)
			ko := made(t, rm)
			var want []string
			if c.detached {
				api.targets["p-mine"] = []string{"r-SOMEONE-ELSES"}
			} else {
				want = []string{"p-mine ou-mine"}
			}
			if c.change != nil {
				c.change(ko)
			}
			gone, err := remove(rm, ko, c.objs...)
			if err != nil || !gone || !slices.Equal(api.detached, want) {
				t.Errorf("gone %v (%v), detached %q; want %q", gone, err, api.detached, want)
			}
		})
	}
}

// An object made before the status recorded what it attached.
func TestDeleteWithNothingRecorded(t *testing.T) {
	arn := func(target string) *ackv1alpha1.ResourceMetadata {
		a := ackv1alpha1.AWSResourceName(arnPrefix + "ou/o-1/" + target)
		return &ackv1alpha1.ResourceMetadata{ARN: &a}
	}
	both := []client.Object{policy("p-mine", "True"), ou("ou-mine", "True")}
	policyGiven := &svcapitypes.PolicyAttachmentSpec{PolicyID: aws.String("p-mine"), TargetRef: ref("ou")}
	for _, c := range []struct {
		name string
		meta *ackv1alpha1.ResourceMetadata
		spec *svcapitypes.PolicyAttachmentSpec
		objs []client.Object
		want []string // nil: refused, nothing detached
	}{
		{name: "the policy is given and the ARN confirms the target", meta: arn("ou-mine"), spec: policyGiven, objs: both, want: []string{"p-mine ou-mine"}},
		{name: "nothing confirms the policy", meta: arn("ou-mine"), objs: both},
		{name: "nothing confirms the target", spec: policyGiven, objs: both},
		{name: "the target is gone", meta: arn("ou-mine"), objs: both[:1]},
		{name: "the policy is gone", meta: arn("ou-mine"), objs: both[1:]},
		{name: "no ARN either, and the target is gone", objs: both[:1]},
		{name: "the target is not the one in the ARN", meta: arn("ou-other"), spec: policyGiven, objs: both},
		{name: "the IDs are given", meta: arn("ou-other"), spec: &svcapitypes.PolicyAttachmentSpec{PolicyID: aws.String("p-mine"), TargetID: aws.String("ou-mine")}, want: []string{"p-mine ou-mine"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := &org{targets: map[string][]string{"p-mine": {"r-SOMEONE-ELSES", "ou-mine"}}}
			ko := attachment()
			ko.Status.ACKResourceMetadata = c.meta
			if c.spec != nil {
				ko.Spec = *c.spec
			}
			gone, err := remove(managerFor(t, api), ko, c.objs...)
			if gone != (c.want != nil) || (err == nil) != gone || !slices.Equal(api.detached, c.want) {
				t.Errorf("gone %v (%v), detached %q; want %q", gone, err, api.detached, c.want)
			}
		})
	}
}

// A read never takes a target it was not asked for: an adopted object that
// names no target would take the first one listed.
func TestReadNeedsBothIDs(t *testing.T) {
	for name, spec := range map[string]svcapitypes.PolicyAttachmentSpec{
		"no target": {PolicyID: aws.String("p-mine")},
		"no policy": {TargetID: aws.String("ou-mine")},
	} {
		t.Run(name, func(t *testing.T) {
			ko := attachment()
			ko.Finalizers, ko.Spec = nil, spec
			got, err := managerFor(t, &org{targets: map[string][]string{"p-mine": {"r-SOMEONE-ELSES"}}}).ReadOne(context.Background(), &resource{ko})
			if err == nil || errors.Is(err, ackerr.NotFound) {
				t.Errorf("read %+v (%v), want an error", got, err)
			}
		})
	}
}

// A reference that comes to mean another policy or target does not make the
// object take over an attachment it never made, which its delete would then
// remove.
func TestChangedReference(t *testing.T) {
	for _, c := range []struct {
		name    string
		targets []string // p-mine's, after the reference changed to ou-new
		refused bool
	}{
		{name: "the old attachment is still there", targets: []string{"ou-mine"}, refused: true},
		{name: "both are there", targets: []string{"ou-mine", "ou-new"}, refused: true},
		{name: "only another's is there", targets: []string{"ou-new"}, refused: true},
		{name: "neither is there"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			api := &org{targets: map[string][]string{"p-mine": {}}}
			rm := managerFor(t, api)
			ko := made(t, rm)
			api.targets["p-mine"] = c.targets
			objs := []client.Object{policy("p-mine", "True"), ou("ou-new", "True")}
			res, _, err := rm.ResolveReferences(ctx, reader(objs...), &resource{ko})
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
				t.Fatalf("read: %v, want NotFound, so that it is attached to the new target", err)
			}
			created, err := rm.Create(ctx, res)
			if err != nil {
				t.Fatal(err)
			}
			next := rm.ClearResolvedReferences(created).(*resource).ko
			if gone, err := remove(rm, next); !gone || !slices.Equal(api.detached, []string{"p-mine ou-new"}) {
				t.Errorf("gone %v (%v), detached %q", gone, err, api.detached)
			}
		})
	}
}

// What was only read, or failed to attach, is not recorded as this object's.
func TestRecordsOnlyItsOwn(t *testing.T) {
	ctx := context.Background()
	rm := managerFor(t, &org{targets: map[string][]string{"p-mine": {"ou-mine"}}})
	read := func(change func(*svcapitypes.PolicyAttachment)) *svcapitypes.PolicyAttachment {
		ko := attachment()
		ko.Spec = svcapitypes.PolicyAttachmentSpec{PolicyID: aws.String("p-mine"), TargetID: aws.String("ou-mine")}
		change(ko)
		got, err := rm.ReadOne(ctx, &resource{ko})
		if err != nil {
			t.Fatal(err)
		}
		return got.(*resource).ko
	}
	for name, c := range map[string]struct {
		change func(*svcapitypes.PolicyAttachment)
		want   bool
	}{
		"managed":   {func(*svcapitypes.PolicyAttachment) {}, true},
		"another's": {func(ko *svcapitypes.PolicyAttachment) { ko.Finalizers = nil }, false},
		"adopting": {func(ko *svcapitypes.PolicyAttachment) {
			ko.Finalizers, ko.Annotations = nil, map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt-or-create"}
		}, true},
	} {
		if p, target := attached(read(c.change)); (p == "p-mine" && target == "ou-mine") != c.want {
			t.Errorf("%s: recorded %q %q, want recorded: %v", name, p, target, c.want)
		}
	}
	failed, err := rm.Create(ctx, &resource{read(func(*svcapitypes.PolicyAttachment) {})})
	if err == nil {
		t.Fatal("attached twice")
	}
	if p, target := attached(failed.(*resource).ko); p != "" || target != "" {
		t.Errorf("a failed create kept %q %q", p, target)
	}
}
