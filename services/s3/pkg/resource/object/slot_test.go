// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package object

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/slot"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/s3/apis/v1alpha1"
)

// slotManager is what slot.Wrap needs of a controller manager.
type slotManager struct{ rec *record.FakeRecorder }

func (m slotManager) GetEventRecorderFor(string) record.EventRecorder { return m.rec }
func (slotManager) GetClient() client.Client                          { return nil }

// heldObject is S3 with one object, tagged as holder's, that this role may
// not download. tagError, when set, is the code GetObjectTagging fails with.
type heldObject struct {
	holder    string
	tagError  string
	tagStatus int
	deletes   int
}

func (h *heldObject) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodHead:
		w.Header().Set("ETag", `"original"`)
		w.Header().Set("Content-Length", "5")
	case r.Method == http.MethodDelete:
		h.deletes++
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Query().Has("tagging") && h.tagError != "":
		w.WriteHeader(h.tagStatus)
		_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", h.tagError)
	case r.URL.Query().Has("tagging"):
		_, _ = fmt.Fprintf(w, "<Tagging><TagSet><Tag><Key>%s</Key><Value>%s</Value></Tag></TagSet></Tagging>", slot.TagKey, h.holder)
	default:
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
	}
}

// deleteInBlue deletes an object as ACK's runtime does (references resolved
// with any error ignored, ReadOne, Delete) with a manager of slot blue.
// refused is whether the slot guard refused it.
func deleteInBlue(t *testing.T, api *heldObject, spec svcapitypes.ObjectSpec) (refused bool, err error) {
	t.Helper()
	rec := record.NewFakeRecorder(4)
	s := httptest.NewServer(api)
	defer s.Close()
	factories := slot.Wrap([]acktypes.AWSResourceManagerFactory{newResourceManagerFactory()}, "blue", slotManager{rec}, slot.GeneratedTags)
	rm, err := factories[0].ManagerFor(ackcfg.Config{UsePathStyle: true}, fakeaws.MustParse(s.URL, fakeaws.Loopback).Config("us-west-2"),
		logr.Discard(), ackmetrics.NewMetrics("s3"), nil, "", "us-west-2", "")
	if err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	spec.BucketName, spec.Key = aws.String("bucket"), aws.String("object")
	ctx := context.Background()
	res, _, _ := rm.ResolveReferences(ctx, fake.NewClientBuilder().WithScheme(scheme).Build(), &resource{&svcapitypes.Object{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "o", DeletionTimestamp: &now},
		Spec:       spec,
	}})
	observed, err := rm.ReadOne(ctx, res)
	if err == nil {
		_, err = rm.Delete(ctx, observed)
	}
	return len(rec.Events) > 0, err
}

// A manager with a slot reads whose tag the object has before it deletes.
// What stops an object that is not being deleted (its content's ConfigMap
// or Secret is gone, a download refused) must not stop that read.
func TestDeleteInASlot(t *testing.T) {
	for name, spec := range map[string]svcapitypes.ObjectSpec{
		"the content's ConfigMap is gone": {ContentFrom: &svcapitypes.ObjectContentSource{
			ConfigMapKeyRef: &svcapitypes.ObjectKeyRef{Name: "site", Key: "index.html"},
		}},
		"the content's Secret is gone": {ContentFrom: &svcapitypes.ObjectContentSource{
			SecretKeyRef: &svcapitypes.ObjectKeyRef{Name: "creds", Key: "token"},
		}},
		"the download is refused": {Content: aws.String("hello")},
	} {
		t.Run(name, func(t *testing.T) {
			api := &heldObject{holder: "blue"}
			if _, err := deleteInBlue(t, api, spec); err != nil || api.deletes != 1 {
				t.Errorf("held by blue: error %v, %d deletes; want one delete", err, api.deletes)
			}
			// The declared tags are not the lease: S3's are.
			spec.Tags = []*svcapitypes.Tag{{Key: aws.String(slot.TagKey), Value: aws.String("blue")}}
			api = &heldObject{holder: "green"}
			if refused, err := deleteInBlue(t, api, spec); !refused || !errors.Is(err, ackerr.Terminal) || api.deletes != 0 {
				t.Errorf("held by green: refused %v, error %v, %d deletes; want a refusal", refused, err, api.deletes)
			}
		})
	}

	for _, c := range []struct {
		code   string
		status int
		gone   bool
	}{
		{"AccessDenied", http.StatusForbidden, false},
		{"NoSuchKey", http.StatusNotFound, true},
		{"NoSuchBucket", http.StatusNotFound, true},
	} {
		t.Run("reading the tags answers "+c.code, func(t *testing.T) {
			api := &heldObject{holder: "blue", tagError: c.code, tagStatus: c.status}
			_, err := deleteInBlue(t, api, svcapitypes.ObjectSpec{Content: aws.String("hello")})
			// The runtime compares with ==.
			if err == nil || (err == ackerr.NotFound) != c.gone || api.deletes != 0 {
				t.Errorf("error %v, %d deletes; want nothing deleted, and NotFound: %v", err, api.deletes, c.gone)
			}
		})
	}
}

// An object that names no bucket or key is not in S3.
func TestReadTagsNeedsABucketAndKey(t *testing.T) {
	if _, err := (&resourceManager{}).ReadTags(context.Background(), &resource{&svcapitypes.Object{}}); err != ackerr.NotFound {
		t.Fatalf("error %v, want NotFound", err)
	}
}
