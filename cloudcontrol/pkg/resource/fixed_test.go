// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"errors"
	"strings"
	"testing"

	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// accessPointAPI is Cloud Control with one backup access point, whose policy
// it does not return, as AWS does not.
type accessPointAPI struct{ CloudControlAPI }

func (accessPointAPI) GetResource(context.Context, *cloudcontrol.GetResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error) {
	return &cloudcontrol.GetResourceOutput{ResourceDescription: &cctypes.ResourceDescription{
		Identifier: aws.String("ap-1"), Properties: aws.String(`{"RecoveryPointArn": "arn:aws:backup:::rp"}`),
	}}, nil
}

func (accessPointAPI) CreateResource(context.Context, *cloudcontrol.CreateResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.CreateResourceOutput, error) {
	return &cloudcontrol.CreateResourceOutput{ProgressEvent: &cctypes.ProgressEvent{
		Operation: cctypes.OperationCreate, OperationStatus: cctypes.OperationStatusSuccess, Identifier: aws.String("ap-1"),
	}}, nil
}

// AWS never returns an access point's policy and cannot change it, and its
// CRD cannot refuse the edit (a free-form value). Taking an account off the
// policy must say it did nothing, not report the object synced.
func TestEditOfAHiddenFixedValueIsRefused(t *testing.T) {
	ty := registry.ByTypeName("AWS::Backup::BackupAccessPoint")
	if len(ty.HiddenFixed) != 1 || ty.HiddenFixed[0] != "/properties/AccessPointPolicy" {
		t.Fatalf("HiddenFixed = %v, want the policy", ty.HiddenFixed)
	}
	m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), api: accessPointAPI{}}
	policy := func(account string) map[string]any {
		return map[string]any{"Statement": []any{map[string]any{"Principal": account}}}
	}
	object := func(p map[string]any, annotations map[string]string) *resource {
		spec := map[string]any{"recoveryPointArn": "arn:aws:backup:::rp"}
		if p != nil {
			spec["accessPointPolicy"] = p
		}
		u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		u.SetAnnotations(annotations)
		return &resource{t: ty, u: u}
	}
	edited := func(from *resource, p map[string]any) *resource {
		r := object(p, from.u.GetAnnotations())
		r.u.Object["status"] = from.DeepCopy().(*resource).u.Object["status"]
		return r
	}
	create := func(p map[string]any) *resource {
		out, err := m.Create(context.Background(), object(p, nil))
		if err != nil {
			t.Fatal(err)
		}
		return out.(*resource)
	}
	read := func(r *resource) (*resource, error) {
		out, err := m.ReadOne(context.Background(), r)
		return out.(*resource), err
	}
	refused := func(what string, r *resource) {
		t.Helper()
		out, err := read(r)
		if !errors.Is(err, ackerr.Terminal) {
			t.Errorf("%s: error %v, want terminal", what, err)
			return
		}
		said := false
		for _, c := range out.Conditions() {
			said = said || c.Message != nil && strings.Contains(*c.Message, "spec.accessPointPolicy changed")
		}
		if !said {
			t.Errorf("%s: no condition names the field: %v", what, out.Conditions())
		}
	}

	made := create(policy("1"))
	if _, err := read(made); err != nil {
		t.Errorf("unchanged: %v", err)
	}
	refused("another account", edited(made, policy("2")))
	refused("the policy taken off", edited(made, nil))
	refused("a policy added to one made without", edited(create(nil), policy("1")))

	// Putting the value back clears it.
	out, _ := read(edited(made, policy("2")))
	if _, err := read(edited(out, policy("1"))); err != nil {
		t.Errorf("put back: %v", err)
	}

	// One taken on: the declared value is the baseline, but not while the
	// object only observes.
	adopted := object(policy("1"), nil)
	adopted.setIdentifier("ap-1")
	taken, err := read(adopted)
	if err != nil || taken.fixedDigest() == "" {
		t.Fatalf("taken on: error %v, digest %q", err, taken.fixedDigest())
	}
	refused("an edit after it was taken on", edited(taken, policy("2")))
	watching := object(policy("1"), map[string]string{"krm.hfl.dev/reconcile-policy": "observe"})
	watching.setIdentifier("ap-1")
	if out, err := read(watching); err != nil || out.fixedDigest() != "" {
		t.Errorf("observing: error %v, digest %q; want neither", err, out.fixedDigest())
	}
}
