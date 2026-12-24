// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package replication_group

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/slot"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/elasticache/apis/v1alpha1"
)

// slotManager is what slot.Wrap needs of a controller manager.
type slotManager struct{ rec *record.FakeRecorder }

func (m slotManager) GetEventRecorderFor(string) record.EventRecorder { return m.rec }
func (slotManager) GetClient() client.Client                          { return nil }

// heldGroup is ElastiCache with one available replication group, rg-1,
// tagged as holder's. tagError, when set, is the code ListTagsForResource
// fails with.
type heldGroup struct {
	holder   string
	tagError string
	deletes  int
}

func (h *heldGroup) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	action := r.FormValue("Action")
	const group = `<ReplicationGroupId>rg-1</ReplicationGroupId>` +
		`<ARN>arn:aws:elasticache:us-west-2:111122223333:replicationgroup:rg-1</ARN>` +
		`<AuthTokenEnabled>true</AuthTokenEnabled>`
	result := ""
	switch action {
	case "DescribeReplicationGroups":
		result = `<ReplicationGroups><ReplicationGroup>` + group + `<Status>available</Status></ReplicationGroup></ReplicationGroups>`
	case "ListTagsForResource":
		if h.tagError != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `<ErrorResponse><Error><Type>Sender</Type><Code>%s</Code></Error></ErrorResponse>`, h.tagError)
			return
		}
		result = fmt.Sprintf(`<TagList><Tag><Key>%s</Key><Value>%s</Value></Tag></TagList>`, slot.TagKey, h.holder)
	case "DeleteReplicationGroup":
		h.deletes++
		result = `<ReplicationGroup>` + group + `<Status>deleting</Status></ReplicationGroup>`
	}
	_, _ = fmt.Fprintf(w, `<%[1]sResponse><%[1]sResult>%[2]s</%[1]sResult></%[1]sResponse>`, action, result)
}

// groupWithoutSecret is rg-1 in the cluster, its auth token's Secret gone.
func groupWithoutSecret() *resource {
	ref := &ackv1alpha1.SecretKeyReference{Key: "token"}
	ref.Name = "redis-auth"
	return &resource{&svcapitypes.ReplicationGroup{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "rg",
			Annotations: map[string]string{AnnotationLastAuthTokenSHA256: sha256Of("secret-v1")},
		},
		Spec: svcapitypes.ReplicationGroupSpec{ReplicationGroupID: aws.String("rg-1"), AuthToken: ref},
	}}
}

// managerInSlot is the kind's manager against api, as the slot ("" for
// none) runs it, with no Secret to read.
func managerInSlot(t *testing.T, api *heldGroup, inSlot string) (acktypes.AWSResourceManager, *record.FakeRecorder) {
	t.Helper()
	s := httptest.NewServer(api)
	t.Cleanup(s.Close)
	rec := record.NewFakeRecorder(4)
	factories := slot.Wrap([]acktypes.AWSResourceManagerFactory{newResourceManagerFactory()}, inSlot, slotManager{rec}, slot.GeneratedTags)
	rm, err := factories[0].ManagerFor(ackcfg.Config{}, fakeaws.MustParse(s.URL, fakeaws.Loopback).Config("us-west-2"),
		logr.Discard(), ackmetrics.NewMetrics("elasticache"), &fakeSecretReconciler{err: ackerr.SecretNotFound}, "111122223333", "us-west-2", "")
	if err != nil {
		t.Fatal(err)
	}
	return rm, rec
}

// Deleting a namespace removes the object and its auth token's Secret
// together, so the Secret can be gone first. That must not keep the
// replication group, with a version slot or without.
func TestDeleteWithoutTheAuthTokenSecret(t *testing.T) {
	for _, c := range []struct {
		name, slot, holder, tagError string
		deleted, refused             bool
	}{
		{name: "no slot", holder: "blue", deleted: true},
		{name: "its own slot", slot: "blue", holder: "blue", deleted: true},
		{name: "another slot's", slot: "blue", holder: "green", refused: true},
		{name: "tags that cannot be read", slot: "blue", holder: "blue", tagError: "AccessDenied"},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := &heldGroup{holder: c.holder, tagError: c.tagError}
			rm, rec := managerInSlot(t, api, c.slot)
			group := groupWithoutSecret()
			now := metav1.Now()
			group.ko.DeletionTimestamp = &now
			// The declared tags are not the lease: ElastiCache's are.
			group.ko.Spec.Tags = []*svcapitypes.Tag{{Key: aws.String(slot.TagKey), Value: aws.String("blue")}}

			// As ACK's runtime deletes: ReadOne, then Delete.
			ctx := context.Background()
			observed, err := rm.ReadOne(ctx, group)
			if err == nil {
				_, err = rm.Delete(ctx, observed)
			}
			if c.deleted && (!errors.Is(err, requeueWaitWhileDeleting) || api.deletes != 1) {
				t.Errorf("error %v, %d deletes; want one delete, then the wait for it", err, api.deletes)
			}
			if !c.deleted && (err == nil || errors.Is(err, ackerr.NotFound) || api.deletes != 0) {
				t.Errorf("error %v, %d deletes; want an error and no delete", err, api.deletes)
			}
			if refused := len(rec.Events) > 0; refused != c.refused {
				t.Errorf("refused by the slot guard: %v, want %v", refused, c.refused)
			}
		})
	}
}

// A replication group that is not being deleted still needs its Secret.
func TestReadNeedsTheAuthTokenSecret(t *testing.T) {
	for _, inSlot := range []string{"", "blue"} {
		rm, _ := managerInSlot(t, &heldGroup{holder: "blue"}, inSlot)
		if _, err := rm.ReadOne(context.Background(), groupWithoutSecret()); !errors.Is(err, ackerr.Terminal) {
			t.Errorf("slot %q: error %v, want a terminal one", inSlot, err)
		}
	}
}
