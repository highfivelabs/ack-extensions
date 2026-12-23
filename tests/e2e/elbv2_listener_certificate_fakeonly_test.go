// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	ackelbv2 "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/pkg/test/harness"
	elbv2v1 "github.com/highfivelabs/ack-extensions/services/elbv2/apis/v1alpha1"
	"github.com/highfivelabs/ack-extensions/services/elbv2/pkg/ackmirrors"
)

// TestListenerCertificate: an extra certificate on a listener, by ARN and
// by references to ACK's Listener and ACM Certificate; the listener's
// default certificate is never taken or removed. moto 5.2.5 ignores
// DescribeListenerCertificates' PageSize (the pages are unit-tested), and
// lets RemoveListenerCertificates remove the default certificate, which
// AWS refuses, so the default staying here shows the controller never
// asked.
//
// It does not run live yet: its network and load balancer carry no run mark
// and nothing sweeps them (docs/live-runs.md). The file's name keeps its
// calls out of the live-test role (hack/cloudcontrol-gen/liveack.go).
func TestListenerCertificate(t *testing.T) {
	if harness.IsLive() {
		t.Skip("fake only: its fixtures are not marked for the live sweeper")
	}
	scheme := runtime.NewScheme()
	_ = elbv2v1.AddToScheme(scheme)
	_ = ackelbv2.AddToScheme(scheme)
	_ = ackmirrors.AddToScheme(scheme)
	env := harness.Start(t, "elbv2", scheme)
	cloud := elasticloadbalancingv2.NewFromConfig(env.AWS)
	network := ec2.NewFromConfig(env.AWS)
	certificates := iam.NewFromConfig(env.AWS)
	ctx := context.Background()

	vpc, err := network.CreateVpc(ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.0.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	var subnets []string
	for i, zone := range []string{"a", "b"} {
		subnet, err := network.CreateSubnet(ctx, &ec2.CreateSubnetInput{
			VpcId: vpc.Vpc.VpcId, CidrBlock: aws.String(fmt.Sprintf("10.0.%d.0/24", i+1)),
			AvailabilityZone: aws.String(harness.Region + zone),
		})
		if err != nil {
			t.Fatal(err)
		}
		subnets = append(subnets, aws.ToString(subnet.Subnet.SubnetId))
	}
	lb, err := cloud.CreateLoadBalancer(ctx, &elasticloadbalancingv2.CreateLoadBalancerInput{Name: aws.String("ackx-certs"), Subnets: subnets})
	if err != nil {
		t.Fatal(err)
	}
	var certs []string // the default, then the extra ones
	for _, name := range []string{"default", "by-arn", "by-ref"} {
		// An IAM server certificate: a listener takes one as it does an ACM
		// certificate, and it needs no validation by a certificate authority.
		body, key := selfSigned(t, name+".example.com")
		out, err := certificates.UploadServerCertificate(ctx, &iam.UploadServerCertificateInput{
			ServerCertificateName: aws.String("ackx-" + name), CertificateBody: aws.String(body), PrivateKey: aws.String(key),
		})
		if err != nil {
			t.Fatal(err)
		}
		certs = append(certs, aws.ToString(out.ServerCertificateMetadata.Arn))
	}
	l, err := cloud.CreateListener(ctx, &elasticloadbalancingv2.CreateListenerInput{
		LoadBalancerArn: lb.LoadBalancers[0].LoadBalancerArn,
		Protocol:        elbv2types.ProtocolEnumHttps,
		Port:            aws.Int32(443),
		Certificates:    []elbv2types.Certificate{{CertificateArn: aws.String(certs[0])}},
		DefaultActions: []elbv2types.Action{{
			Type:                elbv2types.ActionTypeEnumFixedResponse,
			FixedResponseConfig: &elbv2types.FixedResponseActionConfig{StatusCode: aws.String("404")},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	listener := aws.ToString(l.Listeners[0].ListenerArn)
	cleanupLog(t, "load balancer", func() error {
		_, err := cloud.DeleteLoadBalancer(ctx, &elasticloadbalancingv2.DeleteLoadBalancerInput{LoadBalancerArn: lb.LoadBalancers[0].LoadBalancerArn})
		return err
	})

	// listed is the listener's certificates: extra ones true by ARN, and
	// the default ones.
	listed := func() (extra, defaults map[string]bool, err error) {
		out, err := cloud.DescribeListenerCertificates(ctx, &elasticloadbalancingv2.DescribeListenerCertificatesInput{ListenerArn: aws.String(listener)})
		if err != nil {
			return nil, nil, err
		}
		extra, defaults = map[string]bool{}, map[string]bool{}
		for _, c := range out.Certificates {
			if aws.ToBool(c.IsDefault) {
				defaults[aws.ToString(c.CertificateArn)] = true
			} else {
				extra[aws.ToString(c.CertificateArn)] = true
			}
		}
		return extra, defaults, nil
	}
	wantExtra := func(what string, want map[string]bool) {
		t.Helper()
		harness.Eventually(t, 60*time.Second, what, func() error {
			extra, defaults, err := listed()
			if err != nil {
				return err
			}
			for arn, on := range want {
				if extra[arn] != on {
					return fmt.Errorf("extra certificates %v, want %s: %v", extra, arn, on)
				}
			}
			if len(defaults) != 1 || !defaults[certs[0]] {
				return fmt.Errorf("default certificates %v, want %s alone", defaults, certs[0])
			}
			return nil
		})
	}
	object := func(name, certificate string, annotations map[string]string) *elbv2v1.ListenerCertificate {
		o := &elbv2v1.ListenerCertificate{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: annotations}}
		if certificate != "" {
			o.Spec.ListenerARN, o.Spec.CertificateARN = aws.String(listener), aws.String(certificate)
		}
		return o
	}
	create := func(o client.Object) {
		t.Helper()
		if err := env.Client.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	waitSynced := func(o *elbv2v1.ListenerCertificate) {
		t.Helper()
		harness.Eventually(t, 60*time.Second, o.Name+" synced", func() error {
			got := &elbv2v1.ListenerCertificate{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), got); err != nil {
				return err
			}
			if ok, why := synced(got.Status.Conditions); !ok {
				return fmt.Errorf("not synced: %s", why)
			}
			return nil
		})
	}
	remove := func(o client.Object) {
		t.Helper()
		if err := env.Client.Delete(ctx, o); err != nil {
			t.Fatal(err)
		}
		harness.Eventually(t, 60*time.Second, o.GetName()+" gone", func() error {
			err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), &elbv2v1.ListenerCertificate{})
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("still there: %v", err)
			}
			return nil
		})
	}
	// touch makes the controller reconcile o now.
	touch := func(o *elbv2v1.ListenerCertificate) {
		t.Helper()
		harness.Eventually(t, 30*time.Second, "annotate "+o.Name, func() error {
			got := &elbv2v1.ListenerCertificate{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), got); err != nil {
				return err
			}
			if got.Annotations == nil {
				got.Annotations = map[string]string{}
			}
			got.Annotations["test/touched"] = time.Now().Format(time.RFC3339Nano)
			return env.Client.Update(ctx, got)
		})
	}

	byARN := object("by-arn", certs[1], nil)
	create(byARN)
	t.Run("the certificate is added by ARN, and added again when removed outside", func(t *testing.T) {
		waitSynced(byARN)
		wantExtra("added", map[string]bool{certs[1]: true})
		if _, err := cloud.RemoveListenerCertificates(ctx, &elasticloadbalancingv2.RemoveListenerCertificatesInput{
			ListenerArn: aws.String(listener), Certificates: []elbv2types.Certificate{{CertificateArn: aws.String(certs[1])}},
		}); err != nil {
			t.Fatal(err)
		}
		touch(byARN)
		wantExtra("added again", map[string]bool{certs[1]: true})
	})

	t.Run("the fields are immutable", func(t *testing.T) {
		got := &elbv2v1.ListenerCertificate{}
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(byARN), got); err != nil {
			t.Fatal(err)
		}
		got.Spec.CertificateARN = aws.String(certs[2])
		if err := env.Client.Update(ctx, got); err == nil || !strings.Contains(err.Error(), "immutable") {
			t.Fatalf("certificateARN changed: %v", err)
		}
	})

	t.Run("the certificate is added by references", func(t *testing.T) {
		arnOf := func(arn string) *ackv1alpha1.ResourceMetadata {
			a, owner, region := ackv1alpha1.AWSResourceName(arn), ackv1alpha1.AWSAccountID(env.Account), ackv1alpha1.AWSRegion(harness.Region)
			return &ackv1alpha1.ResourceMetadata{ARN: &a, OwnerAccountID: &owner, Region: &region}
		}
		isSynced := []*ackv1alpha1.Condition{{Type: ackv1alpha1.ConditionTypeResourceSynced, Status: corev1.ConditionTrue}}
		// As ACK's controllers leave them once synced; they do not run here.
		ackListener := &ackelbv2.Listener{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"},
			Spec:       ackelbv2.ListenerSpec{DefaultActions: []*ackelbv2.Action{{Type: aws.String("fixed-response")}}},
		}
		create(ackListener)
		ackListener.Status.ACKResourceMetadata, ackListener.Status.Conditions = arnOf(listener), isSynced
		if err := env.Client.Status().Update(ctx, ackListener); err != nil {
			t.Fatal(err)
		}
		ackCertificate := &ackmirrors.Certificate{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"}}
		create(ackCertificate)
		ackCertificate.Status.ACKResourceMetadata, ackCertificate.Status.Conditions = arnOf(certs[2]), isSynced
		if err := env.Client.Status().Update(ctx, ackCertificate); err != nil {
			t.Fatal(err)
		}
		ref := &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String("web")}}
		byRef := object("by-ref", "", nil)
		byRef.Spec.ListenerRef, byRef.Spec.CertificateRef = ref, ref
		create(byRef)
		waitSynced(byRef)
		wantExtra("added by reference", map[string]bool{certs[1]: true, certs[2]: true})
		// Any of these would leave certs[2] on the listener with no object.
		for what, change := range map[string]func(*elbv2v1.ListenerCertificateSpec){
			"another certificateRef": func(s *elbv2v1.ListenerCertificateSpec) {
				s.CertificateRef = &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String("renewed")}}
			},
			"another listenerRef": func(s *elbv2v1.ListenerCertificateSpec) {
				s.ListenerRef = &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String("other")}}
			},
			"an ARN for certificateRef": func(s *elbv2v1.ListenerCertificateSpec) {
				s.CertificateRef, s.CertificateARN = nil, aws.String(certs[1])
			},
			"no listenerRef": func(s *elbv2v1.ListenerCertificateSpec) { s.ListenerRef = nil },
		} {
			got := &elbv2v1.ListenerCertificate{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(byRef), got); err != nil {
				t.Fatal(err)
			}
			change(&got.Spec)
			if err := env.Client.Update(ctx, got); err == nil || !strings.Contains(err.Error(), "immutable") {
				t.Errorf("%s: %v, want it refused as immutable", what, err)
			}
		}
		// ACM refuses to delete a certificate that a listener uses, so a
		// Certificate deleted first stops being synced and the reference no
		// longer resolves. The certificate must come off the listener anyway.
		ackCertificate.Status.Conditions = []*ackv1alpha1.Condition{{Type: ackv1alpha1.ConditionTypeResourceSynced, Status: corev1.ConditionFalse}}
		if err := env.Client.Status().Update(ctx, ackCertificate); err != nil {
			t.Fatal(err)
		}
		remove(byRef)
		wantExtra("removed", map[string]bool{certs[1]: true, certs[2]: false})
	})

	t.Run("a certificate comes off when the referenced objects are gone", func(t *testing.T) {
		synced := []*ackv1alpha1.Condition{{Type: ackv1alpha1.ConditionTypeResourceSynced, Status: corev1.ConditionTrue}}
		arn, owner, region := ackv1alpha1.AWSResourceName(certs[2]), ackv1alpha1.AWSAccountID(env.Account), ackv1alpha1.AWSRegion(harness.Region)
		short := &ackmirrors.Certificate{ObjectMeta: metav1.ObjectMeta{Name: "short", Namespace: "default"}}
		create(short)
		short.Status.ACKResourceMetadata = &ackv1alpha1.ResourceMetadata{ARN: &arn, OwnerAccountID: &owner, Region: &region}
		short.Status.Conditions = synced
		if err := env.Client.Status().Update(ctx, short); err != nil {
			t.Fatal(err)
		}
		o := object("short", "", nil)
		o.Spec.ListenerARN = aws.String(listener)
		o.Spec.CertificateRef = &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String("short")}}
		create(o)
		waitSynced(o)
		wantExtra("added", map[string]bool{certs[2]: true})
		if err := env.Client.Delete(ctx, short); err != nil {
			t.Fatal(err)
		}
		remove(o)
		wantExtra("removed", map[string]bool{certs[2]: false})
	})

	t.Run("the default certificate is refused and never removed", func(t *testing.T) {
		o := object("default", certs[0], nil)
		create(o)
		harness.Eventually(t, 60*time.Second, "terminal", func() error {
			got := &elbv2v1.ListenerCertificate{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), got); err != nil {
				return err
			}
			for _, c := range got.Status.Conditions {
				if c.Type == ackv1alpha1.ConditionTypeTerminal && c.Status == corev1.ConditionTrue &&
					strings.Contains(aws.ToString(c.Message), "default certificate") {
					return nil
				}
			}
			return fmt.Errorf("conditions %+v", got.Status.Conditions)
		})
		remove(o)
		wantExtra("unchanged", map[string]bool{certs[0]: false, certs[1]: true})
	})

	t.Run("deletion-policy retain leaves the certificate, and adoption takes it", func(t *testing.T) {
		retained := object("retained", certs[2], map[string]string{"services.k8s.aws/deletion-policy": "retain"})
		create(retained)
		waitSynced(retained)
		remove(retained)
		wantExtra("kept", map[string]bool{certs[2]: true})

		adopted := object("adopted", "", map[string]string{
			"services.k8s.aws/adoption-policy": "adopt",
			"services.k8s.aws/adoption-fields": fmt.Sprintf(`{"listenerARN": %q, "certificateARN": %q}`, listener, certs[2]),
		})
		create(adopted)
		waitSynced(adopted)
		got := &elbv2v1.ListenerCertificate{}
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(adopted), got); err != nil {
			t.Fatal(err)
		}
		if aws.ToString(got.Spec.ListenerARN) != listener || aws.ToString(got.Spec.CertificateARN) != certs[2] {
			t.Fatalf("adopted spec %+v", got.Spec)
		}
		remove(adopted)
		wantExtra("removed by the adopting object", map[string]bool{certs[2]: false})
	})

	t.Run("delete removes the certificate", func(t *testing.T) {
		remove(byARN)
		wantExtra("removed", map[string]bool{certs[1]: false})
	})

	t.Run("delete succeeds when the listener is already gone", func(t *testing.T) {
		o := object("orphan", certs[1], nil)
		create(o)
		waitSynced(o)
		if _, err := cloud.DeleteListener(ctx, &elasticloadbalancingv2.DeleteListenerInput{ListenerArn: aws.String(listener)}); err != nil {
			t.Fatal(err)
		}
		remove(o)
	})
}

// selfSigned is a certificate for name and its key, in PEM.
func selfSigned(t *testing.T, name string) (certificate, key string) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}
