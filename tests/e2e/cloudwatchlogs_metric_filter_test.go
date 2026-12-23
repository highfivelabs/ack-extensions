// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/pkg/test/harness"
	cwv1 "github.com/highfivelabs/ack-extensions/services/cloudwatchlogs/apis/v1alpha1"
)

// LogGroup spec.metricFilters (ACK's pull request #61): a list is made the
// group's filters exactly; with no list, the group's filters are left alone.
// moto's PutMetricFilter adds a second filter of the same name where AWS
// replaces it, so a change in place is left to the unit test.
func TestLogGroupMetricFilters(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = cwv1.AddToScheme(scheme)
	env := harness.Start(t, "cloudwatchlogs", scheme)
	cloud := cloudwatchlogs.NewFromConfig(env.AWS)
	ctx := context.Background()

	filters := func(group string) ([]string, error) {
		out, err := cloud.DescribeMetricFilters(ctx, &cloudwatchlogs.DescribeMetricFiltersInput{LogGroupName: aws.String(group)})
		if err != nil {
			return nil, err
		}
		var got []string
		for _, f := range out.MetricFilters {
			got = append(got, aws.ToString(f.FilterName)+"="+aws.ToString(f.FilterPattern))
		}
		slices.Sort(got)
		return got, nil
	}
	wantFilters := func(group string, want ...string) {
		t.Helper()
		harness.Eventually(t, 60*time.Second, "metric filters of "+group, func() error {
			got, err := filters(group)
			if err != nil {
				return err
			}
			if !slices.Equal(got, want) {
				return fmt.Errorf("filters %v, want %v", got, want)
			}
			return nil
		})
	}
	filter := func(name, pattern string) *cwv1.PutMetricFilterInput {
		return &cwv1.PutMetricFilterInput{
			FilterName:    aws.String(name),
			FilterPattern: aws.String(pattern),
			MetricTransformations: []*cwv1.MetricTransformation{{
				MetricName: aws.String(name), MetricNamespace: aws.String("ackx"), MetricValue: aws.String("1"),
			}},
		}
	}
	group := func(name string, fs ...*cwv1.PutMetricFilterInput) *cwv1.LogGroup {
		lg := &cwv1.LogGroup{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec:       cwv1.LogGroupSpec{Name: aws.String("/ackx/" + name), MetricFilters: fs},
		}
		if err := env.Client.Create(ctx, lg); err != nil {
			t.Fatal(err)
		}
		cleanupLog(t, "log group "+name, func() error {
			_, err := cloud.DeleteLogGroup(ctx, &cloudwatchlogs.DeleteLogGroupInput{LogGroupName: lg.Spec.Name})
			return err
		})
		return lg
	}
	update := func(lg *cwv1.LogGroup, change func(*cwv1.LogGroup)) {
		t.Helper()
		harness.Eventually(t, 30*time.Second, "spec updated", func() error {
			cur := &cwv1.LogGroup{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(lg), cur); err != nil {
				return err
			}
			change(cur)
			return env.Client.Update(ctx, cur)
		})
	}

	managed := group("metrics", filter("errors", "ERROR"), filter("warnings", "WARN"))
	wantFilters("/ackx/metrics", "errors=ERROR", "warnings=WARN")
	update(managed, func(lg *cwv1.LogGroup) {
		lg.Spec.MetricFilters = []*cwv1.PutMetricFilterInput{filter("errors", "ERROR"), filter("fatals", "FATAL")}
	})
	wantFilters("/ackx/metrics", "errors=ERROR", "fatals=FATAL")

	// A group that declares no filters keeps one made outside Kubernetes,
	// through a later update of the object.
	plain := group("plain")
	harness.Eventually(t, 60*time.Second, "plain group in the cloud", func() error {
		_, err := cloud.PutMetricFilter(ctx, &cloudwatchlogs.PutMetricFilterInput{
			LogGroupName: plain.Spec.Name, FilterName: aws.String("outside"), FilterPattern: aws.String("x"),
			MetricTransformations: []cwtypes.MetricTransformation{{
				MetricName: aws.String("outside"), MetricNamespace: aws.String("ackx"), MetricValue: aws.String("1"),
			}},
		})
		return err
	})
	update(plain, func(lg *cwv1.LogGroup) { lg.Spec.RetentionDays = aws.Int64(7) })
	harness.Eventually(t, 60*time.Second, "retention updated", func() error {
		out, err := cloud.DescribeLogGroups(ctx, &cloudwatchlogs.DescribeLogGroupsInput{LogGroupNamePrefix: plain.Spec.Name})
		if err != nil {
			return err
		}
		if len(out.LogGroups) != 1 || aws.ToInt32(out.LogGroups[0].RetentionInDays) != 7 {
			return fmt.Errorf("log groups %+v", out.LogGroups)
		}
		return nil
	})
	wantFilters("/ackx/plain", "outside=x")
}
