// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconcilepolicy_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcondition "github.com/aws-controllers-k8s/runtime/pkg/condition"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	ackrequeue "github.com/aws-controllers-k8s/runtime/pkg/requeue"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	ackrtcache "github.com/aws-controllers-k8s/runtime/pkg/runtime/cache"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
	ec2v1 "github.com/highfivelabs/ack-extensions/services/ec2/apis/v1alpha1"
	ec2resource "github.com/highfivelabs/ack-extensions/services/ec2/pkg/resource"
	_ "github.com/highfivelabs/ack-extensions/services/ec2/pkg/resource/volume"
)

// ec2 is a loopback EC2 endpoint that records every action it is sent. It
// answers DescribeVolumes with a recorded response (one 20 GiB gp3 volume,
// or none) and every other action with an error, so a write shows up as
// a recorded call whatever the reconciler does next.
type ec2 struct {
	mu         sync.Mutex
	actions    []string
	versionTag bool
	missing    bool
}

const describeVolumes = `<?xml version="1.0" encoding="UTF-8"?>
<DescribeVolumesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">
  <requestId>5a6f1c3e-0000-4000-8000-000000000001</requestId>
  <volumeSet>
    <item>
      <volumeId>vol-0123456789abcdef0</volumeId>
      <size>20</size>
      <availabilityZone>us-west-2a</availabilityZone>
      <status>available</status>
      <createTime>2026-12-01T00:00:00.000Z</createTime>
      <volumeType>gp3</volumeType>
      <tagSet><item><key>build</key><value>original</value></item></tagSet>
      <iops>3000</iops>
      <throughput>125</throughput>
      <encrypted>false</encrypted>
      <multiAttachEnabled>false</multiAttachEnabled>
    </item>
  </volumeSet>
</DescribeVolumesResponse>`

const noVolumes = `<?xml version="1.0" encoding="UTF-8"?>
<DescribeVolumesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">
  <requestId>5a6f1c3e-0000-4000-8000-000000000002</requestId>
  <volumeSet/>
</DescribeVolumesResponse>`

func (e *ec2) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	q, _ := url.ParseQuery(string(body))
	action := q.Get("Action")
	e.mu.Lock()
	e.actions = append(e.actions, action)
	missing := e.missing
	e.mu.Unlock()
	w.Header().Set("Content-Type", "text/xml")
	if action == "DescribeVolumes" {
		if missing {
			_, _ = io.WriteString(w, noVolumes)
		} else {
			response := describeVolumes
			if !e.versionTag {
				response = strings.Replace(response, "<tagSet><item><key>build</key><value>original</value></item></tagSet>", "", 1)
			}
			_, _ = io.WriteString(w, response)
		}
		return
	}
	w.WriteHeader(http.StatusBadRequest)
	_, _ = fmt.Fprintf(w, `<Response><Errors><Error><Code>Refused</Code><Message>%s is a write; the test refuses it</Message></Error></Errors><RequestID>x</RequestID></Response>`, action)
}

func (e *ec2) calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.actions...)
}

func (e *ec2) writes() []string {
	var out []string
	for _, a := range e.calls() {
		if !strings.HasPrefix(a, "Describe") {
			out = append(out, a)
		}
	}
	return out
}

var (
	metrics  = ackmetrics.NewMetrics("ec2")
	accounts int
)

type env struct {
	aws *ec2
	rm  acktypes.AWSResourceManager
	rd  acktypes.AWSResourceDescriptor
	rec acktypes.AWSResourceReconciler
}

