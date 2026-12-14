// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package extend

import (
	"context"
	"testing"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
)

type recordingService struct {
	acktypes.ServiceController
	calls int
}

func (s *recordingService) NewAWSConfig(_ context.Context, region ackv1alpha1.AWSRegion,
	_ *string, _ ackv1alpha1.AWSResourceName, _ schema.GroupVersionKind, _ map[string]string) (aws.Config, error) {
	s.calls++
	return fakeaws.MustParse("http://127.0.0.1:1234", fakeaws.Loopback).Config(string(region)), nil
}

func TestExtensionHoldsWithoutTenantRole(t *testing.T) {
	for _, c := range []struct {
		set  string
		held bool
	}{{"true", true}, {"false", false}, {"", false}} {
		t.Run(c.set, func(t *testing.T) {
			t.Setenv(reconcilepolicy.RequireTenantRoleEnv, c.set)
			service := &recordingService{}
			env := Env{Service: service}
			_, err := env.AWSConfig(context.Background(), "us-west-2", schema.GroupVersionKind{Kind: "Bucket"})
			wantCalls := 1
			if c.held {
				wantCalls = 0
			}
			if (err != nil) != c.held || service.calls != wantCalls {
				t.Fatalf("err=%v, AWS configs=%d; want held=%v, AWS configs=%d", err, service.calls, c.held, wantCalls)
			}
		})
	}
}
