// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	ackrequeue "github.com/aws-controllers-k8s/runtime/pkg/requeue"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	ackrtcache "github.com/aws-controllers-k8s/runtime/pkg/runtime/cache"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
	"github.com/highfivelabs/ack-extensions/pkg/test/harness"
	ec2v1 "github.com/highfivelabs/ack-extensions/services/ec2/apis/v1alpha1"
	ec2resource "github.com/highfivelabs/ack-extensions/services/ec2/pkg/resource"
	_ "github.com/highfivelabs/ack-extensions/services/ec2/pkg/resource/default_network_acl"
	_ "github.com/highfivelabs/ack-extensions/services/ec2/pkg/resource/default_route_table"
	_ "github.com/highfivelabs/ack-extensions/services/ec2/pkg/resource/default_security_group"
	_ "github.com/highfivelabs/ack-extensions/services/ec2/pkg/resource/default_vpc"
	iamv1 "github.com/highfivelabs/ack-extensions/services/iam/apis/v1alpha1"
	iamresource "github.com/highfivelabs/ack-extensions/services/iam/pkg/resource"
	_ "github.com/highfivelabs/ack-extensions/services/iam/pkg/resource/account_alias"
	_ "github.com/highfivelabs/ack-extensions/services/iam/pkg/resource/account_password_policy"
)

// The six singleton kinds (DefaultVPC, DefaultSecurityGroup,
// DefaultNetworkACL, DefaultRouteTable, AccountAlias,
// AccountPasswordPolicy) on a new object, one with no status: the object
// a move makes in the destination cluster (HFL-1103). Each runs through
// ACK's real reconciler (Sync) over the kind's real manager, wrapped by
// reconcilepolicy.Wrap as the managers' main wraps it, against moto
// behind a proxy that records every action. A write is any action that is
// not a Describe, List or Get.
//
// What the fake cannot show: moto replaces an account alias on
// CreateAccountAlias where IAM may answer EntityAlreadyExists (the
// AWS Emulator does; account_alias/create_test.go covers that), and moto's
// defaults (a default VPC's attributes, a password policy's unset fields)
// are moto's, not AWS's; the tests take the matching spec from the read.

// recorder is a proxy to moto that records the action of every request.
type recorder struct {
	mu      sync.Mutex
	actions []string
}

func (r *recorder) record(action string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actions = append(r.actions, action)
}

func (r *recorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actions = nil
}

func (r *recorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.actions...)
}

func (r *recorder) writes() []string {
	var out []string
	for _, a := range r.all() {
		if !strings.HasPrefix(a, "Describe") && !strings.HasPrefix(a, "List") && !strings.HasPrefix(a, "Get") {
			out = append(out, a)
		}
	}
	return out
}

func recordingProxy(t *testing.T, motoURL string) (*recorder, string) {
	t.Helper()
	target, err := url.Parse(motoURL)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		q, _ := url.ParseQuery(string(body))
		rec.record(q.Get("Action"))
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return rec, srv.URL
}

var (
	singletonMetrics = map[string]*ackmetrics.Metrics{"ec2": ackmetrics.NewMetrics("ec2"), "iam": ackmetrics.NewMetrics("iam")}
	singletonRuns    int
)

// singletonEnv is ACK's reconciler over one kind's manager, with a fake
// Kubernetes client the reconciler patches the finalizer and annotations
// through.
type singletonEnv struct {
	aws *recorder
	rm  acktypes.AWSResourceManager
	rd  acktypes.AWSResourceDescriptor
	rec acktypes.AWSResourceReconciler
	kc  client.Client
}

