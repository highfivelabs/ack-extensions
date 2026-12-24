// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package listener_certificate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/slot"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/elbv2/apis/v1alpha1"
)

const (
	region       = "us-west-2"
	listenerARN  = "arn:aws:elasticloadbalancing:us-west-2:123456789012:listener/app/lb/0123456789abcdef/0123456789abcdef"
	defaultARN   = "arn:aws:acm:us-west-2:123456789012:certificate/default"
	extraARN     = "arn:aws:acm:us-west-2:123456789012:certificate/extra"
	otherARN     = "arn:aws:acm:us-west-2:123456789012:certificate/other"
	alsoExtraARN = "arn:aws:acm:us-west-2:123456789012:certificate/also-extra"
)

type listed struct {
	arn       string
	isDefault bool
}

// call is one request to the stand-in.
type call struct{ action, listener, certificate, marker string }

// standIn answers ELBv2's query API for one listener, whose certificates
// come in the given pages, and records every call. moto ignores PageSize,
// so the pages are proven here.
type standIn struct {
	mu    sync.Mutex
	calls []call
	pages [][]listed
	// gone answers every call with ListenerNotFound.
	gone bool
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if err := req.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c := call{
		action:      req.PostForm.Get("Action"),
		listener:    req.PostForm.Get("ListenerArn"),
		certificate: req.PostForm.Get("Certificates.member.1.CertificateArn"),
		marker:      req.PostForm.Get("Marker"),
	}
	s.mu.Lock()
	s.calls = append(s.calls, c)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/xml")
	if s.gone {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `<ErrorResponse><Error><Type>Sender</Type><Code>ListenerNotFound</Code><Message>The specified listener does not exist.</Message></Error></ErrorResponse>`)
		return
	}
	var b strings.Builder
	if c.action == "DescribeListenerCertificates" {
		page, _ := strconv.Atoi(c.marker)
		b.WriteString("<Certificates>")
		for _, l := range s.pages[page] {
			fmt.Fprintf(&b, "<member><CertificateArn>%s</CertificateArn><IsDefault>%t</IsDefault></member>", l.arn, l.isDefault)
		}
		b.WriteString("</Certificates>")
		if page+1 < len(s.pages) {
			fmt.Fprintf(&b, "<NextMarker>%d</NextMarker>", page+1)
		}
	}
	fmt.Fprintf(w, "<%[1]sResponse><%[1]sResult>%[2]s</%[1]sResult></%[1]sResponse>", c.action, b.String())
}

func standInManager(t *testing.T, s *standIn) *resourceManager {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	// The stand-in on loopback, through the guarded client (pkg/fakeaws).
	cfg, err := fakeaws.Config(srv.URL, region)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RetryMaxAttempts = 1
	return &resourceManager{
		clientcfg:    cfg,
		metrics:      ackmetrics.NewMetrics("elbv2"),
		awsRegion:    region,
		awsAccountID: "123456789012",
		awsPartition: "aws",
		sdkapi:       svcsdk.NewFromConfig(cfg),
	}
}

func object(certificate string) *resource {
	ko := &svcapitypes.ListenerCertificate{}
	ko.Spec.ListenerARN = aws.String(listenerARN)
	ko.Spec.CertificateARN = aws.String(certificate)
	return &resource{ko}
}

func twoPages() [][]listed {
	return [][]listed{
		{{defaultARN, true}, {otherARN, false}},
		{{extraARN, false}},
	}
}

func TestFindReadsEveryPage(t *testing.T) {
	s := &standIn{pages: twoPages()}
	rm := standInManager(t, s)
	got, err := rm.sdkFind(context.Background(), object(extraARN))
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(got.ko.Spec.CertificateARN) != extraARN || got.ko.Status.ACKResourceMetadata == nil {
		t.Fatalf("found %+v", got.ko)
	}
	want := []call{
		{action: "DescribeListenerCertificates", listener: listenerARN},
		{action: "DescribeListenerCertificates", listener: listenerARN, marker: "1"},
	}
	if !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("calls %+v, want %+v", s.calls, want)
	}
}

func TestFindNotFound(t *testing.T) {
	for name, s := range map[string]*standIn{
		"the certificate is not listed": {pages: twoPages()},
		"the listener is gone":          {gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			rm := standInManager(t, s)
			if _, err := rm.sdkFind(context.Background(), object(alsoExtraARN)); !errors.Is(err, ackerr.NotFound) {
				t.Fatalf("got %v, want NotFound", err)
			}
		})
	}
}

