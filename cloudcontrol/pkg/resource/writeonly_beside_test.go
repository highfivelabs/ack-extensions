// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"fmt"
	"strings"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// besideAPI returns props and keeps the updates sent.
type besideAPI struct {
	CloudControlAPI
	props   string
	patches []string
}

func (a *besideAPI) GetResource(context.Context, *cloudcontrol.GetResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error) {
	return &cloudcontrol.GetResourceOutput{ResourceDescription: &cctypes.ResourceDescription{
		Identifier: aws.String("d-1"), Properties: aws.String(a.props),
	}}, nil
}

func (a *besideAPI) UpdateResource(_ context.Context, in *cloudcontrol.UpdateResourceInput, _ ...func(*cloudcontrol.Options)) (*cloudcontrol.UpdateResourceOutput, error) {
	a.patches = append(a.patches, aws.ToString(in.PatchDocument))
	return &cloudcontrol.UpdateResourceOutput{ProgressEvent: &cctypes.ProgressEvent{
		RequestToken: aws.String("t"), Operation: cctypes.OperationUpdate, OperationStatus: cctypes.OperationStatusSuccess,
	}}, nil
}

// A top-level write-only change sends the properties holding nested write-only
// values again. A create-only value AWS returned inside one is not then taken
// as added, and what AWS set beside it is kept.
func TestTopLevelWriteOnlyChangeBesideNestedCreateOnly(t *testing.T) {
	for _, tc := range []struct {
		typeName string
		spec     map[string]any
		change   func(map[string]any)
		// props is what AWS returns; gone is it without the property that
		// holds the create-only value.
		props, gone string
		sent, not   []string
		refused     string
	}{{
		typeName: "AWS::Batch::ComputeEnvironment",
		spec: map[string]any{
			"type":                      "MANAGED",
			"updatePolicy":              map[string]any{"jobExecutionTimeoutMinutes": int64(30)},
			"replaceComputeEnvironment": false,
			"computeResources": map[string]any{
				"spotIamFleetRole": "fleet", "maxvCpus": int64(4), "updateToLatestImageVersion": true,
			},
		},
		change:  func(s map[string]any) { s["updatePolicy"] = map[string]any{"jobExecutionTimeoutMinutes": int64(60)} },
		props:   `{"Type":"MANAGED","ComputeResources":{"SpotIamFleetRole":"fleet","MaxvCpus":4,"DesiredvCpus":2}}`,
		gone:    `{"Type":"MANAGED"}`,
		sent:    []string{`"/UpdatePolicy"`, `"UpdateToLatestImageVersion":true`, `"DesiredvCpus":2`, `"SpotIamFleetRole":"fleet"`},
		refused: "ComputeResources/SpotIamFleetRole",
	}, {
		typeName: "AWS::Glue::Table",
		spec: map[string]any{
			"catalogId": "1", "databaseName": "db",
			"openTableFormatInput": map[string]any{"icebergInput": map[string]any{"version": "1"}},
			"tableInput":           map[string]any{"name": "t", "description": "d"},
		},
		change: func(s map[string]any) {
			s["openTableFormatInput"] = map[string]any{"icebergInput": map[string]any{"version": "2"}}
		},
		props:   `{"CatalogId":"1","DatabaseName":"db","TableInput":{"Name":"t","Description":"d","Retention":7}}`,
		gone:    `{"CatalogId":"1","DatabaseName":"db"}`,
		sent:    []string{`"/OpenTableFormatInput"`},
		not:     []string{`"/TableInput"`},
		refused: "TableInput/Name",
	}} {
		t.Run(tc.typeName, func(t *testing.T) {
			ty := registry.ByTypeName(tc.typeName)
			api := &besideAPI{props: tc.props}
			m := &manager{t: ty, s: ty.Schema(), cfg: ackcfg.Config{FeatureGates: ackfeaturegate.GetDefaultFeatureGates()}, api: api}
			desired := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{}}}
			desired.setIdentifier("d-1")
			desired.u.SetFinalizers([]string{(&descriptor{t: ty}).finalizer()})
			desired.setSpec(runtime.DeepCopyJSON(tc.spec))
			_, digest, err := m.model(context.Background(), desired)
			if err != nil {
				t.Fatal(err)
			}
			desired.setDigest(digest)
			update := func() error {
				t.Helper()
				found, err := m.ReadOne(context.Background(), desired)
				if err != nil {
					t.Fatal(err)
				}
				latest := found.(*resource)
				desired.SetStatus(latest)
				out, err := m.Update(context.Background(), desired, latest, nil)
				if err != nil {
					// The reason is on the object's Terminal condition.
					for _, c := range out.(*resource).Conditions() {
						err = fmt.Errorf("%w: %s", err, aws.ToString(c.Message))
					}
				}
				return err
			}
			// Records the nested write-only values.
			if err := update(); err != nil || len(api.patches) != 0 {
				t.Fatalf("an unchanged object: %v, %v", api.patches, err)
			}

			spec := runtime.DeepCopyJSON(tc.spec)
			tc.change(spec)
			desired.setSpec(spec)
			if err := update(); err != nil || len(api.patches) != 1 {
				t.Fatalf("the change was not sent: %v, %v", api.patches, err)
			}
			for _, want := range tc.sent {
				if !strings.Contains(api.patches[0], want) {
					t.Errorf("the update lacks %s: %s", want, api.patches[0])
				}
			}
			for _, not := range tc.not {
				if strings.Contains(api.patches[0], not) {
					t.Errorf("the update has %s: %s", not, api.patches[0])
				}
			}

			// A property AWS does not have at all is still refused.
			desired.setDigest(digest)
			api.props, api.patches = tc.gone, nil
			if err := update(); err == nil || !strings.Contains(err.Error(), tc.refused) || len(api.patches) != 0 {
				t.Fatalf("want %s refused: %v, %v", tc.refused, api.patches, err)
			}
		})
	}
}