// setup is ACK's real reconciler over the real generated Volume manager,
// wrapped as the managers' main wraps it, with its AWS client pointed at
// the loopback EC2.
func setup(t *testing.T, resourceTags ...string) *env {
	t.Helper()
	e := &ec2{versionTag: len(resourceTags) > 0}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	awsCfg := fakeaws.MustParse(srv.URL, fakeaws.Loopback).Config("us-west-2")
	awsCfg.RetryMaxAttempts = 1

	var f acktypes.AWSResourceManagerFactory
	for _, x := range ec2resource.GetManagerFactories() {
		if x.ResourceDescriptor().GroupVersionKind().Kind == "Volume" {
			f = x
		}
	}
	if f == nil {
		t.Fatal("no Volume factory")
	}
	wrapped := reconcilepolicy.Wrap([]acktypes.AWSResourceManagerFactory{f})[0]

	cfg := ackcfg.Config{FeatureGates: ackfeaturegate.GetDefaultFeatureGates(), ResourceTags: resourceTags}
	sch := runtime.NewScheme()
	_ = ec2v1.AddToScheme(sch)
	kc := fake.NewClientBuilder().WithScheme(sch).Build()
	sc := ackrt.NewServiceController("ec2", "ec2.aws.hfl.dev", acktypes.VersionInfo{})
	rec := ackrt.NewReconcilerWithClient(sc, kc, wrapped, logr.Discard(), cfg, metrics, ackrtcache.Caches{}, nil)
	// The generated factory caches a manager per account and region; each
	// test's own account gets a manager on its own endpoint.
	accounts++
	account := ackv1alpha1.AWSAccountID(fmt.Sprintf("%012d", accounts))
	rm, err := wrapped.ManagerFor(cfg, awsCfg, logr.Discard(), metrics, rec, account, "us-west-2", "")
	if err != nil {
		t.Fatal(err)
	}
	return &env{aws: e, rm: rm, rd: wrapped.ResourceDescriptor(), rec: rec}
}

// managed is volume with ACK's finalizer: the object in the cluster that
// created or adopted the volume (the source of a move).
func (e *env) managed(size int64, annotations map[string]string) acktypes.AWSResource {
	res := e.volume(size, annotations)
	e.rd.MarkManaged(res)
	return res
}

// volume is an existing volume's object, unmanaged (the destination of a
// move): its ID is known, so ACK reads it.
func (e *env) volume(size int64, annotations map[string]string) acktypes.AWSResource {
	return e.rd.ResourceFromRuntimeObject(&ec2v1.Volume{
		ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "team", Annotations: annotations},
		Spec: ec2v1.VolumeSpec{
			AvailabilityZone: aws.String("us-west-2a"),
			Size:             aws.Int64(size),
			VolumeType:       aws.String("gp3"),
		},
		Status: ec2v1.VolumeStatus{VolumeID: aws.String("vol-0123456789abcdef0")},
	})
}

func policy(p string) map[string]string { return map[string]string{reconcilepolicy.Annotation: p} }

func cond(res acktypes.AWSResource, t ackv1alpha1.ConditionType) *ackv1alpha1.Condition {
	for _, c := range res.Conditions() {
		if c.Type == t {
			return c
		}
	}
	return nil
}