// The default certificate is the listener's: an object naming it is a
// terminal error, also when the certificate is listed as an extra one too,
// on whichever page. Being deleted, it reads as not found, so the runtime
// releases it and calls no delete.
func TestTheDefaultCertificateIsNeverOurs(t *testing.T) {
	for name, pages := range map[string][][]listed{
		"the default":                         twoPages(),
		"the default, also an extra one":      {{{defaultARN, false}}, {{defaultARN, true}}},
		"an extra one, also the default page": {{{defaultARN, true}}, {{defaultARN, false}}},
	} {
		t.Run(name, func(t *testing.T) {
			s := &standIn{pages: pages}
			rm := standInManager(t, s)
			got, err := rm.ReadOne(context.Background(), object(defaultARN))
			if !errors.Is(err, ackerr.Terminal) {
				t.Fatalf("got %v, want a terminal error", err)
			}
			var message string
			for _, c := range got.Conditions() {
				if c.Type == ackv1alpha1.ConditionTypeTerminal && c.Status == corev1.ConditionTrue {
					message = aws.ToString(c.Message)
				}
			}
			if !strings.Contains(message, "is the default certificate of listener") {
				t.Fatalf("terminal message %q", message)
			}
			deleted := object(defaultARN)
			now := metav1.Now()
			deleted.ko.DeletionTimestamp = &now
			if _, err := rm.sdkFind(context.Background(), deleted); !errors.Is(err, ackerr.NotFound) {
				t.Fatalf("being deleted: got %v, want NotFound", err)
			}
			for _, c := range s.calls {
				if c.action != "DescribeListenerCertificates" {
					t.Fatalf("%s was called", c.action)
				}
			}
		})
	}
}

func TestCreateAddsTheOneCertificate(t *testing.T) {
	s := &standIn{}
	rm := standInManager(t, s)
	if _, err := rm.sdkCreate(context.Background(), object(extraARN)); err != nil {
		t.Fatal(err)
	}
	want := []call{{action: "AddListenerCertificates", listener: listenerARN, certificate: extraARN}}
	if !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("calls %+v, want %+v", s.calls, want)
	}
}

func TestDeleteRemovesTheOneCertificate(t *testing.T) {
	for name, s := range map[string]*standIn{"listed": {}, "the listener is gone": {gone: true}} {
		t.Run(name, func(t *testing.T) {
			rm := standInManager(t, s)
			if _, err := rm.sdkDelete(context.Background(), object(extraARN)); err != nil {
				t.Fatal(err)
			}
			want := []call{{action: "RemoveListenerCertificates", listener: listenerARN, certificate: extraARN}}
			if !reflect.DeepEqual(s.calls, want) {
				t.Fatalf("calls %+v, want %+v", s.calls, want)
			}
		})
	}
}

// unresolved is an object made by references, as ACK's runtime hands it to
// a delete when they no longer resolve: no ARNs in the spec.
func unresolved() *resource {
	now := metav1.Now()
	r := object("")
	r.ko.Spec.ListenerARN, r.ko.Spec.CertificateARN = nil, nil
	r.ko.Status.AttachedListenerARN, r.ko.Status.AttachedCertificateARN = aws.String(listenerARN), aws.String(extraARN)
	r.ko.DeletionTimestamp = &now
	return r
}

// The certificate comes off the listener though no reference resolves, or
// one resolves to something else by then.
func TestDeleteRemovesWhatWasAttached(t *testing.T) {
	changed := unresolved()
	changed.ko.Spec.ListenerARN, changed.ko.Spec.CertificateARN = aws.String(listenerARN), aws.String(otherARN)
	for name, r := range map[string]*resource{"unresolved": unresolved(), "resolved to another certificate": changed} {
		t.Run(name, func(t *testing.T) {
			s := &standIn{pages: twoPages()}
			rm := standInManager(t, s)
			observed, err := rm.sdkFind(context.Background(), r)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rm.sdkDelete(context.Background(), observed); err != nil {
				t.Fatal(err)
			}
			want := call{action: "RemoveListenerCertificates", listener: listenerARN, certificate: extraARN}
			if got := s.calls[len(s.calls)-1]; got != want {
				t.Fatalf("last call %+v, want %+v", got, want)
			}
		})
	}
}

