// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package extend

import (
	"context"
	"errors"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The object's own ACK annotation is set in every case, so ACK's policy is
// found without the namespace read.
func TestDeletionPolicy(t *testing.T) {
	for _, c := range []struct {
		shared, ack string
		want        ackv1alpha1.DeletionPolicy
		unknown     bool
	}{
		{shared: "", ack: "delete", want: ackv1alpha1.DeletionPolicyDelete},
		{shared: "", ack: "retain", want: ackv1alpha1.DeletionPolicyRetain},
		{shared: "delete", ack: "delete", want: ackv1alpha1.DeletionPolicyDelete},
		{shared: "abandon", ack: "delete", want: ackv1alpha1.DeletionPolicyRetain},
		{shared: "abandon", ack: "retain", want: ackv1alpha1.DeletionPolicyRetain},
		// An unknown value is held only where ACK would delete, as the
		// managers hold it; under ACK's retain both release.
		{shared: "Abandon", ack: "delete", unknown: true},
		{shared: "Abandon", ack: "retain", want: ackv1alpha1.DeletionPolicyRetain},
	} {
		a := map[string]string{ackv1alpha1.AnnotationDeletionPolicy: c.ack}
		if c.shared != "" {
			a["krm.hfl.dev/deletion-policy"] = c.shared
		}
		got, err := Env{}.DeletionPolicy(context.Background(), &metav1.ObjectMeta{Annotations: a}, "s3")
		var u *UnknownDeletionPolicyError
		if c.unknown {
			if !errors.As(err, &u) || u.Value != c.shared {
				t.Errorf("shared %q ack %q: %v, want UnknownDeletionPolicyError", c.shared, c.ack, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("shared %q ack %q: %q, %v; want %q", c.shared, c.ack, got, err, c.want)
		}
	}
}