func wantCond(t *testing.T, res acktypes.AWSResource, ct ackv1alpha1.ConditionType, status corev1.ConditionStatus, reason, msgHas string) {
	t.Helper()
	if res == nil {
		t.Fatalf("no object returned")
	}
	c := cond(res, ct)
	if c == nil {
		t.Fatalf("no %s condition in %+v", ct, res.Conditions())
	}
	if c.Status != status || c.Reason == nil || *c.Reason != reason || c.Message == nil || !strings.Contains(*c.Message, msgHas) {
		t.Errorf("%s: status %s reason %v message %v; want %s %s containing %q", ct, c.Status, deref(c.Reason), deref(c.Message), status, reason, msgHas)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func requeued(t *testing.T, err error) {
	t.Helper()
	var rq *ackrequeue.RequeueNeededAfter
	if !errors.As(err, &rq) {
		t.Errorf("error %v, want a requeue (so the policy is looked at again)", err)
	}
}

func TestPause(t *testing.T) {
	ctx := context.Background()

	t.Run("an existing resource: no AWS call, Paused True, Ready False", func(t *testing.T) {
		e := setup(t)
		got, err := e.rec.Sync(ctx, e.rm, e.managed(10, policy(reconcilepolicy.Pause)))
		if calls := e.aws.calls(); len(calls) != 0 {
			t.Errorf("AWS calls made while paused: %v", calls)
		}
		requeued(t, err)
		wantCond(t, got, reconcilepolicy.ConditionTypePaused, corev1.ConditionTrue, reconcilepolicy.ReasonPaused, "no AWS call")
		wantCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionFalse, reconcilepolicy.ReasonPaused, "")
	})

	t.Run("a resource not yet created: no create", func(t *testing.T) {
		e := setup(t)
		res := e.volume(10, policy(reconcilepolicy.Pause))
		res.RuntimeObject().(*ec2v1.Volume).Status.VolumeID = nil
		_, err := e.rec.Sync(ctx, e.rm, res)
		if calls := e.aws.calls(); len(calls) != 0 {
			t.Errorf("AWS calls made while paused: %v", calls)
		}
		requeued(t, err)
	})

	t.Run("the delete path: no read, no delete", func(t *testing.T) {
		e := setup(t)
		res := e.managed(10, policy(reconcilepolicy.Pause))
		now := metav1.Now()
		res.MetaObject().SetDeletionTimestamp(&now)
		if _, err := e.rm.ReadOne(ctx, res); err == nil {
			t.Error("ReadOne of a paused object being deleted succeeded")
		}
		if _, err := e.rm.Delete(ctx, res); err == nil {
			t.Error("Delete of a paused object succeeded")
		}
		if _, err := e.rm.LateInitialize(ctx, res); err != nil {
			t.Error(err)
		}
		if calls := e.aws.calls(); len(calls) != 0 {
			t.Errorf("AWS calls made while paused: %v", calls)
		}
	})
}

func TestUnknownPolicy(t *testing.T) {
	e := setup(t)
	got, err := e.rec.Sync(context.Background(), e.rm, e.volume(10, policy("Pause ")))
	if calls := e.aws.calls(); len(calls) != 0 {
		t.Errorf("AWS calls made under an unknown policy: %v", calls)
	}
	requeued(t, err)
	wantCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionFalse, reconcilepolicy.ReasonUnknown, `"Pause "`)
	if cond(got, reconcilepolicy.ConditionTypePaused) != nil {
		t.Error("an unknown value is not read as pause")
	}
}

func TestObserve(t *testing.T) {
	ctx := context.Background()

	t.Run("drift: read, reported in Ready, nothing written", func(t *testing.T) {
		e := setup(t)
		got, err := e.rec.Sync(ctx, e.rm, e.volume(10, policy(reconcilepolicy.Observe)))
		if w := e.aws.writes(); len(w) != 0 {
			t.Errorf("writes made under observe: %v", w)
		}
		if calls := e.aws.calls(); len(calls) == 0 {
			t.Error("observe made no read")
		}
		requeued(t, err)
		wantCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionFalse, reconcilepolicy.ReasonDrifted, "Spec.Size")
		wantCond(t, got, ackv1alpha1.ConditionTypeResourceSynced, corev1.ConditionFalse, reconcilepolicy.ReasonDrifted, "Spec.Size")
		if v := got.RuntimeObject().(*ec2v1.Volume).Spec.Size; v == nil || *v != 20 {
			t.Errorf("the returned object is not the read: size %v", v)
		}
	})

	t.Run("no drift: Ready True", func(t *testing.T) {
		e := setup(t)
		got, err := e.rec.Sync(ctx, e.rm, e.volume(20, policy(reconcilepolicy.Observe)))
		if w := e.aws.writes(); len(w) != 0 {
			t.Errorf("writes made under observe: %v", w)
		}
		requeued(t, err)
		wantCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionTrue, reconcilepolicy.ReasonObserved, "matches")
	})

	t.Run("not found: no create", func(t *testing.T) {
		e := setup(t)
		e.aws.missing = true
		got, err := e.rec.Sync(ctx, e.rm, e.volume(20, policy(reconcilepolicy.Observe)))
		if w := e.aws.writes(); len(w) != 0 {
			t.Errorf("writes made under observe: %v", w)
		}
		requeued(t, err)
		wantCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionFalse, reconcilepolicy.ReasonNotFound, "not found")
	})

	t.Run("the delete path: read, no delete", func(t *testing.T) {
		e := setup(t)
		res := e.volume(20, policy(reconcilepolicy.Observe))
		now := metav1.Now()
		res.MetaObject().SetDeletionTimestamp(&now)
		observed, err := e.rm.ReadOne(ctx, res)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.rm.Delete(ctx, observed); err == nil {
			t.Error("Delete under observe succeeded")
		}
		if _, err := e.rm.Update(ctx, res, observed, nil); err == nil {
			t.Error("Update under observe succeeded")
		}
		if w := e.aws.writes(); len(w) != 0 {
			t.Errorf("writes made under observe: %v", w)
		}
	})
}