// oneManager is a manager factory that always gives rm.
type oneManager struct {
	acktypes.AWSResourceManagerFactory
	rm *resourceManager
}

func (f oneManager) ManagerFor(
	ackcfg.Config, aws.Config, logr.Logger, *ackmetrics.Metrics, acktypes.Reconciler,
	ackv1alpha1.AWSAccountID, ackv1alpha1.AWSRegion, ackv1alpha1.AWSResourceName,
) (acktypes.AWSResourceManager, error) {
	return f.rm, nil
}

// slotManager is what slot.Wrap needs of a controller manager.
type slotManager struct{}

func (slotManager) GetEventRecorderFor(string) record.EventRecorder { return record.NewFakeRecorder(1) }
func (slotManager) GetClient() client.Client                        { return nil }

// The same through the version-slot guard, which has a read of its own
// before a delete.
func TestDeleteInASlotRemovesWhatWasAttached(t *testing.T) {
	changed := unresolved()
	changed.ko.Spec.ListenerARN, changed.ko.Spec.CertificateARN = aws.String(listenerARN), aws.String(otherARN)
	for name, r := range map[string]*resource{"unresolved": unresolved(), "resolved to another certificate": changed} {
		t.Run(name, func(t *testing.T) {
			s := &standIn{pages: twoPages()}
			inner := standInManager(t, s)
			f := oneManager{newResourceManagerFactory(), inner}
			wrapped := slot.Wrap([]acktypes.AWSResourceManagerFactory{f}, "blue", slotManager{}, slot.GeneratedTags)
			rm, err := wrapped[0].ManagerFor(ackcfg.Config{}, inner.clientcfg, logr.Discard(), nil, nil, "", region, "")
			if err != nil {
				t.Fatal(err)
			}
			observed, err := rm.ReadOne(context.Background(), r)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rm.Delete(context.Background(), observed); err != nil {
				t.Fatal(err)
			}
			want := call{action: "RemoveListenerCertificates", listener: listenerARN, certificate: extraARN}
			if got := s.calls[len(s.calls)-1]; got != want {
				t.Fatalf("last call %+v, want %+v", got, want)
			}
		})
	}
}

// An object that never attached anything is released when its references do
// not resolve.
func TestDeleteOfWhatWasNeverAttached(t *testing.T) {
	r := unresolved()
	r.ko.Status.AttachedListenerARN, r.ko.Status.AttachedCertificateARN = nil, nil
	s := &standIn{pages: twoPages()}
	if _, err := standInManager(t, s).sdkFind(context.Background(), r); !errors.Is(err, ackerr.NotFound) || len(s.calls) != 0 {
		t.Fatalf("got %v after calls %+v, want NotFound and no call", err, s.calls)
	}
}

// A referenced object replaced under the same name: refused while what was
// attached is still there, followed once it is gone.
func TestAReplacedReference(t *testing.T) {
	r := object(alsoExtraARN)
	r.ko.Status.AttachedListenerARN, r.ko.Status.AttachedCertificateARN = aws.String(listenerARN), aws.String(extraARN)
	_, err := standInManager(t, &standIn{pages: twoPages()}).sdkFind(context.Background(), r)
	var terminal *ackerr.TerminalError
	if !errors.As(err, &terminal) || !strings.Contains(err.Error(), "delete this object") {
		t.Fatalf("still attached: %v, want a terminal error", err)
	}
	if _, err := standInManager(t, &standIn{pages: [][]listed{{{defaultARN, true}}}}).sdkFind(context.Background(), r); !errors.Is(err, ackerr.NotFound) {
		t.Fatalf("no longer attached: %v, want NotFound, so that it is made", err)
	}
}

func TestCreateAndFindRecordWhatIsAttached(t *testing.T) {
	s := &standIn{pages: twoPages()}
	rm := standInManager(t, s)
	created, err := rm.sdkCreate(context.Background(), object(extraARN))
	if err != nil {
		t.Fatal(err)
	}
	found, err := rm.sdkFind(context.Background(), object(extraARN))
	if err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]*resource{"created": created, "found": found} {
		if l, c := attached(r.ko); l != listenerARN || c != extraARN {
			t.Errorf("%s: attached %q, %q", name, l, c)
		}
	}
}
