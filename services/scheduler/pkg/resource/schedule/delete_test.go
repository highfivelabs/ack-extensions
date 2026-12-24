// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package schedule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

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
	svcapitypes "github.com/highfivelabs/ack-extensions/services/scheduler/apis/v1alpha1"
)

// scheduler stands for EventBridge Scheduler: the schedules it has, as
// "group/name". As AWS does, it takes a request without a group to mean the
// group "default". It records what was deleted.
type scheduler struct{ schedules, deleted []string }

func (s *scheduler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct{ GroupName string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	name := strings.TrimPrefix(r.URL.Path, "/schedules/")
	group := cmp.Or(in.GroupName, r.URL.Query().Get("groupName"), "default")
	id := group + "/" + name
	w.Header().Set("Content-Type", "application/json")
	fail := func(status int, code string) {
		w.Header().Set("X-Amzn-ErrorType", code)
		w.WriteHeader(status)
		_, _ = w.Write([]byte("{}"))
	}
	has := slices.Contains(s.schedules, id)
	out := map[string]any{}
	switch {
	case r.Method == http.MethodPost && has:
		fail(http.StatusConflict, "ConflictException")
		return
	case r.Method == http.MethodPost:
		s.schedules = append(s.schedules, id)
		out["ScheduleArn"] = scheduleARN(id)
	case !has:
		fail(http.StatusNotFound, "ResourceNotFoundException")
		return
	case r.Method == http.MethodGet:
		out = map[string]any{"Arn": scheduleARN(id), "Name": name, "GroupName": group}
	case r.Method == http.MethodDelete:
		s.deleted = append(s.deleted, id)
	}
	_ = json.NewEncoder(w).Encode(out)
}

func scheduleARN(id string) string { return "arn:aws:scheduler:us-west-2:111111111111:schedule/" + id }

func managerFor(t *testing.T, api http.Handler) acktypes.AWSResourceManager {
	t.Helper()
	s := httptest.NewServer(api)
	t.Cleanup(s.Close)
	rm, err := newResourceManagerFactory().ManagerFor(ackcfg.Config{}, fakeaws.MustParse(s.URL, fakeaws.Loopback).Config("us-west-2"),
		logr.Discard(), ackmetrics.NewMetrics("scheduler"), nil, "111111111111", "us-west-2", "")
	if err != nil {
		t.Fatal(err)
	}
	return rm
}

func group(name string, synced corev1.ConditionStatus) client.Object {
	return &svcapitypes.ScheduleGroup{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "group"},
		Spec:   svcapitypes.ScheduleGroupSpec{Name: &name},
		Status: svcapitypes.ScheduleGroupStatus{Conditions: []*ackv1alpha1.Condition{{Type: ackv1alpha1.ConditionTypeResourceSynced, Status: synced}}}}
}

func reader(objs ...client.Object) client.Reader {
	scheme := runtime.NewScheme()
	_ = svcapitypes.AddToScheme(scheme)
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func groupRef() *ackv1alpha1.AWSResourceReferenceWrapper {
	return &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String("group")}}
}

// nightly is a managed Schedule. Its status has the ARN of recorded
// ("group/name"), if any.
func nightly(recorded string) *svcapitypes.Schedule {
	ko := &svcapitypes.Schedule{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nightly", Finalizers: []string{FinalizerString}},
		Spec: svcapitypes.ScheduleSpec{
			Name: aws.String("nightly"), GroupRef: groupRef(), ScheduleExpression: aws.String("rate(1 day)"),
			FlexibleTimeWindow: &svcapitypes.FlexibleTimeWindow{Mode: aws.String("OFF")},
			Target:             &svcapitypes.Target{ARN: aws.String("arn:aws:sqs:us-west-2:111111111111:q"), RoleARN: aws.String("arn:aws:iam::111111111111:role/r")},
		},
	}
	if recorded != "" {
		a := ackv1alpha1.AWSResourceName(scheduleARN(recorded))
		ko.Status.ACKResourceMetadata = &ackv1alpha1.ResourceMetadata{ARN: &a}
	}
	return ko
}