// The fake EC2 does see writes: with no policy the same drift is written,
// and ACK's own read-only annotation still stops it as upstream has it.
func TestManageAndUpstreamReadOnly(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name        string
		annotations map[string]string
		wantWrite   bool
	}{
		{"no annotation", nil, true},
		{"manage", policy(reconcilepolicy.Manage), true},
		{"services.k8s.aws/read-only", map[string]string{ackv1alpha1.AnnotationReadOnly: "true"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			_, _ = e.rec.Sync(ctx, e.rm, e.managed(10, c.annotations))
			if w := e.aws.writes(); (len(w) > 0) != c.wantWrite {
				t.Errorf("writes %v, want a write: %v", w, c.wantWrite)
			}
		})
	}
}

// The Paused condition is set on a copy: the object handed in is left as
// ACK gave it.
func TestHeldLeavesTheDeclaredObject(t *testing.T) {
	e := setup(t)
	res := e.volume(10, policy(reconcilepolicy.Pause))
	if _, err := e.rm.ReadOne(context.Background(), res); err == nil {
		t.Fatal("ReadOne of a paused object succeeded")
	}
	if ackcondition.Synced(res.(acktypes.ConditionManager)) != nil || cond(res, reconcilepolicy.ConditionTypePaused) != nil {
		t.Error("the declared object was given the conditions")
	}
}

func TestReconcileKeepsExistingControllerVersionTag(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit=%v", explicit), func(t *testing.T) {
			e := setup(t, "build=%CONTROLLER_VERSION%")
			desired := e.managed(20, nil)
			if explicit {
				desired.RuntimeObject().(*ec2v1.Volume).Spec.Tags = []*ec2v1.Tag{
					{Key: aws.String("build"), Value: aws.String("declared")},
				}
			}
			_, err := e.rec.Sync(context.Background(), e.rm, desired)
			writes := e.aws.writes()
			if !explicit && (err != nil || len(writes) != 0) {
				t.Fatalf("controller version caused a write: %v (%v)", writes, err)
			}
			if explicit && len(writes) == 0 {
				t.Fatal("explicit version tag change was ignored")
			}
		})
	}
}

func TestObserveIgnoresImplicitControllerVersion(t *testing.T) {
	e := setup(t, "build=%CONTROLLER_VERSION%")
	desired := e.managed(20, policy(reconcilepolicy.Observe))
	out, err := e.rec.Sync(context.Background(), e.rm, desired)
	if err == nil {
		t.Fatal("expected an observe requeue")
	}
	wantCond(t, out, ackv1alpha1.ConditionTypeResourceSynced, corev1.ConditionTrue,
		reconcilepolicy.ReasonObserved, "matches")
	if writes := e.aws.writes(); len(writes) != 0 {
		t.Fatalf("observe made AWS writes: %v", writes)
	}
}

func TestMissingTenantRoleMakesNoAWSCalls(t *testing.T) {
	t.Setenv(reconcilepolicy.RequireTenantRoleEnv, "true")
	e := setup(t)
	desired := e.managed(20, nil)
	out, err := e.rec.Sync(context.Background(), e.rm, desired)
	if err == nil {
		t.Fatal("expected a requeue while no tenant role is selected")
	}
	wantCond(t, out, ackv1alpha1.ConditionTypeResourceSynced, corev1.ConditionFalse,
		reconcilepolicy.ReasonTenantRole, "no tenant IAM role")
	desired.MetaObject().SetAnnotations(map[string]string{reconcilepolicy.DeletionPolicyAnnotation: reconcilepolicy.Abandon})
	if _, err := e.rm.Delete(context.Background(), desired); err != nil {
		t.Fatalf("abandon with no tenant role: %v", err)
	}
	if calls := e.aws.calls(); len(calls) != 0 {
		t.Fatalf("called AWS with no tenant role: %v", calls)
	}
}
