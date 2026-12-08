// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconcilepolicy_test

import (
	"context"
	"fmt"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
)

// deletePath runs a deleting object down the calls ACK's runtime makes on
// the delete path once its deletion policy is delete (deleteResource:
// ReadOne, the pre-delete sync's Update, Delete) and returns the first
// error.
func deletePath(ctx context.Context, rm acktypes.AWSResourceManager, res acktypes.AWSResource) error {
	now := metav1.Now()
	res.MetaObject().SetDeletionTimestamp(&now)
	observed, err := rm.ReadOne(ctx, res)
	if err != nil {
		return err
	}
	if observed, err = rm.Update(ctx, res, observed, &ackcompare.Delta{}); err != nil {
		return err
	}
	_, err = rm.Delete(ctx, observed)
	return err
}

func annotations(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func TestDeletionPolicy(t *testing.T) {
	ctx := context.Background()

	t.Run("abandon: no AWS call, the delete succeeds", func(t *testing.T) {
		e := setup(t)
		res := e.managed(10, annotations(reconcilepolicy.DeletionPolicyAnnotation, reconcilepolicy.Abandon))
		if err := deletePath(ctx, e.rm, res); err != nil {
			t.Fatalf("delete path: %v", err)
		}
		if calls := e.aws.calls(); len(calls) != 0 {
			t.Errorf("AWS calls made under abandon: %v", calls)
		}
	})

	t.Run("abandon wins over the object's services.k8s.aws/deletion-policy delete", func(t *testing.T) {
		e := setup(t)
		res := e.managed(10, annotations(
			reconcilepolicy.DeletionPolicyAnnotation, reconcilepolicy.Abandon,
			ackv1alpha1.AnnotationDeletionPolicy, string(ackv1alpha1.DeletionPolicyDelete),
		))
		if err := deletePath(ctx, e.rm, res); err != nil {
			t.Fatalf("delete path: %v", err)
		}
		if calls := e.aws.calls(); len(calls) != 0 {
			t.Errorf("AWS calls made under abandon: %v", calls)
		}
	})

	t.Run("abandon releases a paused object with no call", func(t *testing.T) {
		e := setup(t)
		res := e.managed(10, annotations(
			reconcilepolicy.DeletionPolicyAnnotation, reconcilepolicy.Abandon,
			reconcilepolicy.Annotation, reconcilepolicy.Pause,
		))
		if err := deletePath(ctx, e.rm, res); err != nil {
			t.Fatalf("delete path: %v", err)
		}
		if calls := e.aws.calls(); len(calls) != 0 {
			t.Errorf("AWS calls made: %v", calls)
		}
	})

	t.Run("delete, written or not: the volume is deleted", func(t *testing.T) {
		for _, a := range []map[string]string{nil, annotations(reconcilepolicy.DeletionPolicyAnnotation, reconcilepolicy.Delete)} {
			e := setup(t)
			_ = deletePath(ctx, e.rm, e.managed(10, a))
			if w := e.aws.writes(); len(w) != 1 || w[0] != "DeleteVolume" {
				t.Errorf("annotations %v: writes %v, want [DeleteVolume]", a, w)
			}
		}
	})

	for _, v := range []string{"retain", ""} {
		t.Run(fmt.Sprintf("an unknown value %q: no call, the delete waits with the reason", v), func(t *testing.T) {
			e := setup(t)
			res := e.managed(10, annotations(reconcilepolicy.DeletionPolicyAnnotation, v))
			now := metav1.Now()
			res.MetaObject().SetDeletionTimestamp(&now)
			// The read succeeds with no call: ACK's deleteResource drops the
			// object a failed read returns, and keeps the one Delete returns.
			observed, err := e.rm.ReadOne(ctx, res)
			if err != nil {
				t.Fatalf("ReadOne: %v", err)
			}
			if _, err := e.rm.Update(ctx, res, observed, &ackcompare.Delta{}); err != nil {
				t.Fatalf("Update: %v", err)
			}
			got, err := e.rm.Delete(ctx, observed)
			requeued(t, err)
			wantCond(t, got, ackv1alpha1.ConditionTypeResourceSynced, corev1.ConditionFalse, reconcilepolicy.ReasonUnknownDelete, fmt.Sprintf("%q", v))
			if calls := e.aws.calls(); len(calls) != 0 {
				t.Errorf("AWS calls made: %v", calls)
			}
		})
	}

	t.Run("Cloud Control: abandon sends nothing", func(t *testing.T) {
		cc, rm, rd, _ := ccSetup(t)
		res := detector(rd, "SIX_HOURS", annotations(reconcilepolicy.DeletionPolicyAnnotation, reconcilepolicy.Abandon))
		if err := deletePath(ctx, rm, res); err != nil {
			t.Fatalf("delete path: %v", err)
		}
		if calls := cc.calls(); len(calls) != 0 {
			t.Errorf("Cloud Control calls made under abandon: %v", calls)
		}
	})

	t.Run("Cloud Control: delete sends DeleteResource", func(t *testing.T) {
		cc, rm, rd, _ := ccSetup(t)
		_ = deletePath(ctx, rm, detector(rd, "SIX_HOURS", nil))
		if w := cc.writes(); len(w) == 0 || w[0] != "DeleteResource" {
			t.Errorf("writes %v, want DeleteResource", w)
		}
	})
}