func newSingletonEnv(t *testing.T, service, kind, awsURL string, aws *recorder) *singletonEnv {
	t.Helper()
	var factories []acktypes.AWSResourceManagerFactory
	sch := runtime.NewScheme()
	switch service {
	case "ec2":
		factories = ec2resource.GetManagerFactories()
		_ = ec2v1.AddToScheme(sch)
	case "iam":
		factories = iamresource.GetManagerFactories()
		_ = iamv1.AddToScheme(sch)
	}
	var f acktypes.AWSResourceManagerFactory
	for _, x := range factories {
		if x.ResourceDescriptor().GroupVersionKind().Kind == kind {
			f = x
		}
	}
	if f == nil {
		t.Fatalf("no %s factory", kind)
	}
	wrapped := reconcilepolicy.Wrap([]acktypes.AWSResourceManagerFactory{f})[0]
	cfg := ackcfg.Config{FeatureGates: ackfeaturegate.GetDefaultFeatureGates()}
	kc := fake.NewClientBuilder().WithScheme(sch).Build()
	sc := ackrt.NewServiceController(service, service+".aws.hfl.dev", acktypes.VersionInfo{})
	rec := ackrt.NewReconcilerWithClient(sc, kc, wrapped, logr.Discard(), cfg, singletonMetrics[service], ackrtcache.Caches{}, nil)
	// The factory caches a manager per account, region and role; each
	// run's own role gets a manager on its own endpoint.
	singletonRuns++
	role := ackv1alpha1.AWSResourceName(fmt.Sprintf("arn:aws:iam::%s:role/singleton-%d", harness.MotoAccount, singletonRuns))
	awsCfg := fakeaws.MustParse(awsURL, fakeaws.Loopback).Config(harness.Region)
	awsCfg.RetryMaxAttempts = 1
	rm, err := wrapped.ManagerFor(cfg, awsCfg, logr.Discard(), singletonMetrics[service], rec, harness.MotoAccount, ackv1alpha1.AWSRegion(harness.Region), role)
	if err != nil {
		t.Fatal(err)
	}
	return &singletonEnv{aws: aws, rm: rm, rd: wrapped.ResourceDescriptor(), rec: rec, kc: kc}
}

