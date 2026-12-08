// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconcilepolicy_test

import (
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
	ec2v1 "github.com/highfivelabs/ack-extensions/services/ec2/apis/v1alpha1"
	ec2resource "github.com/highfivelabs/ack-extensions/services/ec2/pkg/resource"
)

// NeverCreates is true exactly where ACK's Sync, given a read that finds
// nothing, ends without the create path.
func TestNeverCreates(t *testing.T) {
	var rd acktypes.AWSResourceDescriptor
	for _, f := range ec2resource.GetManagerFactories() {
		if f.ResourceDescriptor().GroupVersionKind().Kind == "Volume" {
			rd = f.ResourceDescriptor()
		}
	}
	if rd == nil {
		t.Fatal("no Volume factory")
	}
	on := ackfeaturegate.GetDefaultFeatureGates()
	off := ackfeaturegate.FeatureGates{}
	adopt := map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt"}
	for _, c := range []struct {
		name        string
		annotations map[string]string
		managed     bool
		gates       ackfeaturegate.FeatureGates
		want        bool
	}{
		{"no annotation: created", nil, false, on, false},
		{"manage: created", policy(reconcilepolicy.Manage), false, on, false},
		{"managed, no status: created", nil, true, on, false},
		{"observe", policy(reconcilepolicy.Observe), false, on, true},
		{"pause", policy(reconcilepolicy.Pause), false, on, true},
		{"adoption-policy adopt", adopt, false, on, true},
		{"adoption-policy adopt, ResourceAdoption off: created", adopt, false, off, false},
		{"adoption-policy adopt, already managed: created", adopt, true, on, false},
		{"adoption-policy adopt-or-create: created", map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt-or-create"}, false, on, false},
		{"adopted", map[string]string{ackv1alpha1.AnnotationAdopted: "true"}, true, on, true},
		{"read-only", map[string]string{ackv1alpha1.AnnotationReadOnly: "true"}, false, on, true},
		{"read-only, ReadOnlyResources off: created", map[string]string{ackv1alpha1.AnnotationReadOnly: "true"}, false, off, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := rd.ResourceFromRuntimeObject(&ec2v1.Volume{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "team", Annotations: c.annotations}})
			if c.managed {
				rd.MarkManaged(res)
			}
			if got := reconcilepolicy.NeverCreates(c.gates, rd, res); got != c.want {
				t.Errorf("NeverCreates = %v, want %v", got, c.want)
			}
		})
	}
}

// FindsSingleton adds, to NeverCreates, an object with its identifier the
// runtime will not refuse: one ACK manages, or one adopting under
// adopt-or-create. Without ACK's finalizer an identifier is not enough:
// an observe read fills it.
func TestFindsSingleton(t *testing.T) {
	var rd acktypes.AWSResourceDescriptor
	for _, f := range ec2resource.GetManagerFactories() {
		if f.ResourceDescriptor().GroupVersionKind().Kind == "Volume" {
			rd = f.ResourceDescriptor()
		}
	}
	on := ackfeaturegate.GetDefaultFeatureGates()
	aoc := map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt-or-create"}
	for _, c := range []struct {
		name           string
		annotations    map[string]string
		managed, known bool
		gates          ackfeaturegate.FeatureGates
		want           bool
	}{
		{"new object, manage", nil, false, false, on, false},
		{"known, managed", nil, true, true, on, true},
		{"not known, managed", nil, true, false, on, false},
		{"known, not managed (observe lifted)", nil, false, true, on, false},
		{"known, not managed, adopt-or-create", aoc, false, true, on, true},
		{"known, not managed, adopt-or-create, ResourceAdoption off", aoc, false, true, ackfeaturegate.FeatureGates{}, false},
		{"not known, adopt-or-create", aoc, false, false, on, false},
		{"not known, observe", policy(reconcilepolicy.Observe), false, false, on, true},
		{"known, not managed, observe", policy(reconcilepolicy.Observe), false, true, on, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := rd.ResourceFromRuntimeObject(&ec2v1.Volume{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "team", Annotations: c.annotations}})
			if c.managed {
				rd.MarkManaged(res)
			}
			if got := reconcilepolicy.FindsSingleton(c.gates, rd, res, c.known); got != c.want {
				t.Errorf("FindsSingleton = %v, want %v", got, c.want)
			}
		})
	}
}
