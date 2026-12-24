// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package object

import (
	"context"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/slot"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/s3/apis/v1alpha1"
)

// buckets stands for S3: every bucket has every key, held by slot blue. It
// records what was deleted, as "bucket/key".
type buckets struct{ deletes []string }

func (b *buckets) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodHead:
		w.Header().Set("ETag", `"original"`)
		w.Header().Set("Content-Length", "5")
	case r.Method == http.MethodDelete:
		b.deletes = append(b.deletes, strings.TrimPrefix(r.URL.Path, "/"))
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Query().Has("tagging"):
		_, _ = w.Write([]byte("<Tagging><TagSet><Tag><Key>" + slot.TagKey + "</Key><Value>blue</Value></Tag></TagSet></Tagging>"))
	default:
		_, _ = w.Write([]byte("hello"))
	}
}

func managerFor(t *testing.T, api http.Handler, slotName string) acktypes.AWSResourceManager {
	t.Helper()
	s := httptest.NewServer(api)
	t.Cleanup(s.Close)
	factories := slot.Wrap([]acktypes.AWSResourceManagerFactory{newResourceManagerFactory()}, slotName,
		slotManager{record.NewFakeRecorder(4)}, slot.GeneratedTags)
	rm, err := factories[0].ManagerFor(ackcfg.Config{UsePathStyle: true, Partition: "aws"}, fakeaws.MustParse(s.URL, fakeaws.Loopback).Config("us-west-2"),
		logr.Discard(), ackmetrics.NewMetrics("s3"), nil, "", "us-west-2", "")
	if err != nil {
		t.Fatal(err)
	}
	return rm
}

func ackBucket(name, bucket, synced string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"name": bucket},
		"status": map[string]any{"conditions": []any{map[string]any{"type": string(ackv1alpha1.ConditionTypeResourceSynced), "status": synced}}},
	}}
	u.SetGroupVersionKind(ackBucketGVK)
	u.SetNamespace("default")
	u.SetName(name)
	return u
}

// objectIn is an Object this controller manages, in the Bucket ref names.
func objectIn(ref, arn string) *svcapitypes.Object {
	ko := &svcapitypes.Object{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "o", Finalizers: []string{FinalizerString}},
		Spec: svcapitypes.ObjectSpec{Key: aws.String("a/b:c"), Content: aws.String("hello"),
			BucketRef: &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String(ref)}}},
	}
	if arn != "" {
		ko.Status.ACKResourceMetadata = &ackv1alpha1.ResourceMetadata{ARN: (*ackv1alpha1.AWSResourceName)(&arn)}
	}
	return ko
}

func reader(objs ...client.Object) client.Reader {
	return fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithObjects(objs...).Build()
}

// TestDeleteWithoutTheBucketObject deletes as ACK's runtime does: it
// ignores an error from resolving the references, and takes NotFound from
// the read as already deleted.
func TestDeleteWithoutTheBucketObject(t *testing.T) {
	const recorded = "arn:aws:s3:::site-123/a/b:c"
	for _, c := range []struct {
		name     string
		arn      string
		buckets  []client.Object
		explicit string // spec.bucketName instead of bucketRef
		deletes  []string
		gone     bool // the read says there is nothing to delete
	}{
		{name: "the Bucket is synced", arn: recorded, buckets: []client.Object{ackBucket("site", "site-123", "True")}, deletes: []string{"site-123/a/b:c"}},
		{name: "the Bucket is gone", arn: recorded, deletes: []string{"site-123/a/b:c"}},
		{name: "the Bucket is not synced", arn: recorded, buckets: []client.Object{ackBucket("site", "site-123", "False")}, deletes: []string{"site-123/a/b:c"}},
		{name: "another partition", arn: "arn:aws-cn:s3:::site-123/a/b:c", deletes: []string{"site-123/a/b:c"}},
		{name: "bucketRef now names another bucket", arn: recorded, buckets: []client.Object{ackBucket("site", "another", "True")}, deletes: []string{"site-123/a/b:c"}},
		{name: "bucketName now names another bucket", arn: recorded, explicit: "another", deletes: []string{"site-123/a/b:c"}},
		{name: "the ARN names another key", arn: "arn:aws:s3:::site-123/other", buckets: []client.Object{ackBucket("site", "site-123", "True")}},
		{name: "the ARN is not one of S3's", arn: "site-123/a/b:c"},
		{name: "nothing was ever put", gone: true},
	} {
		for _, slotName := range []string{"", "blue"} {
			t.Run(c.name+"/slot="+slotName, func(t *testing.T) {
				api := &buckets{}
				rm := managerFor(t, api, slotName)
				ko := objectIn("site", c.arn)
				now := metav1.Now()
				ko.DeletionTimestamp = &now
				if c.explicit != "" {
					ko.Spec.BucketRef, ko.Spec.BucketName = nil, &c.explicit
				}
				ctx := context.Background()
				res, _, _ := rm.ResolveReferences(ctx, reader(c.buckets...), &resource{ko})
				observed, err := rm.ReadOne(ctx, res)
				if errors.Is(err, ackerr.NotFound) != c.gone {
					t.Fatalf("read error %v; want NotFound: %v", err, c.gone)
				}
				if err == nil {
					_, err = rm.Delete(ctx, observed)
				}
				if (err == nil) != (len(c.deletes) > 0) || !slices.Equal(api.deletes, c.deletes) {
					t.Errorf("error %v, deleted %q; want %q deleted", err, api.deletes, c.deletes)
				}
			})
		}
	}
}

