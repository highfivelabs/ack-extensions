// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"errors"
	"fmt"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/slot"
)

// clusterAPI is Cloud Control with one EMR cluster, held by a slot. getErr
// answers every read after the first ones.
type clusterAPI struct {
	CloudControlAPI
	holder  string
	getErr  error
	reads   int
	failsAt int
	deleted []string
}

func (a *clusterAPI) GetResource(context.Context, *cloudcontrol.GetResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error) {
	a.reads++
	if a.getErr != nil && a.reads >= a.failsAt {
		return nil, a.getErr
	}
	return &cloudcontrol.GetResourceOutput{ResourceDescription: &cctypes.ResourceDescription{
		Identifier: aws.String("j-1"),
		Properties: aws.String(fmt.Sprintf(`{"Id": "j-1", "Name": "c", "Tags": [{"Key": %q, "Value": %q}]}`, slot.TagKey, a.holder)),
	}}, nil
}

func (a *clusterAPI) DeleteResource(_ context.Context, in *cloudcontrol.DeleteResourceInput, _ ...func(*cloudcontrol.Options)) (*cloudcontrol.DeleteResourceOutput, error) {
	a.deleted = append(a.deleted, aws.ToString(in.Identifier))
	return &cloudcontrol.DeleteResourceOutput{ProgressEvent: &cctypes.ProgressEvent{
		Operation: cctypes.OperationDelete, OperationStatus: cctypes.OperationStatusSuccess, Identifier: in.Identifier,
	}}, nil
}

// noSecrets finds no Secret.
type noSecrets struct{ acktypes.Reconciler }

func (noSecrets) SecretValueFromReference(context.Context, *ackv1alpha1.SecretKeyReference) (string, error) {
	return "", errors.New("the Secret is gone")
}

// oneManager is a manager factory that always gives m.
type oneManager struct {
	acktypes.AWSResourceManagerFactory
	m *manager
}

func (f oneManager) ResourceDescriptor() acktypes.AWSResourceDescriptor { return &descriptor{t: f.m.t} }

func (f oneManager) ManagerFor(
	ackcfg.Config, aws.Config, logr.Logger, *ackmetrics.Metrics, acktypes.Reconciler,
	ackv1alpha1.AWSAccountID, ackv1alpha1.AWSRegion, ackv1alpha1.AWSResourceName,
) (acktypes.AWSResourceManager, error) {
	return f.m, nil
}

// slotManager is what slot.Wrap needs of a controller manager.
type slotManager struct{}

func (slotManager) GetEventRecorderFor(string) record.EventRecorder { return record.NewFakeRecorder(4) }
func (slotManager) GetClient() client.Client                        { return nil }

// A manager with a slot reads whose tag the resource has before it deletes.
// What stops an object that is not being deleted (an edit refused, a Secret
// that is gone, a refused reference) must not stop that read: the object
// would never go, and its cluster would run on.
func TestDeleteInASlot(t *testing.T) {
	ty := registry.ByTypeName("AWS::EMR::Cluster")
	cluster := func(change func(*resource)) *resource {
		r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"name": "c"}}}}
		r.setIdentifier("j-1")
		now := metav1.Now()
		r.u.SetDeletionTimestamp(&now)
		if change != nil {
			change(r)
		}
		return r
	}
	run := func(t *testing.T, api *clusterAPI, r *resource) error {
		t.Helper()
		m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), api: api, rr: noSecrets{}}
		cfg, err := fakeaws.Config("http://127.0.0.1:1", "us-west-2")
		if err != nil {
			t.Fatal(err)
		}
		wrapped := slot.Wrap([]acktypes.AWSResourceManagerFactory{oneManager{m: m}}, "blue", slotManager{}, SlotTags)
		rm, err := wrapped[0].ManagerFor(ackcfg.Config{}, cfg, logr.Discard(), nil, nil, "", "us-west-2", "")
		if err != nil {
			t.Fatal(err)
		}
		observed, err := rm.ReadOne(context.Background(), r)
		if err != nil {
			return err
		}
		_, err = rm.Delete(context.Background(), observed)
		return err
	}

	for name, change := range map[string]func(*resource){
		"nothing in the way": nil,
		"an edit of a value AWS never returns": func(r *resource) {
			m := &manager{t: ty, s: ty.Schema()}
			r.setSpec(map[string]any{"name": "c", "additionalInfo": map[string]any{"a": "1"}})
			r.setFixedDigest(m.hiddenFixedDigest(r))
			r.setSpec(map[string]any{"name": "c", "additionalInfo": map[string]any{"a": "2"}})
		},
		"a password's Secret is gone": func(r *resource) {
			r.setSpec(map[string]any{"name": "c", "kerberosAttributes": map[string]any{
				"realm": "EXAMPLE", "kdcAdminPassword": map[string]any{"name": "kdc", "key": "password"},
			}})
		},
		"a refused reference": func(r *resource) { r.conflict = errors.New("refused") },
	} {
		t.Run(name, func(t *testing.T) {
			api := &clusterAPI{holder: "blue"}
			if err := run(t, api, cluster(change)); err != nil {
				t.Fatal(err)
			}
			if len(api.deleted) != 1 || api.deleted[0] != "j-1" {
				t.Errorf("deleted %v, want j-1", api.deleted)
			}
			// The same object, when another slot holds the cluster.
			api = &clusterAPI{holder: "green"}
			if err := run(t, api, cluster(change)); !errors.Is(err, ackerr.Terminal) || len(api.deleted) != 0 {
				t.Errorf("held by green: error %v, deleted %v; want a refusal", err, api.deleted)
			}
		})
	}

	t.Run("tags that cannot be read", func(t *testing.T) {
		// The second read is the guard's.
		api := &clusterAPI{holder: "green", getErr: errors.New("access denied"), failsAt: 2}
		if err := run(t, api, cluster(nil)); err == nil || len(api.deleted) != 0 {
			t.Errorf("error %v, deleted %v; want an error and nothing deleted", err, api.deleted)
		}
	})
}