// A delete removes the schedule the object made, or nothing. It deletes as
// ACK's runtime does: it ignores an error from resolving the reference, and
// takes NotFound from the read as already deleted.
func TestDeleteRemovesOnlyItsOwn(t *testing.T) {
	in := func(name string) func(*svcapitypes.ScheduleSpec) {
		return func(s *svcapitypes.ScheduleSpec) {
			s.GroupRef = nil
			if name != "" {
				s.GroupName = &name
			}
		}
	}
	mine, another := group("mine", "True"), group("another", "True")
	for _, c := range []struct {
		name     string
		recorded string
		change   func(*svcapitypes.ScheduleSpec)
		objs     []client.Object
		want     string // "": refused, nothing deleted
	}{
		{name: "the group resolves", recorded: "mine/nightly", objs: []client.Object{mine}, want: "mine/nightly"},
		{name: "the group is gone", recorded: "mine/nightly", want: "mine/nightly"},
		{name: "the group is not synced", recorded: "mine/nightly", objs: []client.Object{group("mine", "False")}, want: "mine/nightly"},
		{name: "groupRef now names another group", recorded: "mine/nightly", objs: []client.Object{another}, want: "mine/nightly"},
		{name: "groupName is given and is another", recorded: "mine/nightly", change: in("another"), want: "mine/nightly"},
		{name: "the group was taken out of the spec", recorded: "mine/nightly", change: in(""), want: "mine/nightly"},
		{name: "in the default group", recorded: "default/nightly", change: in(""), want: "default/nightly"},
		{name: "nothing recorded, the group resolves", objs: []client.Object{mine}},
		{name: "nothing recorded, the group is gone"},
		{name: "nothing recorded, the group is given", change: in("mine"), want: "mine/nightly"},
		{name: "nothing recorded, the default group", change: in(""), want: "default/nightly"},
		// Until now, a read with an unresolved groupRef recorded the
		// default group's schedule of the same name.
		{name: "default recorded, the group is gone", recorded: "default/nightly"},
		{name: "default recorded, the group is another", recorded: "default/nightly", objs: []client.Object{mine}},
		// Nor is it known which of the two this object made once a person
		// gives the group: it may have been made in the default one.
		{name: "default recorded, another group is given", recorded: "default/nightly", change: in("mine")},
		{name: "default recorded, and it is the group", recorded: "default/nightly", objs: []client.Object{group("default", "True")}, want: "default/nightly"},
		{name: "the ARN names another schedule, the group is gone", recorded: "mine/other"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			api := &scheduler{schedules: []string{"default/nightly", "mine/nightly", "another/nightly", "mine/other"}}
			rm := managerFor(t, api)
			ko := nightly(c.recorded)
			now := metav1.Now()
			ko.DeletionTimestamp = &now
			if c.change != nil {
				c.change(&ko.Spec)
			}
			res, _, _ := rm.ResolveReferences(ctx, reader(c.objs...), &resource{ko})
			observed, err := rm.ReadOne(ctx, res)
			if errors.Is(err, ackerr.NotFound) {
				t.Fatal("the read says there is nothing to delete")
			}
			if err == nil {
				_, err = rm.Delete(ctx, observed)
			}
			var want []string
			if c.want != "" {
				want = []string{c.want}
			}
			if (err == nil) != (c.want != "") || !slices.Equal(api.deleted, want) {
				t.Errorf("error %v, deleted %q; want %q", err, api.deleted, want)
			}
		})
	}
}

// A read never takes the default group for a groupRef that does not resolve.
func TestReadNeedsTheGroup(t *testing.T) {
	ko := nightly("")
	ko.Finalizers = nil
	got, err := managerFor(t, &scheduler{schedules: []string{"default/nightly"}}).ReadOne(context.Background(), &resource{ko})
	if err == nil || errors.Is(err, ackerr.NotFound) {
		t.Errorf("read %+v (%v), want an error", got, err)
	}
}

// A group that changes does not make the object take over a schedule it
// never made, which its delete would then remove.
func TestChangedGroup(t *testing.T) {
	for _, c := range []struct {
		name      string
		schedules []string
		refused   bool
	}{
		{name: "the old schedule is still there", schedules: []string{"mine/nightly"}, refused: true},
		{name: "both are there", schedules: []string{"mine/nightly", "another/nightly"}, refused: true},
		{name: "only another's is there", schedules: []string{"another/nightly"}, refused: true},
		{name: "neither is there"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			rm := managerFor(t, &scheduler{schedules: c.schedules})
			res, _, err := rm.ResolveReferences(ctx, reader(group("another", "True")), &resource{nightly("mine/nightly")})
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
				t.Fatalf("read: %v, want NotFound, so that it is made in the new group", err)
			}
			created, err := rm.Create(ctx, res)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(*created.(*resource).ko.Status.ACKResourceMetadata.ARN); got != scheduleARN("another/nightly") {
				t.Errorf("recorded %s", got)
			}
		})
	}
}

// A create that fails leaves no ARN from an earlier read behind: a delete
// acts on it.
func TestFailedCreateRecordsNothing(t *testing.T) {
	ko := nightly("mine/nightly")
	ko.Spec.GroupRef, ko.Spec.GroupName = nil, aws.String("another")
	got, err := managerFor(t, &scheduler{schedules: []string{"another/nightly"}}).Create(context.Background(), &resource{ko})
	if err == nil {
		t.Fatal("made twice")
	}
	if a := got.(*resource).ko.Status.ACKResourceMetadata.ARN; a != nil {
		t.Errorf("recorded %s", *a)
	}
}
