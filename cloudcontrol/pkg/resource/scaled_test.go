// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// patches keeps the last update's operations.
type patches struct {
	CloudControlAPI
	ops []Op
}

func (p *patches) UpdateResource(_ context.Context, in *cloudcontrol.UpdateResourceInput, _ ...func(*cloudcontrol.Options)) (*cloudcontrol.UpdateResourceOutput, error) {
	if err := json.Unmarshal([]byte(aws.ToString(in.PatchDocument)), &p.ops); err != nil {
		return nil, err
	}
	return &cloudcontrol.UpdateResourceOutput{ProgressEvent: &cctypes.ProgressEvent{OperationStatus: cctypes.OperationStatusSuccess}}, nil
}

// A cluster its autoscaler has resized is not drift, and another change to
// its instances does not resize it back. Without an autoscaler, and for the
// primary node, the declared size stands.
func TestScaledSizesAreTheAutoscalers(t *testing.T) {
	ty := registry.ByTypeName("AWS::EMR::Cluster")
	d := &descriptor{t: ty}
	cluster := func(managed, own bool, primary, core, task int64, protect bool) *resource {
		group := func(n int64, own bool) map[string]any {
			g := map[string]any{"instanceType": "m5.xlarge", "instanceCount": n}
			if own {
				g["autoScalingPolicy"] = map[string]any{"constraints": map[string]any{"minCapacity": int64(1), "maxCapacity": int64(9)}, "rules": []any{}}
			}
			return g
		}
		spec := map[string]any{"name": "c", "instances": map[string]any{
			"terminationProtected": protect,
			"masterInstanceGroup":  group(primary, false),
			"coreInstanceGroup":    group(core, own),
			"taskInstanceGroups":   []any{group(task, false)},
		}}
		if managed {
			spec["managedScalingPolicy"] = map[string]any{"scalingStrategy": "DEFAULT"}
		}
		r := &resource{t: ty, u: &unstructured.Unstructured{Object: map[string]any{"spec": spec}}}
		r.setIdentifier("j-1")
		return r
	}
	for name, c := range map[string]struct {
		desired, latest *resource
		differs         bool
	}{
		"managed scaling, core and task resized":  {cluster(true, false, 1, 2, 2, false), cluster(true, false, 1, 7, 5, false), false},
		"managed scaling, the primary differs":    {cluster(true, false, 1, 2, 2, false), cluster(true, false, 3, 2, 2, false), true},
		"the core group's own policy, core alone": {cluster(false, true, 1, 2, 2, false), cluster(false, true, 1, 7, 2, false), false},
		"the core group's own policy, task too":   {cluster(false, true, 1, 2, 2, false), cluster(false, true, 1, 7, 5, false), true},
		"no scaling":                              {cluster(false, false, 1, 2, 2, false), cluster(false, false, 1, 7, 2, false), true},
		"a policy only AWS has":                   {cluster(false, false, 1, 2, 2, false), cluster(true, false, 1, 7, 5, false), false},
	} {
		if got := len(d.Delta(c.desired, c.latest).Differences) > 0; got != c.differs {
			t.Errorf("%s: differs = %v, want %v", name, got, c.differs)
		}
	}

	api := &patches{}
	m := &manager{t: ty, s: ty.Schema(), log: logr.Discard(), api: api}
	if _, err := m.Update(context.Background(), cluster(true, false, 1, 2, 2, true), cluster(true, false, 1, 7, 5, false), nil); err != nil {
		t.Fatal(err)
	}
	if len(api.ops) != 1 || api.ops[0].Path != "/Instances" {
		t.Fatalf("operations %v, want the instances alone", api.ops)
	}
	sent := api.ops[0].Value.(map[string]any)
	core := sent["CoreInstanceGroup"].(map[string]any)["InstanceCount"]
	task := sent["TaskInstanceGroups"].([]any)[0].(map[string]any)["InstanceCount"]
	if core != 7.0 || task != 5.0 || sent["TerminationProtected"] != true {
		t.Errorf("sent core %v, task %v, protected %v; want 7, 5, true", core, task, sent["TerminationProtected"])
	}
}

// A task group is found by its name, wherever AWS lists it and whatever else
// it lists.
func TestScaledTaskGroupsByName(t *testing.T) {
	group := func(name any, n int) map[string]any {
		g := map[string]any{"InstanceType": "m5.xlarge", "InstanceCount": n}
		if name != nil {
			g["Name"] = name
		}
		return g
	}
	model := func(groups ...any) map[string]any {
		return map[string]any{"ManagedScalingPolicy": map[string]any{}, "Instances": map[string]any{"TaskInstanceGroups": groups}}
	}
	for name, c := range map[string]struct {
		want, have []any
		sizes      []int
	}{
		"another order": {[]any{group("a", 2), group("b", 2)}, []any{group("b", 5), group("a", 7)}, []int{7, 5}},
		"one more":      {[]any{group("b", 2)}, []any{group("a", 7), group("b", 5)}, []int{5}},
		"a new one":     {[]any{group("a", 2), group("c", 3)}, []any{group("a", 7)}, []int{7, 3}},
		"named by AWS":  {[]any{group(nil, 2)}, []any{group("Task - 1", 5)}, []int{5}},
	} {
		desired, observed := model(c.want...), model(c.have...)
		keepScaledSizes("AWS::EMR::Cluster", desired, observed)
		if name == "another order" && !reflect.DeepEqual(desired, observed) {
			t.Errorf("%s: still differs: %v, AWS %v", name, desired, observed)
		}
		if n := len(desired["Instances"].(map[string]any)["TaskInstanceGroups"].([]any)); n != len(c.want) {
			t.Errorf("%s: %d groups, want %d", name, n, len(c.want))
		}
		for i, n := range c.sizes {
			if got := c.want[i].(map[string]any)["InstanceCount"]; got != n {
				t.Errorf("%s: group %d has %v, want %d", name, i, got, n)
			}
		}
	}
}

// The same for a group declared on its own, under its own policy.
func TestScaledSizeOfAGroupOfItsOwn(t *testing.T) {
	for name, c := range map[string]struct {
		want, have any
		size       int
	}{
		"its policy":       {map[string]any{}, map[string]any{}, 7},
		"only AWS has one": {nil, map[string]any{}, 7},
		"none":             {nil, nil, 2},
	} {
		desired := map[string]any{"InstanceCount": 2}
		observed := map[string]any{"InstanceCount": 7}
		if c.want != nil {
			desired["AutoScalingPolicy"] = c.want
		}
		if c.have != nil {
			observed["AutoScalingPolicy"] = c.have
		}
		keepScaledSizes("AWS::EMR::InstanceGroupConfig", desired, observed)
		if desired["InstanceCount"] != c.size {
			t.Errorf("%s: size %v, want %d", name, desired["InstanceCount"], c.size)
		}
	}
}