// An Object that has put its S3 object does not take over one in another
// bucket when bucketRef comes to name that bucket: its delete would then
// remove an object it never put, and leave its own behind.
func TestAnotherBucketIsRefused(t *testing.T) {
	const recorded = "arn:aws:s3:::site-123/a/b:c"
	for _, c := range []struct {
		name, bucket, arn string
		unmanaged, refuse bool
	}{
		{name: "the same bucket", bucket: "site-123", arn: recorded},
		{name: "another bucket", bucket: "another", arn: recorded, refuse: true},
		{name: "another bucket, nothing put yet", bucket: "another"},
		{name: "another bucket, for an Object that manages nothing", bucket: "another", arn: recorded, unmanaged: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := &buckets{}
			rm := managerFor(t, api, "")
			ko := objectIn("site", c.arn)
			if c.unmanaged {
				ko.Finalizers = nil
			}
			ctx := context.Background()
			res, _, err := rm.ResolveReferences(ctx, reader(ackBucket("site", c.bucket, "True")), &resource{ko})
			if err != nil {
				t.Fatal(err)
			}
			got, err := rm.ReadOne(ctx, res)
			if errors.Is(err, ackerr.Terminal) != c.refuse || (err != nil) != c.refuse {
				t.Fatalf("read error %v; want a refusal: %v", err, c.refuse)
			}
			if c.refuse {
				if arn := got.(*resource).ko.Status.ACKResourceMetadata.ARN; string(*arn) != recorded {
					t.Errorf("the recorded ARN became %s", *arn)
				}
			}
		})
	}
}

// The recorded ARN is what a delete acts on, so it names only an object
// this one manages, adopts or was told to read.
func TestARNNamesOnlyItsOwnObject(t *testing.T) {
	const other = "arn:aws:s3:::another/a/b:c"
	ctx := context.Background()
	recordedAfterRead := func(t *testing.T, change func(*svcapitypes.Object)) string {
		t.Helper()
		ko := objectIn("site", "")
		ko.Spec.BucketRef, ko.Spec.BucketName = nil, aws.String("another")
		change(ko)
		got, err := managerFor(t, &buckets{}, "").ReadOne(ctx, &resource{ko})
		if err != nil {
			t.Fatal(err)
		}
		return recordedARN(got.(*resource).ko)
	}
	annotated := func(key, value string) func(*svcapitypes.Object) {
		return func(ko *svcapitypes.Object) { ko.Finalizers, ko.Annotations = nil, map[string]string{key: value} }
	}
	for name, c := range map[string]struct {
		change func(*svcapitypes.Object)
		want   string
	}{
		"managed":   {func(*svcapitypes.Object) {}, other},
		"adopting":  {annotated(ackv1alpha1.AnnotationAdoptionPolicy, "adopt-or-create"), other},
		"read-only": {annotated(ackv1alpha1.AnnotationReadOnly, "true"), other},
		"another's": {func(ko *svcapitypes.Object) { ko.Finalizers = nil }, ""},
		"another's, recorded before": {func(ko *svcapitypes.Object) {
			ko.Finalizers = nil
			ko.Status = objectIn("site", other).Status
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := recordedAfterRead(t, c.change); got != c.want {
				t.Errorf("recorded %q, want %q", got, c.want)
			}
		})
	}

	t.Run("a create that fails drops the ARN of an earlier read", func(t *testing.T) {
		ko := objectIn("site", other)
		ko.Spec.BucketName = aws.String("site-123")
		ko.Spec.Content, ko.Spec.ContentBase64 = nil, aws.String("not base64!")
		got, err := managerFor(t, &buckets{}, "").Create(ctx, &resource{ko})
		if err == nil {
			t.Fatal("created")
		}
		if arn := recordedARN(got.(*resource).ko); arn != "" {
			t.Errorf("recorded %q, want none", arn)
		}
	})
}

func TestRecordedBucket(t *testing.T) {
	rm := &resourceManager{awsPartition: "aws"}
	for _, bucket := range []string{"site-123", "arn:aws:s3:us-west-2:123456789012:accesspoint/site"} {
		ko := objectIn("site", "")
		ko.Spec.BucketName = &bucket
		rm.setStatusDefaults(ko)
		rm.setARN(ko)
		if got, err := recordedBucket(ko); err != nil || *got != bucket {
			t.Errorf("bucket %q (%v), want %q", aws.ToString(got), err, bucket)
		}
	}
}