// fresh is a copy of obj as a new object: no status, the annotations
// given, stored in the fake cluster.
func (e *singletonEnv) fresh(t *testing.T, obj client.Object, name string, annotations map[string]string) acktypes.AWSResource {
	t.Helper()
	o := obj.DeepCopyObject().(client.Object)
	st := reflect.ValueOf(o).Elem().FieldByName("Status")
	st.Set(reflect.Zero(st.Type()))
	o.SetName(name)
	o.SetNamespace("team")
	o.SetAnnotations(annotations)
	o.SetFinalizers(nil)
	o.SetResourceVersion("")
	o.SetUID("")
	if err := e.kc.Create(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	return e.rd.ResourceFromRuntimeObject(o)
}

func singletonCond(res acktypes.AWSResource, ct ackv1alpha1.ConditionType) *ackv1alpha1.Condition {
	for _, c := range res.Conditions() {
		if c.Type == ct {
			return c
		}
	}
	return nil
}

func wantSingletonCond(t *testing.T, res acktypes.AWSResource, ct ackv1alpha1.ConditionType, status corev1.ConditionStatus, reason, msgHas string) {
	t.Helper()
	if res == nil {
		t.Fatal("no object returned")
	}
	c := singletonCond(res, ct)
	if c == nil {
		t.Fatalf("no %s condition in %+v", ct, res.Conditions())
	}
	r, m := "<nil>", "<nil>"
	if c.Reason != nil {
		r = *c.Reason
	}
	if c.Message != nil {
		m = *c.Message
	}
	if c.Status != status || r != reason || !strings.Contains(m, msgHas) {
		t.Errorf("%s: status %s reason %s message %s; want %s %s containing %q", ct, c.Status, r, m, status, reason, msgHas)
	}
}

func noTerminal(t *testing.T, res acktypes.AWSResource) {
	t.Helper()
	if res == nil {
		return
	}
	if c := singletonCond(res, ackv1alpha1.ConditionTypeTerminal); c != nil && c.Status == corev1.ConditionTrue {
		t.Errorf("Terminal: %v", *c.Message)
	}
}

// singletonCase is one kind: the object a move would make (its spec
// naming the singleton, nothing else), how to make its spec drift, and
// the adoption fields that name it.
type singletonCase struct {
	service, kind string
	probe         client.Object
	drift         func(client.Object)
	driftField    string
	adoption      string
	// id is the status identifier the read fills.
	id func(acktypes.AWSResource) string
}

func ec2Tag(o client.Object) {
	tag := &ec2v1.Tag{Key: aws.String("moved-by"), Value: aws.String("hfl-1103")}
	switch x := o.(type) {
	case *ec2v1.DefaultVPC:
		x.Spec.Tags = append(x.Spec.Tags, tag)
	case *ec2v1.DefaultSecurityGroup:
		x.Spec.Tags = append(x.Spec.Tags, tag)
	case *ec2v1.DefaultNetworkACL:
		x.Spec.Tags = append(x.Spec.Tags, tag)
	case *ec2v1.DefaultRouteTable:
		x.Spec.Tags = append(x.Spec.Tags, tag)
	}
}

// singletonWorld starts a moto of the test's own with a VPC (moto makes
// its default security group, network ACL and main route table), the
// account alias acme-moved and a password policy, and returns the six
// kinds' cases against it.
func singletonWorld(t *testing.T) (string, *iam.Client, metav1.ObjectMeta, []singletonCase) {
	t.Helper()
	ctx := context.Background()
	motoURL := harness.Moto(t)
	motoCfg := fakeaws.MustParse(motoURL, fakeaws.Loopback).Config(harness.Region)
	ec2c, iamc := ec2.NewFromConfig(motoCfg), iam.NewFromConfig(motoCfg)

	vpc, err := ec2c.CreateVpc(ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.103.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	vpcID := aws.ToString(vpc.Vpc.VpcId)
	if _, err := iamc.CreateAccountAlias(ctx, &iam.CreateAccountAliasInput{AccountAlias: aws.String("acme-moved")}); err != nil {
		t.Fatal(err)
	}
	if _, err := iamc.UpdateAccountPasswordPolicy(ctx, &iam.UpdateAccountPasswordPolicyInput{
		MinimumPasswordLength: aws.Int32(14), RequireSymbols: true, RequireNumbers: true, AllowUsersToChangePassword: true,
	}); err != nil {
		t.Fatal(err)
	}

	meta := metav1.ObjectMeta{Name: "probe", Namespace: "team"}
	cases := []singletonCase{
		{
			service: "ec2", kind: "DefaultVPC",
			probe: &ec2v1.DefaultVPC{ObjectMeta: meta},
			drift: ec2Tag, driftField: "Spec.Tags", adoption: `{}`,
			id: func(r acktypes.AWSResource) string {
				return aws.ToString(r.RuntimeObject().(*ec2v1.DefaultVPC).Status.VPCID)
			},
		},
		{
			service: "ec2", kind: "DefaultSecurityGroup",
			probe: &ec2v1.DefaultSecurityGroup{ObjectMeta: meta, Spec: ec2v1.DefaultSecurityGroupSpec{VPCID: aws.String(vpcID)}},
			drift: ec2Tag, driftField: "Spec.Tags", adoption: fmt.Sprintf(`{"vpcID": %q}`, vpcID),
			id: func(r acktypes.AWSResource) string {
				return aws.ToString(r.RuntimeObject().(*ec2v1.DefaultSecurityGroup).Status.ID)
			},
		},
		{
			service: "ec2", kind: "DefaultNetworkACL",
			probe: &ec2v1.DefaultNetworkACL{ObjectMeta: meta, Spec: ec2v1.DefaultNetworkACLSpec{VPCID: aws.String(vpcID)}},
			drift: ec2Tag, driftField: "Spec.Tags", adoption: fmt.Sprintf(`{"vpcID": %q}`, vpcID),
			id: func(r acktypes.AWSResource) string {
				return aws.ToString(r.RuntimeObject().(*ec2v1.DefaultNetworkACL).Status.ID)
			},
		},
		{
			service: "ec2", kind: "DefaultRouteTable",
			probe: &ec2v1.DefaultRouteTable{ObjectMeta: meta, Spec: ec2v1.DefaultRouteTableSpec{VPCID: aws.String(vpcID)}},
			drift: ec2Tag, driftField: "Spec.Tags", adoption: fmt.Sprintf(`{"vpcID": %q}`, vpcID),
			id: func(r acktypes.AWSResource) string {
				return aws.ToString(r.RuntimeObject().(*ec2v1.DefaultRouteTable).Status.ID)
			},
		},
		{
			service: "iam", kind: "AccountAlias",
			probe: &iamv1.AccountAlias{ObjectMeta: meta, Spec: iamv1.AccountAliasSpec{AccountAlias: aws.String("acme-moved")}},
			// The alias is the identifier: another alias is not found
			// (below), not drift.
			adoption: `{"accountAlias": "acme-moved"}`,
			id: func(r acktypes.AWSResource) string {
				if m := r.RuntimeObject().(*iamv1.AccountAlias).Status.ACKResourceMetadata; m != nil && m.ARN != nil {
					return string(*m.ARN)
				}
				return ""
			},
		},
		{
			service: "iam", kind: "AccountPasswordPolicy",
			probe: &iamv1.AccountPasswordPolicy{ObjectMeta: meta},
			drift: func(o client.Object) {
				o.(*iamv1.AccountPasswordPolicy).Spec.MinimumPasswordLength = aws.Int64(20)
			},
			driftField: "Spec.MinimumPasswordLength", adoption: `{}`,
			id: func(r acktypes.AWSResource) string {
				if m := r.RuntimeObject().(*iamv1.AccountPasswordPolicy).Status.ACKResourceMetadata; m != nil && m.ARN != nil {
					return string(*m.ARN)
				}
				return ""
			},
		},
	}

	return motoURL, iamc, meta, cases
}

func TestSingletonsReadOnANewObject(t *testing.T) {
	ctx := context.Background()
	motoURL, iamc, meta, cases := singletonWorld(t)
	observe := map[string]string{reconcilepolicy.Annotation: reconcilepolicy.Observe}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			rec, awsURL := recordingProxy(t, motoURL)
			e := newSingletonEnv(t, c.service, c.kind, awsURL, rec)

			// The spec that matches AWS: the probe's spec as the kind reads it.
			read, err := e.rm.ReadOne(ctx, e.fresh(t, c.probe, "read", observe))
			var rq *ackrequeue.RequeueNeededAfter
			if !errors.As(err, &rq) || rq.Unwrap() != nil {
				t.Fatalf("observe read of a new object: %v, want the observed requeue with no error (a found singleton at zero diff)", err)
			}
			if c.id(read) == "" {
				t.Fatalf("the read filled no identifier: %+v", read.RuntimeObject())
			}
			matching := read.RuntimeObject()
			if w := rec.writes(); len(w) != 0 {
				t.Fatalf("writes made by an observe read: %v", w)
			}

			t.Run("observe, AWS matches: reads only, Ready True (Observed)", func(t *testing.T) {
				rec.reset()
				got, err := e.rec.Sync(ctx, e.rm, e.fresh(t, matching, "observe-match", observe))
				if w := rec.writes(); len(w) != 0 {
					t.Errorf("writes made under observe: %v", w)
				}
				if len(rec.all()) == 0 {
					t.Error("observe made no read")
				}
				if !errors.As(err, &rq) {
					t.Errorf("error %v, want the observed requeue", err)
				}
				wantSingletonCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionTrue, reconcilepolicy.ReasonObserved, "matches")
				if c.id(got) == "" {
					t.Error("the observed object has no identifier")
				}
			})

			if c.drift != nil {
				t.Run("observe, the spec differs: reads only, Ready False (Drifted)", func(t *testing.T) {
					rec.reset()
					drifted := matching.DeepCopyObject().(client.Object)
					c.drift(drifted)
					got, err := e.rec.Sync(ctx, e.rm, e.fresh(t, drifted, "observe-drift", observe))
					if w := rec.writes(); len(w) != 0 {
						t.Errorf("writes made under observe: %v", w)
					}
					if !errors.As(err, &rq) {
						t.Errorf("error %v, want the observed requeue", err)
					}
					wantSingletonCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionFalse, reconcilepolicy.ReasonDrifted, c.driftField)
				})
			}

			t.Run("adoption-policy adopt: found, adopted, nothing written", func(t *testing.T) {
				rec.reset()
				res := e.fresh(t, c.probe, "adopt", map[string]string{
					ackv1alpha1.AnnotationAdoptionPolicy: "adopt",
					ackv1alpha1.AnnotationAdoptionFields: c.adoption,
				})
				got, err := e.rec.Sync(ctx, e.rm, res)
				if err != nil {
					t.Fatalf("adopt: %v", err)
				}
				if w := rec.writes(); len(w) != 0 {
					t.Errorf("writes made by adopt: %v", w)
				}
				noTerminal(t, got)
				if c.id(got) == "" {
					t.Error("the adopted object has no identifier")
				}
				if !ackrt.IsAdopted(got) || !e.rd.IsManaged(got) {
					t.Errorf("not marked adopted and managed: %v %v", got.MetaObject().GetAnnotations(), got.MetaObject().GetFinalizers())
				}
			})

			t.Run("manage, AWS matches: taken over, nothing written", func(t *testing.T) {
				rec.reset()
				got, err := e.rec.Sync(ctx, e.rm, e.fresh(t, matching, "manage-match", nil))
				if err != nil {
					t.Fatalf("manage: %v", err)
				}
				if w := rec.writes(); len(w) != 0 {
					t.Errorf("writes made where AWS already matches: %v", w)
				}
				noTerminal(t, got)
				if c.id(got) == "" || !e.rd.IsManaged(got) {
					t.Errorf("not taken over: id %q, finalizers %v", c.id(got), got.MetaObject().GetFinalizers())
				}
			})

			if c.drift != nil {
				t.Run("manage, the spec differs: taken over and written, not refused", func(t *testing.T) {
					rec.reset()
					drifted := matching.DeepCopyObject().(client.Object)
					c.drift(drifted)
					got, err := e.rec.Sync(ctx, e.rm, e.fresh(t, drifted, "manage-drift", nil))
					if err != nil {
						t.Fatalf("manage: %v", err)
					}
					if w := rec.writes(); len(w) == 0 {
						t.Error("no write where the spec differs")
					}
					noTerminal(t, got)
				})
			}
		})
	}

	// What a new object finds nothing for stays not found.
	t.Run("not found", func(t *testing.T) {
		for _, c := range []struct {
			name, service, kind string
			obj                 client.Object
		}{
			{"a VPC that is not there", "ec2", "DefaultSecurityGroup", &ec2v1.DefaultSecurityGroup{ObjectMeta: meta, Spec: ec2v1.DefaultSecurityGroupSpec{VPCID: aws.String("vpc-00000000000000000")}}},
			{"another alias", "iam", "AccountAlias", &iamv1.AccountAlias{ObjectMeta: meta, Spec: iamv1.AccountAliasSpec{AccountAlias: aws.String("acme-other")}}},
		} {
			t.Run(c.name, func(t *testing.T) {
				rec, awsURL := recordingProxy(t, motoURL)
				e := newSingletonEnv(t, c.service, c.kind, awsURL, rec)
				got, _ := e.rec.Sync(ctx, e.rm, e.fresh(t, c.obj, "missing", observe))
				if w := rec.writes(); len(w) != 0 {
					t.Errorf("writes made under observe: %v", w)
				}
				wantSingletonCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionFalse, reconcilepolicy.ReasonNotFound, "not found")
			})
		}
		t.Run("no password policy", func(t *testing.T) {
			if _, err := iamc.DeleteAccountPasswordPolicy(ctx, &iam.DeleteAccountPasswordPolicyInput{}); err != nil {
				t.Fatal(err)
			}
			rec, awsURL := recordingProxy(t, motoURL)
			e := newSingletonEnv(t, "iam", "AccountPasswordPolicy", awsURL, rec)
			got, _ := e.rec.Sync(ctx, e.rm, e.fresh(t, &iamv1.AccountPasswordPolicy{ObjectMeta: meta}, "missing", observe))
			if w := rec.writes(); len(w) != 0 {
				t.Errorf("writes made under observe: %v", w)
			}
			wantSingletonCond(t, got, ackv1alpha1.ConditionTypeReady, corev1.ConditionFalse, reconcilepolicy.ReasonNotFound, "not found")
		})
	})

}

