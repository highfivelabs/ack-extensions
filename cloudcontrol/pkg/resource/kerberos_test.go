// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"fmt"
	"strings"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// secretReader gives every Secret reference the same value.
type secretReader struct {
	acktypes.Reconciler
	value string
}

func (s secretReader) SecretValueFromReference(context.Context, *ackv1alpha1.SecretKeyReference) (string, error) {
	return s.value, nil
}

// A cluster's Kerberos passwords are Secret references inside a create-only
// object. An update resolves them, and the comparison with what AWS shows
// (without them) must neither take them for a change nor say them: a
// condition is read by people who may not read the Secret.
func TestSecretInsideACreateOnlyObject(t *testing.T) {
	const password = "not-a-real-password"
	ty := registry.ByTypeName("AWS::EMR::Cluster")
	api := &patches{}
	m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), api: api, rr: secretReader{value: password}}
	cluster := func(realm string, idle int64) *resource {
		r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
			"name": "c",
			"kerberosAttributes": map[string]any{
				"realm": realm, "kdcAdminPassword": map[string]any{"name": "kdc", "key": "password"},
			},
			"autoTerminationPolicy": map[string]any{"idleTimeout": idle},
		}}}}
		r.setIdentifier("j-1")
		return r
	}
	out, err := m.Update(context.Background(), cluster("EXAMPLE", 7200), cluster("EXAMPLE", 3600), nil)
	if err != nil {
		t.Errorf("an edit beside it: %v", strings.ReplaceAll(err.Error(), password, "<the password>"))
	}
	if len(api.ops) != 1 || api.ops[0].Path != "/AutoTerminationPolicy" {
		t.Errorf("operations %v, want the idle time alone", api.ops)
	}
	said := func(what string, r acktypes.AWSResource, err error) {
		if s := fmt.Sprint(r.(*resource).u.Object["status"], err); strings.Contains(s, password) {
			t.Errorf("%s: the password is in the status or the error", what)
		}
	}
	said("an edit beside it", out, err)

	// A real difference is still refused, without the password.
	out, err = m.Update(context.Background(), cluster("OTHER", 3600), cluster("EXAMPLE", 3600), nil)
	if err == nil {
		t.Error("another realm: no error")
	}
	said("another realm", out, err)
}
