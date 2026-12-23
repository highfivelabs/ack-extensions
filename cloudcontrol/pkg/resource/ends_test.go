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
		id             string
		reads          int
		again          bool
	}{
		"it ended":                 {ends: true, id: "j-1", reads: 1},
		"another type":             {id: "j-1", reads: 1, again: true},
		"never made":               {ends: true, again: true},
		"the object being deleted": {ends: true, deleting: true, id: "j-1", reads: 1, again: true},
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