// observe is lifted: an object observed first (its status filled by the
// read, no finalizer), then the annotation removed, as
// docs/reconcile-policy.md says to. The runtime takes the singleton over
// through the create path, as it does a new object, not refuses it as
// not managed. Take-over makes the singleton the spec's: the object here
// declares only what names the singleton, and observe passed it (a field
// the spec leaves out is no drift), but the create path still writes
// what the spec leaves out where the kind manages it exclusively:
// DefaultSecurityGroup revokes the rules it does not list (moto's default
// group has only the allow-all egress rule; on AWS the self-referencing
// ingress rule is revoked too), DefaultNetworkACL deletes the entries it does not
// list (the allow-all rule 100 both ways), and AccountPasswordPolicy puts
// the whole policy, every field it leaves out back to IAM's default.
func TestSingletonsObserveLifted(t *testing.T) {
	ctx := context.Background()
	motoURL, _, _, cases := singletonWorld(t)
	want := map[string][]string{
		"DefaultVPC":            nil,
		"DefaultSecurityGroup":  {"RevokeSecurityGroupEgress"},
		"DefaultNetworkACL":     {"DeleteNetworkAclEntry", "DeleteNetworkAclEntry"},
		"DefaultRouteTable":     nil,
		"AccountAlias":          nil,
		"AccountPasswordPolicy": {"UpdateAccountPasswordPolicy"},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			rec, awsURL := recordingProxy(t, motoURL)
			e := newSingletonEnv(t, c.service, c.kind, awsURL, rec)
			declared := e.fresh(t, c.probe, "moved", map[string]string{reconcilepolicy.Annotation: reconcilepolicy.Observe})
			observed, err := e.rec.Sync(ctx, e.rm, declared)
			var rq *ackrequeue.RequeueNeededAfter
			if !errors.As(err, &rq) {
				t.Fatalf("observe: %v, want the observed requeue", err)
			}
			wantSingletonCond(t, observed, ackv1alpha1.ConditionTypeReady, corev1.ConditionTrue, reconcilepolicy.ReasonObserved, "matches")
			if c.id(observed) == "" || e.rd.IsManaged(observed) {
				t.Fatalf("after observe: id %q, managed %v; want the read's identifier and no finalizer", c.id(observed), e.rd.IsManaged(observed))
			}
			if w := rec.writes(); len(w) != 0 {
				t.Fatalf("writes made under observe: %v", w)
			}

			rec.reset()
			// The stored object: the declared spec, the status the
			// observe read filled (the reconciler patches the status,
			// never the spec, after observe), and the annotation
			// removed.
			obj := declared.RuntimeObject().DeepCopyObject().(client.Object)
			reflect.ValueOf(obj).Elem().FieldByName("Status").Set(
				reflect.ValueOf(observed.RuntimeObject()).Elem().FieldByName("Status"))
			obj.SetAnnotations(nil)
			if err := e.kc.Update(ctx, obj); err != nil {
				t.Fatal(err)
			}
			got, err := e.rec.Sync(ctx, e.rm, e.rd.ResourceFromRuntimeObject(obj))
			if err != nil {
				t.Fatalf("manage after observe: %v", err)
			}
			noTerminal(t, got)
			if !e.rd.IsManaged(got) || c.id(got) == "" {
				t.Errorf("not taken over: id %q, finalizers %v", c.id(got), got.MetaObject().GetFinalizers())
			}
			w := rec.writes()
			sort.Strings(w)
			if !reflect.DeepEqual(w, want[c.kind]) {
				t.Errorf("take-over wrote %v, want %v", w, want[c.kind])
			}
		})
	}
}
