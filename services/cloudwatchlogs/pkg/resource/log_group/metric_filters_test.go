// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package log_group

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	svcapitypes "github.com/highfivelabs/ack-extensions/services/cloudwatchlogs/apis/v1alpha1"
)

func filter(name, pattern string, unit *string) *svcapitypes.PutMetricFilterInput {
	return &svcapitypes.PutMetricFilterInput{
		FilterName:    aws.String(name),
		FilterPattern: aws.String(pattern),
		MetricTransformations: []*svcapitypes.MetricTransformation{{
			MetricName: aws.String(name), MetricNamespace: aws.String("app"), MetricValue: aws.String("1"), Unit: unit,
		}},
	}
}

func names(fs []*svcapitypes.PutMetricFilterInput) (out []string) {
	for _, f := range fs {
		out = append(out, aws.ToString(f.FilterName))
	}
	return out
}

func TestMetricFilters(t *testing.T) {
	declared := []*svcapitypes.PutMetricFilterInput{filter("b", "ERROR", nil), filter("a", "WARN", nil)}
	// AWS lists by name and fills the unit: neither is a difference.
	observed := []*svcapitypes.PutMetricFilterInput{filter("a", "WARN", aws.String("None")), filter("b", "ERROR", aws.String("None"))}
	got := asDeclared(declared, observed)
	if n := names(got); len(n) != 2 || n[0] != "b" || got[0].MetricTransformations[0].Unit != nil {
		t.Fatalf("read back %v unit %v", n, got[0].MetricTransformations[0].Unit)
	}
	if put, del := compareMetricFilters(declared, got); len(put)+len(del) != 0 {
		t.Fatalf("unchanged filters: put %v delete %v", names(put), names(del))
	}
	// A changed pattern is put again; a filter not declared is deleted.
	observed = []*svcapitypes.PutMetricFilterInput{filter("a", "INFO", nil), filter("c", "x", nil)}
	put, del := compareMetricFilters(declared, asDeclared(declared, observed))
	if p, d := names(put), names(del); len(p) != 2 || len(d) != 1 || d[0] != "c" {
		t.Fatalf("put %v delete %v", p, d)
	}
	// Declared and none in the cloud is still a list, not "not managed".
	if asDeclared(declared, nil) == nil {
		t.Fatal("no filters read back as nil")
	}
}