// rotated is a Secret's value, for a test to change.
type rotated struct {
	acktypes.Reconciler
	value *string
}

func (r rotated) SecretValueFromReference(context.Context, *ackv1alpha1.SecretKeyReference) (string, error) {
	return *r.value, nil
}

// A changed Secret value inside a property AWS returns is sent, over what AWS
// set beside it.
func TestChangedSecretInsideAReturnedPropertyIsSent(t *testing.T) {
	ty := registry.ByTypeName("AWS::EC2::VerifiedAccessTrustProvider")
	api := &besideAPI{props: `{"NativeApplicationOidcOptions":{"ClientId":"c","Issuer":"set-by-aws"}}`}
	secret := "one"
	m := &manager{t: ty, s: ty.Schema(), cfg: ackcfg.Config{FeatureGates: ackfeaturegate.GetDefaultFeatureGates()}, api: api, rr: rotated{value: &secret}}
	desired := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{}}}
	desired.setIdentifier("d-1")
	desired.u.SetFinalizers([]string{(&descriptor{t: ty}).finalizer()})
	desired.setSpec(map[string]any{"nativeApplicationOidcOptions": map[string]any{
		"clientId": "c", "clientSecret": map[string]any{"name": "s", "key": "k"},
	}})
	_, digest, err := m.model(context.Background(), desired)
	if err != nil {
		t.Fatal(err)
	}
	desired.setDigest(digest)
	update := func() {
		t.Helper()
		found, err := m.ReadOne(context.Background(), desired)
		if err != nil {
			t.Fatal(err)
		}
		latest := found.(*resource)
		desired.SetStatus(latest)
		// As the runtime does: no difference, no update.
		if len((&descriptor{t: ty}).Delta(desired, latest).Differences) == 0 {
			return
		}
		out, err := m.Update(context.Background(), desired, latest, nil)
		if err != nil {
			t.Fatal(err)
		}
		desired.SetStatus(out.(*resource))
	}
	update()
	if len(api.patches) != 0 {
		t.Fatalf("an unchanged Secret was sent: %v", api.patches)
	}
	secret = "two"
	update()
	if len(api.patches) != 1 {
		t.Fatalf("the changed Secret was not sent: %v", api.patches)
	}
	for _, want := range []string{`"ClientSecret":"two"`, `"Issuer":"set-by-aws"`} {
		if !strings.Contains(api.patches[0], want) {
			t.Errorf("the update lacks %s: %s", want, api.patches[0])
		}
	}
}
