// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconcilepolicy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	ackrtcache "github.com/aws-controllers-k8s/runtime/pkg/runtime/cache"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	ccresource "github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/resource"
	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
)

// cloudControl is a loopback Cloud Control endpoint that records every
// operation. GetResource answers with a recorded GuardDuty detector
// (enabled, publishing every six hours); every other operation is an
// error, so a write shows up as a recorded call.
type cloudControl struct {
	mu  sync.Mutex
	ops []string
}

func (c *cloudControl) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	op := r.Header.Get("X-Amz-Target")
	op = op[strings.LastIndex(op, ".")+1:]
	c.mu.Lock()
	c.ops = append(c.ops, op)
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	if op == "GetResource" {
		props, _ := json.Marshal(map[string]any{"Id": "d-1", "Enable": true, "FindingPublishingFrequency": "SIX_HOURS"})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"TypeName":            "AWS::GuardDuty::Detector",
			"ResourceDescription": map[string]any{"Identifier": "d-1", "Properties": string(props)},
		})
		return
	}
	w.WriteHeader(http.StatusBadRequest)
	_, _ = fmt.Fprintf(w, `{"__type":"ValidationException","message":"%s is a write; the test refuses it"}`, op)
}

func (c *cloudControl) calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.ops...)
}

func (c *cloudControl) writes() []string {
	var out []string
	for _, op := range c.calls() {
		if op != "GetResource" && op != "GetResourceRequestStatus" {
			out = append(out, op)
		}
	}
	return out
}

// ccSetup is ACK's reconciler over the Cloud Control manager of the
// GuardDuty detector, wrapped as cloudcontrol/cmd/manager wraps it.
func ccSetup(t *testing.T) (*cloudControl, acktypes.AWSResourceManager, acktypes.AWSResourceDescriptor, acktypes.AWSResourceReconciler) {
	t.Helper()
	cc := &cloudControl{}
	srv := httptest.NewServer(cc)
	t.Cleanup(srv.Close)
	awsCfg := fakeaws.MustParse(srv.URL, fakeaws.Loopback).Config("us-west-2")
	awsCfg.RetryMaxAttempts = 1
	f := reconcilepolicy.Wrap(ccresource.FactoriesFor([]*registry.Type{registry.ByTypeName("AWS::GuardDuty::Detector")}))[0]
	cfg := ackcfg.Config{FeatureGates: ackfeaturegate.GetDefaultFeatureGates()}
	kc := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()
	sc := ackrt.NewServiceController("cloudcontrol", "cloudcontrol.aws.hfl.dev", acktypes.VersionInfo{})
	rec := ackrt.NewReconcilerWithClient(sc, kc, f, logr.Discard(), cfg, metrics, ackrtcache.Caches{}, nil)
	accounts++
	rm, err := f.ManagerFor(cfg, awsCfg, logr.Discard(), metrics, rec, ackv1alpha1.AWSAccountID(fmt.Sprintf("%012d", accounts)), "us-west-2", "")
	if err != nil {
		t.Fatal(err)
	}
	return cc, rm, f.ResourceDescriptor(), rec
}

func detector(rd acktypes.AWSResourceDescriptor, frequency string, annotations map[string]string) acktypes.AWSResource {
	u := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "detector", "namespace": "team"},
		"spec":     map[string]any{"enable": true, "findingPublishingFrequency": frequency},
		"status":   map[string]any{"cloudControl": map[string]any{"identifier": "d-1"}},
	}}
	u.SetAnnotations(annotations)
	res := rd.ResourceFromRuntimeObject(u)
	rd.MarkManaged(res)
	return res
}

func TestCloudControl(t *testing.T) {
	ctx := context.Background()

	t.Run("pause: no Cloud Control call", func(t *testing.T) {
		cc, rm, rd, rec := ccSetup(t)
		got, err := rec.Sync(ctx, rm, detector(rd, "FIFTEEN_MINUTES", policy(reconcilepolicy.Pause)))
		if calls := cc.calls(); len(calls) != 0 {
			t.Errorf("Cloud Control calls made while paused: %v", calls)
		}
		requeued(t, err)
		wantCond(t, got, reconcilepolicy.ConditionTypePaused, corev1.ConditionTrue, reconcilepolicy.ReasonPaused, "no AWS call")
	})

	t.Run("observe: drift reported, nothing written", func(t *testing.T) {
		cc, rm, rd, rec := ccSetup(t)
		got, err := rec.Sync(ctx, rm, detector(rd, "FIFTEEN_MINUTES", policy(reconcilepolicy.Observe)))
		if w := cc.writes(); len(w) != 0 {
			t.Errorf("writes made under observe: %v", w)
		}
		requeued(t, err)
		wantCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionFalse, reconcilepolicy.ReasonDrifted, "findingPublishingFrequency")
	})

	t.Run("observe: no drift, Ready True", func(t *testing.T) {
		cc, rm, rd, rec := ccSetup(t)
		got, err := rec.Sync(ctx, rm, detector(rd, "SIX_HOURS", policy(reconcilepolicy.Observe)))
		if w := cc.writes(); len(w) != 0 {
			t.Errorf("writes made under observe: %v", w)
		}
		requeued(t, err)
		wantCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionTrue, reconcilepolicy.ReasonObserved, "matches")
	})

	t.Run("manage: the same drift is written", func(t *testing.T) {
		cc, rm, rd, rec := ccSetup(t)
		_, _ = rec.Sync(ctx, rm, detector(rd, "FIFTEEN_MINUTES", nil))
		if w := cc.writes(); len(w) == 0 {
			t.Errorf("no write with no policy; calls %v", cc.calls())
		}
	})
}
