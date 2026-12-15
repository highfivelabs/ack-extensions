// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package ssh_public_key

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/iam/apis/v1alpha1"
)

func key(status *string, body string) *resource {
	ko := &svcapitypes.SSHPublicKey{}
	ko.Spec.UserName, ko.Spec.SSHPublicKeyBody, ko.Spec.Status = aws.String("erin"), aws.String(body), status
	return &resource{ko}
}

// No status in the spec is Active, IAM's default; the body (which IAM may
// return in another form) is not compared.
func TestStatusDefaultAndBodyAreNoDrift(t *testing.T) {
	if d := newResourceDelta(key(nil, "ssh-rsa AAAA a@b"), key(aws.String("Active"), "ssh-rsa AAAA")); len(d.Differences) != 0 {
		t.Fatalf("differs at %v", d.Differences)
	}
}

// A different status is drift.
func TestStatusIsCompared(t *testing.T) {
	if d := newResourceDelta(key(aws.String("Inactive"), "k"), key(aws.String("Active"), "k")); !d.DifferentAt("Spec.Status") {
		t.Fatal("a changed status is no drift")
	}
}

// The same RSA key can be declared as PEM even when IAM's SSH read
// returns the OpenSSH form.
func TestKeyMaterialAcrossEncodings(t *testing.T) {
	pub := &rsa.PublicKey{N: big.NewInt(0x800001), E: 65537}
	pkix, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	const want = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAABACAAAE"
	for _, body := range []string{
		want + "= comment",
		string(pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: x509.MarshalPKCS1PublicKey(pub)})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pkix})),
	} {
		if got := keyMaterial(body); got != want {
			t.Fatalf("key material %q, want %q", got, want)
		}
	}
}

func TestUnconfirmedUploadDoesNotClaimAnotherKey(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected IAM call: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer s.Close()
	awsConfig := fakeaws.MustParse(s.URL, fakeaws.Loopback).Config("us-west-2")
	m := &resourceManager{
		cfg:     ackcfg.Config{FeatureGates: ackfeaturegate.GetDefaultFeatureGates()},
		sdkapi:  iam.NewFromConfig(awsConfig),
		metrics: ackmetrics.NewMetrics("iam"),
	}
	rd := &resourceDescriptor{}
	r := key(nil, "ssh-rsa AAAA")
	rd.MarkManaged(r)
	_, err := m.sdkFind(context.Background(), r)
	require.ErrorIs(t, err, ackerr.NotFound)

	// Deleting after an interrupted adopt-or-create also needs a saved ID.
	r.ko.Annotations = map[string]string{ackv1alpha1.AnnotationAdoptionPolicy: "adopt-or-create"}
	now := metav1.Now()
	r.ko.DeletionTimestamp = &now
	_, err = m.sdkFind(context.Background(), r)
	require.ErrorIs(t, err, ackerr.NotFound)
}
