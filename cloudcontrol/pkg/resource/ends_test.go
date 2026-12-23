// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"errors"
	"strings"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// goneAPI is Cloud Control with no such resource; it counts the reads, and
// any other call is not expected.
type goneAPI struct {
	CloudControlAPI
	n int
}

func (g *goneAPI) GetResource(context.Context, *cloudcontrol.GetResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error) {
	g.n++
	return nil, &cctypes.ResourceNotFoundException{}
}

// ACK's runtime makes what a read reports as not found. A cluster that ended
// must not be: the read reports it, keeps its identifier and asks again
// later. Everything else that is gone is made again, and a deleted object
// is let go.
func TestEndsItself(t *testing.T) {
	base := registry.ByTypeName("AWS::EMR::Cluster")
	if base == nil || !base.EndsItself {
		t.Fatal("AWS::EMR::Cluster is not marked endsItself")
	}
	for name, c := range map[string]struct {
		ends, deleting bool
		adoption       string
		id             string
		reads          int
		again          bool
	}{
		"it ended":                   {ends: true, id: "j-1", reads: 1},
		"adopt-or-create, not found": {ends: true, id: "j-1", adoption: "adopt-or-create", reads: 1, again: true},
		"another type":               {id: "j-1", reads: 1, again: true},
		"never made":                 {ends: true, again: true},
		"the object being deleted":   {ends: true, deleting: true, id: "j-1", reads: 1, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			ty := &registry.Type{
				Group: base.Group, Version: base.Version, Kind: base.Kind, Plural: base.Plural,
				TypeName: base.TypeName, SchemaFile: base.SchemaFile, EndsItself: c.ends,
			}
			api := &goneAPI{}
			m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), api: api}
			r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{}}}
			if c.id != "" {
				r.setIdentifier(c.id)
				r.status()["masterPublicDNS"] = "gone.example"
			}
			if c.adoption != "" {
				r.u.SetAnnotations(map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: c.adoption})
			}
			if c.deleting {
				now := metav1.Now()
				r.u.SetDeletionTimestamp(&now)
			}
			got, err := m.ReadOne(context.Background(), r)
			if api.n != c.reads {
				t.Errorf("%d reads, want %d", api.n, c.reads)
			}
			if again := errors.Is(err, ackerr.NotFound); again != c.again {
				t.Fatalf("error %v, want not found (made again, or let go): %v", err, c.again)
			}
			if c.again {
				return
			}
			out := got.(*resource)
			if out.identifier() != c.id || out.status()["masterPublicDNS"] != nil {
				t.Errorf("identifier %q, status %v; want the identifier kept and what was observed cleared", out.identifier(), out.status())
			}
			found := false
			for _, cond := range out.Conditions() {
				if cond.Type == ackv1alpha1.ConditionTypeResourceSynced && cond.Status == corev1.ConditionFalse &&
					cond.Reason != nil && *cond.Reason == "ResourceEnded" && strings.Contains(*cond.Message, "not made again") {
					found = true
				}
			}
			if !found {
				t.Errorf("no ResourceEnded condition: %v", out.Conditions())
			}
		})
	}
}

// failedCreateAPI is a create that failed after the resource was started,
// or, with no identifier, before.
type failedCreateAPI struct {
	goneAPI
	id string
	// started is the identifier a first event, in progress, gives.
	started string
}

func (f *failedCreateAPI) GetResourceRequestStatus(context.Context, *cloudcontrol.GetResourceRequestStatusInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceRequestStatusOutput, error) {
	ev := &cctypes.ProgressEvent{
		RequestToken: aws.String("t"), Operation: cctypes.OperationCreate, OperationStatus: cctypes.OperationStatusFailed,
		ErrorCode: cctypes.HandlerErrorCodeNotStabilized, StatusMessage: aws.String("bootstrap action 1 failed"),
	}
	if f.id != "" {
		ev.Identifier = aws.String(f.id)
	}
	if f.started != "" {
		ev.OperationStatus, ev.ErrorCode, ev.StatusMessage = cctypes.OperationStatusInProgress, "", nil
		ev.Identifier = aws.String(f.started)
		f.started = ""
	}
	return &cloudcontrol.GetResourceRequestStatusOutput{ProgressEvent: ev}, nil
}

// A cluster that started and ended before its create finished must not be
// started again on each retry. Nothing was started without an identifier:
// that create is tried again, as is every other type's.
func TestFailedCreateOfOneThatEnded(t *testing.T) {
	base := registry.ByTypeName("AWS::EMR::Cluster")
	for name, c := range map[string]struct {
		ends    bool
		id      string
		started string
		again   bool
	}{
		"it had started":                  {ends: true, id: "j-1"},
		"said only while it was starting": {ends: true, started: "j-1"},
		"another type, the same":          {started: "j-1", again: true},
		"it had not started":              {ends: true, again: true},
		"another type":                    {id: "j-1", again: true},
	} {
		t.Run(name, func(t *testing.T) {
			ty := &registry.Type{
				Group: base.Group, Version: base.Version, Kind: base.Kind, Plural: base.Plural,
				TypeName: base.TypeName, SchemaFile: base.SchemaFile, EndsItself: c.ends,
			}
			m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), api: &failedCreateAPI{id: c.id, started: c.started}}
			r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{}}}
			r.setRequest(request{Token: "t", Operation: "CREATE", Status: "IN_PROGRESS"})
			var out acktypes.AWSResource = r
			var err error
			if c.started != "" {
				if out, err = m.ReadOne(context.Background(), out); err == nil {
					t.Fatal("in progress: no error")
				}
			}
			out, err = m.ReadOne(context.Background(), out)
			if err == nil || !strings.Contains(err.Error(), "bootstrap action 1 failed") {
				t.Fatalf("the failed create: error %v", err)
			}
			_, err = m.ReadOne(context.Background(), out)
			if again := errors.Is(err, ackerr.NotFound); again != c.again {
				t.Fatalf("the next read: error %v, want not found (made again): %v", err, c.again)
			}
			if !c.again && !strings.Contains(err.Error(), "bootstrap action 1 failed") {
				t.Errorf("the reason is lost: %v", err)
			}
		})
	}
}
