// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
)

// The EC2 kinds that replace ACK's (BND-509, docs/cloudcontrol-replacements.md),
// with ACK's own ec2-controller at the pinned version making the objects
// first, on moto.

const ec2Module = "github.com/aws-controllers-k8s/ec2-controller"

var replacementKinds = []string{"VPC.ec2", "Subnet.ec2", "SecurityGroup.ec2", "RouteTable.ec2", "NatGateway.ec2"}

// startACKEC2 runs ACK's released ec2-controller beside our manager,
// watching the given namespace, against the same fake. It is built
// from its module with the module's own go.mod, so this repository takes
// no new dependency.
func startACKEC2(t *testing.T, e *env, namespace string) {
	t.Helper()
	src := moduleDir(t, e.root, ec2Module)
	bin := filepath.Join(t.TempDir(), "ack-ec2-controller")
	build := exec.Command("go", "build", "-mod=readonly", "-o", bin, "./cmd/controller")
	build.Dir = src
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ACK's ec2-controller: %v\n%s", err, out)
	}
	if _, err := envtest.InstallCRDs(e.te.Config, envtest.CRDInstallOptions{
		Paths: []string{filepath.Join(src, "config", "crd", "bases")}, ErrorIfPathMissing: true,
	}); err != nil {
		t.Fatalf("install ACK's ec2 CRDs: %v", err)
	}
	user, err := e.te.AddUser(envtest.User{Name: "ack-ec2", Groups: []string{"system:masters"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd, err := fakeaws.Command(ctx, e.endpoint, bin, []string{
		"--aws-region=" + region,
		"--watch-namespace=" + namespace,
		"--enable-carm=false",
		"--deletion-policy=delete",
		"--reconcile-resources=VPC,Subnet,SecurityGroup,RouteTable,NATGateway",
		fmt.Sprintf("--metrics-addr=127.0.0.1:%d", freePort(t)),
		fmt.Sprintf("--healthz-addr=127.0.0.1:%d", freePort(t)),
	},
		"KUBECONFIG="+writeKubeconfig(t, user.Config()),
		"HOME="+t.TempDir(),
		"PATH="+os.Getenv("PATH"),
		"ACK_SYSTEM_NAMESPACE="+namespace,
	)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("ACK ec2-controller output:\n%s", logs.String())
		}
	})
}

// installCreateOnly applies config/admission/create-only.yaml (BND-507),
// which the install ships, to the test's API server.
func installCreateOnly(t *testing.T, e *env) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "config", "admission", "create-only.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range bytes.Split(raw, []byte("\n---\n")) {
		u := &unstructured.Unstructured{}
		if err := yaml.Unmarshal(doc, &u.Object); err != nil {
			t.Fatal(err)
		}
		if err := e.c.Create(e.ctx, u); err != nil {
			t.Fatal(err)
		}
	}
}

// referenceSwapNeedsBindingGone pins what the migration doc says of an ACK
// object that stays with ACK and refers to one that moves: the install's
// policy refuses to swap its reference for the ID until its kind's binding
// is deleted. It lives outside the namespace ACK's controller watches.
func referenceSwapNeedsBindingGone(t *testing.T, e *env, vpcID string) {
	t.Helper()
	u := ackObj("Subnet", "stays-with-ack", map[string]any{"cidrBlock": "10.50.9.0/24",
		"vpcRef": map[string]any{"from": map[string]any{"name": "net"}}})
	u.SetNamespace("default")
	if err := e.c.Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	swap := func() error {
		cur := e.get(t, u)
		unstructured.RemoveNestedField(cur.Object, "spec", "vpcRef")
		if err := unstructured.SetNestedField(cur.Object, vpcID, "spec", "vpcID"); err != nil {
			return err
		}
		return e.c.Update(e.ctx, cur, client.DryRunAll)
	}
	eventually(t, time.Minute, "the policy refuses the swap", func() error {
		err := swap()
		if err == nil {
			return errors.New("the swap was accepted")
		}
		if !strings.Contains(err.Error(), "spec.vpcRef cannot be replaced by spec.vpcID") {
			return fmt.Errorf("refused for another reason: %w", err)
		}
		return nil
	})
	b := &admissionv1.ValidatingAdmissionPolicyBinding{}
	b.Name = "ack-extensions-create-only-ec2-subnets"
	if err := e.c.Delete(e.ctx, b); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Minute, "the swap passes without the binding", swap)
}

func ackObj(kind, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "ec2.services.k8s.aws", Version: "v1alpha1", Kind: kind})
	u.SetNamespace(envNS)
	u.SetName(name)
	return u
}

// ackCreate makes an ACK object and returns the ID ACK wrote once synced.
func ackCreate(t *testing.T, e *env, u *unstructured.Unstructured, idField string) string {
	t.Helper()
	if err := e.c.Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	var id string
	eventually(t, 120*time.Second, "ACK's "+u.GetKind()+" "+u.GetName()+" synced", func() error {
		got := e.get(t, u)
		id, _, _ = unstructured.NestedString(got.Object, "status", idField)
		if s, msg := condition(got, ackv1alpha1.ConditionTypeResourceSynced); s != "True" || id == "" {
			return fmt.Errorf("synced=%q id=%q: %s", s, id, msg)
		}
		return nil
	})
	return id
}

// inventory is every EC2 resource of the five types in moto, so that a
// migration that made or removed one shows.
func inventory(t *testing.T, e *env, c *ec2.Client) string {
	t.Helper()
	var ids []string
	vpcs, err := c.DescribeVpcs(e.ctx, &ec2.DescribeVpcsInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vpcs.Vpcs {
		ids = append(ids, aws.ToString(v.VpcId))
	}
	subs, err := c.DescribeSubnets(e.ctx, &ec2.DescribeSubnetsInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range subs.Subnets {
		ids = append(ids, aws.ToString(s.SubnetId))
	}
	sgs, err := c.DescribeSecurityGroups(e.ctx, &ec2.DescribeSecurityGroupsInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range sgs.SecurityGroups {
		ids = append(ids, aws.ToString(g.GroupId))
	}
	rts, err := c.DescribeRouteTables(e.ctx, &ec2.DescribeRouteTablesInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rts.RouteTables {
		ids = append(ids, aws.ToString(r.RouteTableId))
	}
	nats, err := c.DescribeNatGateways(e.ctx, &ec2.DescribeNatGatewaysInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nats.NatGateways {
		ids = append(ids, aws.ToString(n.NatGatewayId)+":"+string(n.State))
	}
	sort.Strings(ids)
	return strings.Join(ids, " ")
}

// The migration (docs/cloudcontrol-replacements.md): the ACK object is
// deleted with deletion-policy retain and the Cloud Control object adopts
// the resource by its ID. Nothing in EC2 is made, changed or removed.
func TestAdoptFromACK(t *testing.T) {
	if target(t) == "real" {
		t.Skip("on the fakes only: it runs ACK's controller")
	}
	e := start(t, replacementKinds...)
	startACKEC2(t, e, envNS)
	installCreateOnly(t, e)
	c := ec2.NewFromConfig(e.moto)

	tags := []any{map[string]any{"key": "team", "value": "network"}}
	vpc := ackObj("VPC", "net", map[string]any{"cidrBlocks": []any{"10.50.0.0/16"}, "tags": tags})
	vpcID := ackCreate(t, e, vpc, "vpcID")
	sub := ackObj("Subnet", "public-a", map[string]any{"vpcID": vpcID, "cidrBlock": "10.50.1.0/24", "availabilityZone": region + "a", "tags": tags})
	subID := ackCreate(t, e, sub, "subnetID")
	sg := ackObj("SecurityGroup", "web", map[string]any{"name": "web", "description": "web servers", "vpcID": vpcID, "tags": tags,
		"ingressRules": []any{map[string]any{"ipProtocol": "tcp", "fromPort": int64(443), "toPort": int64(443), "ipRanges": []any{map[string]any{"cidrIP": "10.0.0.0/8"}}}}})
	sgID := ackCreate(t, e, sg, "id")
	rt := ackObj("RouteTable", "private", map[string]any{"vpcID": vpcID, "tags": tags})
	rtID := ackCreate(t, e, rt, "routeTableID")
	eip, err := c.AllocateAddress(e.ctx, &ec2.AllocateAddressInput{Domain: ec2types.DomainTypeVpc})
	if err != nil {
		t.Fatal(err)
	}
	nat := ackObj("NATGateway", "egress", map[string]any{"subnetID": subID, "allocationID": aws.ToString(eip.AllocationId), "tags": tags})
	natID := ackCreate(t, e, nat, "natGatewayID")
	// ACK's ec2-controller leaves the group's tag off on moto; give all
	// five the tag a user's resources carry.
	if _, err := c.CreateTags(e.ctx, &ec2.CreateTagsInput{Resources: []string{sgID}, Tags: []ec2types.Tag{{Key: aws.String("team"), Value: aws.String("network")}}}); err != nil {
		t.Fatal(err)
	}
	referenceSwapNeedsBindingGone(t, e, vpcID)
	before := inventory(t, e, c)
	teamTagged := func() []string {
		out, err := c.DescribeTags(e.ctx, &ec2.DescribeTagsInput{Filters: []ec2types.Filter{{Name: aws.String("key"), Values: []string{"team"}}}})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, tg := range out.Tags {
			ids = append(ids, aws.ToString(tg.ResourceId))
		}
		sort.Strings(ids)
		return ids
	}
	tagged := teamTagged()
	if len(tagged) != 5 {
		t.Fatalf("before migrating, %v carry the team tag, want all five", tagged)
	}

	for _, u := range []*unstructured.Unstructured{nat, rt, sg, sub, vpc} {
		if err := e.update(t, u, func(o *unstructured.Unstructured) {
			a := o.GetAnnotations()
			if a == nil {
				a = map[string]string{}
			}
			a["services.k8s.aws/deletion-policy"] = "retain"
			o.SetAnnotations(a)
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if err := e.c.Delete(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		e.waitGone(t, u)
	}
	if got := inventory(t, e, c); got != before {
		t.Fatalf("deleting ACK's objects with retain changed EC2:\n before %s\n after  %s", before, got)
	}

	adopt := func(kind, name, id string, spec map[string]any) *unstructured.Unstructured {
		u := objOf("AWS::EC2::"+kind, name, spec)
		u.SetAnnotations(map[string]string{
			"services.k8s.aws/adoption-policy": "adopt",
			"services.k8s.aws/adoption-fields": fmt.Sprintf(`{"identifier": %q}`, id),
		})
		if err := e.c.Create(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		got := e.waitSynced(t, u)
		if got.GetAnnotations()[ackv1alpha1.AnnotationAdopted] != "true" {
			t.Errorf("%s: not marked adopted: %v", name, got.GetAnnotations())
		}
		if s, _, _ := unstructured.NestedString(got.Object, "status", "cloudControl", "identifier"); s != id {
			t.Errorf("%s: adopted identifier %q, want %q", name, s, id)
		}
		return got
	}
	avpc := adopt("VPC", "net", vpcID, map[string]any{})
	asub := adopt("Subnet", "public-a", subID, map[string]any{"vpcId": vpcID})
	asg := adopt("SecurityGroup", "web", sgID, map[string]any{"groupDescription": "web servers"})
	art := adopt("RouteTable", "private", rtID, map[string]any{"vpcId": vpcID})
	anat := adopt("NatGateway", "egress", natID, map[string]any{})

	// Spec is what AWS holds, without ACK's tags.
	for u, want := range map[*unstructured.Unstructured]map[string]string{
		avpc: {"cidrBlock": "10.50.0.0/16"},
		asub: {"cidrBlock": "10.50.1.0/24", "vpcId": vpcID},
		asg:  {"groupName": "web", "vpcId": vpcID},
		art:  {"vpcId": vpcID},
		anat: {"subnetId": subID, "allocationId": aws.ToString(eip.AllocationId)},
	} {
		for f, v := range want {
			if got, _, _ := unstructured.NestedString(u.Object, "spec", f); got != v {
				t.Errorf("%s spec.%s = %q, want %q", u.GetName(), f, got, v)
			}
		}
		l, _, _ := unstructured.NestedSlice(u.Object, "spec", "tags")
		var kv []string
		for _, x := range l {
			m := x.(map[string]any)
			kv = append(kv, fmt.Sprint(m["key"], "=", m["value"]))
		}
		if strings.Join(kv, ",") != "team=network" {
			t.Errorf("%s spec.tags = %v, want AWS's tags without ACK's", u.GetName(), kv)
		}
	}
	if in, _, _ := unstructured.NestedSlice(asg.Object, "spec", "securityGroupIngress"); len(in) != 1 {
		t.Errorf("adopted securityGroupIngress = %v, want ACK's one rule", in)
	}

	// Over several resyncs, adoption has made and removed nothing, and has
	// changed only tags: the controller's own two are rewritten with this
	// manager's values, and the user's tag stays.
	time.Sleep(12 * time.Second)
	for _, a := range []string{"CreateResource", "DeleteResource"} {
		if calls := e.calls(a, ""); len(calls) != 0 {
			t.Errorf("adoption made %d %s call(s): %v", len(calls), a, calls)
		}
	}
	for _, call := range e.calls("UpdateResource", "") {
		for _, op := range ops(t, call.Body) {
			b, _ := json.Marshal(op)
			if op["path"] != "/Tags" || !strings.Contains(string(b), `"team"`) {
				t.Errorf("adoption of %s updated %s", call.TypeName, b)
			}
		}
	}
	if got := teamTagged(); !slices.Equal(got, tagged) {
		t.Errorf("after adoption %v carry the team tag, want %v", got, tagged)
	}
	if got := inventory(t, e, c); got != before {
		t.Fatalf("adoption changed EC2:\n before %s\n after  %s", before, got)
	}

	// What ACK reported synced and never applied is refused here.
	for _, ch := range []struct {
		u     *unstructured.Unstructured
		field string
		value string
	}{
		{asub, "cidrBlock", "10.50.2.0/24"},
		{asg, "vpcId", "vpc-0000000000000000"},
		{asg, "groupName", "web-v2"},
		{art, "vpcId", "vpc-0000000000000000"},
		{anat, "subnetId", "subnet-0000000000000000"},
	} {
		err := e.update(t, ch.u, func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(o.Object, ch.value, "spec", ch.field)
		})
		if err == nil || !strings.Contains(err.Error(), "create-only") {
			t.Errorf("%s %s: %v, want a create-only refusal", ch.u.GetName(), ch.field, err)
		}
	}

	// The adopted object manages the resource.
	if err := e.update(t, asub, func(o *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(o.Object, true, "spec", "mapPublicIpOnLaunch")
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 60*time.Second, "mapPublicIpOnLaunch in moto", func() error {
		out, err := c.DescribeSubnets(e.ctx, &ec2.DescribeSubnetsInput{SubnetIds: []string{subID}})
		if err != nil {
			return err
		}
		if !aws.ToBool(out.Subnets[0].MapPublicIpOnLaunch) {
			return fmt.Errorf("still false")
		}
		return nil
	})
	// Transfer all five back to ACK, then remove the opted-in CRDs.
	for _, u := range []*unstructured.Unstructured{anat, art, asg, asub, avpc} {
		if err := e.update(t, u, func(o *unstructured.Unstructured) {
			a := o.GetAnnotations()
			a[ackv1alpha1.AnnotationDeletionPolicy] = "retain"
			o.SetAnnotations(a)
		}); err != nil {
			t.Fatal(err)
		}
		if err := e.c.Delete(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		e.waitGone(t, u)
	}
	for _, item := range []struct {
		original  *unstructured.Unstructured
		field, id string
	}{
		{vpc, "vpcID", vpcID}, {sub, "subnetID", subID}, {sg, "id", sgID},
		{rt, "routeTableID", rtID}, {nat, "natGatewayID", natID},
	} {
		original := item.original
		spec, _, _ := unstructured.NestedMap(original.Object, "spec")
		u := ackObj(original.GetKind(), original.GetName(), spec)
		u.SetAnnotations(map[string]string{
			ackv1alpha1.AnnotationAdoptionPolicy: "adopt",
			ackv1alpha1.AnnotationAdoptionFields: fmt.Sprintf(`{%q: %q}`, item.field, item.id),
		})
		if got := ackCreate(t, e, u, item.field); got != item.id {
			t.Fatalf("ACK %s adopted %q, want %q", original.GetKind(), got, item.id)
		}
		if got := e.get(t, u).GetAnnotations()[ackv1alpha1.AnnotationAdopted]; got != "true" {
			t.Fatalf("ACK %s was not marked adopted", original.GetKind())
		}
	}
	for _, ty := range e.kinds {
		crd := &unstructured.Unstructured{}
		crd.SetAPIVersion("apiextensions.k8s.io/v1")
		crd.SetKind("CustomResourceDefinition")
		crd.SetName(ty.Plural + "." + ty.Group)
		if err := e.c.Delete(e.ctx, crd); err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, "removal of "+crd.GetName(), func() error {
			err := e.c.Get(e.ctx, client.ObjectKeyFromObject(crd), crd)
			if apierrors.IsNotFound(err) {
				return nil
			}
			if err != nil {
				return err
			}
			return fmt.Errorf("CRD still present")
		})
	}
	if got := inventory(t, e, c); got != before {
		t.Fatalf("reverting to ACK changed EC2:\n before %s\n after  %s", before, got)
	}
	if got := teamTagged(); !slices.Equal(got, tagged) {
		t.Errorf("after reverting %v carry the team tag, want %v", got, tagged)
	}
}

// A VPC and what goes in it, made by these kinds alone, by reference;
// changed in place, drift put back, and deleted.
func TestEC2ReplacementKinds(t *testing.T) {
	e := start(t, replacementKinds...)
	c := ec2.NewFromConfig(e.moto)
	mk := func(kind, name string, spec map[string]any) (*unstructured.Unstructured, *unstructured.Unstructured) {
		u := objOf("AWS::EC2::"+kind, name, spec)
		if err := e.c.Create(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		return u, e.waitSynced(t, u)
	}
	status := func(u *unstructured.Unstructured, f string) string {
		s, _, _ := unstructured.NestedString(u.Object, "status", f)
		return s
	}
	ref := func(name string) map[string]any {
		return map[string]any{"from": map[string]any{"name": name}}
	}
	vpc, got := mk("VPC", "net", map[string]any{"cidrBlock": "10.60.0.0/16"})
	vpcID := status(got, "vpcId")
	sub, got := mk("Subnet", "public-a", map[string]any{"vpcRef": ref("net"), "cidrBlock": "10.60.1.0/24", "availabilityZone": region + "a"})
	subID := status(got, "subnetId")
	sg, got := mk("SecurityGroup", "web", map[string]any{"vpcRef": ref("net"), "groupName": "web", "groupDescription": "web servers",
		"securityGroupIngress": []any{map[string]any{"ipProtocol": "tcp", "fromPort": int64(443), "toPort": int64(443), "cidrIp": "10.0.0.0/8"}}})
	sgID := status(got, "id")
	rt, got := mk("RouteTable", "private", map[string]any{"vpcRef": ref("net")})
	rtID := status(got, "routeTableId")
	eip, err := c.AllocateAddress(e.ctx, &ec2.AllocateAddressInput{Domain: ec2types.DomainTypeVpc})
	if err != nil {
		t.Fatal(err)
	}
	nat, got := mk("NatGateway", "egress", map[string]any{"subnetRef": ref("public-a"), "allocationId": aws.ToString(eip.AllocationId)})
	natID := status(got, "natGatewayId")
	for k, v := range map[string]string{"vpc": vpcID, "subnet": subID, "sg": sgID, "rt": rtID, "nat": natID} {
		if v == "" {
			t.Fatalf("no %s ID in status", k)
		}
	}

	if err := e.update(t, vpc, func(o *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(o.Object, true, "spec", "enableDnsHostnames")
	}); err != nil {
		t.Fatal(err)
	}
	dnsHostnames := func() (bool, error) {
		out, err := c.DescribeVpcAttribute(e.ctx, &ec2.DescribeVpcAttributeInput{VpcId: &vpcID, Attribute: ec2types.VpcAttributeNameEnableDnsHostnames})
		if err != nil {
			return false, err
		}
		return aws.ToBool(out.EnableDnsHostnames.Value), nil
	}
	ports := func() ([]int32, error) {
		out, err := c.DescribeSecurityGroups(e.ctx, &ec2.DescribeSecurityGroupsInput{GroupIds: []string{sgID}})
		if err != nil {
			return nil, err
		}
		var ps []int32
		for _, p := range out.SecurityGroups[0].IpPermissions {
			ps = append(ps, aws.ToInt32(p.FromPort))
		}
		return ps, nil
	}
	if err := e.update(t, sg, func(o *unstructured.Unstructured) {
		_ = unstructured.SetNestedSlice(o.Object, []any{map[string]any{"ipProtocol": "tcp", "fromPort": int64(8443), "toPort": int64(8443), "cidrIp": "10.0.0.0/8"}}, "spec", "securityGroupIngress")
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 60*time.Second, "the changes in moto", func() error {
		on, err := dnsHostnames()
		if err != nil {
			return err
		}
		if !on {
			return fmt.Errorf("enableDnsHostnames is off")
		}
		ps, err := ports()
		if err != nil {
			return err
		}
		if fmt.Sprint(ps) != "[8443]" {
			return fmt.Errorf("ingress %v", ps)
		}
		return nil
	})

	// Drift: changed in EC2, the resync puts it back.
	if _, err := c.ModifyVpcAttribute(e.ctx, &ec2.ModifyVpcAttributeInput{VpcId: &vpcID, EnableDnsHostnames: &ec2types.AttributeBooleanValue{Value: aws.Bool(false)}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 60*time.Second, "drift put back", func() error {
		on, err := dnsHostnames()
		if err != nil {
			return err
		}
		if !on {
			return fmt.Errorf("enableDnsHostnames is off")
		}
		return nil
	})

	// A VPC with no tags of its own, only the two ACK put there: adopting it
	// rewrites them with this manager's values (BND-509).
	const acks = "ec2-v0.0.0"
	made, err := c.CreateVpc(e.ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.61.0.0/16"), TagSpecifications: []ec2types.TagSpecification{{
		ResourceType: ec2types.ResourceTypeVpc,
		Tags:         []ec2types.Tag{{Key: aws.String("services.k8s.aws/controller-version"), Value: aws.String(acks)}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	bare := objOf("AWS::EC2::VPC", "bare", map[string]any{})
	bare.SetAnnotations(map[string]string{
		"services.k8s.aws/adoption-policy": "adopt",
		"services.k8s.aws/adoption-fields": fmt.Sprintf(`{"identifier": %q}`, aws.ToString(made.Vpc.VpcId)),
	})
	if err := e.c.Create(e.ctx, bare); err != nil {
		t.Fatal(err)
	}
	e.waitSynced(t, bare)
	eventually(t, 60*time.Second, "ACK's tag rewritten", func() error {
		out, err := c.DescribeVpcs(e.ctx, &ec2.DescribeVpcsInput{VpcIds: []string{aws.ToString(made.Vpc.VpcId)}})
		if err != nil {
			return err
		}
		for _, tg := range out.Vpcs[0].Tags {
			if aws.ToString(tg.Key) == "services.k8s.aws/controller-version" && aws.ToString(tg.Value) != acks {
				return nil
			}
		}
		return fmt.Errorf("tags %v", out.Vpcs[0].Tags)
	})

	for _, u := range []*unstructured.Unstructured{nat, rt, sg, sub, vpc} {
		if err := e.c.Delete(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		e.waitGone(t, u)
	}
	out, err := c.DescribeVpcs(e.ctx, &ec2.DescribeVpcsInput{Filters: []ec2types.Filter{{Name: aws.String("vpc-id"), Values: []string{vpcID}}}})
	if err != nil || len(out.Vpcs) != 0 {
		t.Errorf("VPC %s still in moto: %v %v", vpcID, out, err)
	}
}

// Address associations belong to separate CloudFormation resources. VPC
// adoption reads them and a later VPC update preserves them.
func TestAdoptVPCAddressing(t *testing.T) {
	if target(t) == "real" || os.Getenv("ACK_TEST_BACKEND") == "aws-emulator" {
		t.Skip("moto's independent EC2 API supplies the address fixtures")
	}
	e := start(t, "VPC.ec2")
	c := ec2.NewFromConfig(e.moto)
	vpc, err := c.CreateVpc(e.ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.54.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	id := vpc.Vpc.VpcId
	ipv4, err := c.AssociateVpcCidrBlock(e.ctx, &ec2.AssociateVpcCidrBlockInput{
		VpcId: id, CidrBlock: aws.String("10.55.0.0/16"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ipv6, err := c.AssociateVpcCidrBlock(e.ctx, &ec2.AssociateVpcCidrBlockInput{
		VpcId: id, AmazonProvidedIpv6CidrBlock: aws.Bool(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	association := aws.ToString(ipv4.CidrBlockAssociation.AssociationId)
	cidr := aws.ToString(ipv6.Ipv6CidrBlockAssociation.Ipv6CidrBlock)
	if association == "" || cidr == "" {
		t.Fatal("moto did not allocate both CIDR associations")
	}
	u := adoptingVPC("addressing", *id, "adopt")
	if err := e.c.Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	got := e.waitSynced(t, u)
	v4, _, _ := unstructured.NestedStringSlice(got.Object, "status", "cidrBlockAssociations")
	v6, _, _ := unstructured.NestedStringSlice(got.Object, "status", "ipv6CidrBlocks")
	if !slices.Contains(v4, association) || !slices.Contains(v6, cidr) {
		t.Errorf("adopted CIDRs %v, %v, want %q and %q", v4, v6, association, cidr)
	}
	if err := e.update(t, u, func(o *unstructured.Unstructured) {
		_ = unstructured.SetNestedField(o.Object, true, "spec", "enableDnsHostnames")
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, "the VPC update in moto", func() error {
		got, err := c.DescribeVpcAttribute(e.ctx, &ec2.DescribeVpcAttributeInput{
			VpcId: id, Attribute: ec2types.VpcAttributeNameEnableDnsHostnames,
		})
		if err != nil {
			return err
		}
		if !aws.ToBool(got.EnableDnsHostnames.Value) {
			return fmt.Errorf("enableDnsHostnames is off")
		}
		return nil
	})
	out, err := c.DescribeVpcs(e.ctx, &ec2.DescribeVpcsInput{VpcIds: []string{*id}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Vpcs) != 1 ||
		!slices.ContainsFunc(out.Vpcs[0].CidrBlockAssociationSet, func(a ec2types.VpcCidrBlockAssociation) bool {
			return aws.ToString(a.AssociationId) == association && aws.ToString(a.CidrBlock) == "10.55.0.0/16"
		}) ||
		!slices.ContainsFunc(out.Vpcs[0].Ipv6CidrBlockAssociationSet, func(a ec2types.VpcIpv6CidrBlockAssociation) bool {
			return aws.ToString(a.Ipv6CidrBlock) == cidr
		}) {
		t.Fatal("updating the adopted VPC lost a CIDR association")
	}
}

// Moto does not provision EC2 IPAM pools. Envtest can still check that
// the VPC CRD admits the inputs and refuses their mutation.
func TestVPCIPAMInputsAreCreateOnly(t *testing.T) {
	if target(t) == "real" {
		t.Skip("checks the Kubernetes CRD with reconciliation paused")
	}
	e := start(t, "VPC.ec2")
	u := objOf("AWS::EC2::VPC", "ipam", map[string]any{
		"ipv4IpamPoolId": "ipam-pool-0123456789abcdef0", "ipv4NetmaskLength": int64(24),
	})
	u.SetAnnotations(map[string]string{"krm.hfl.dev/reconcile-policy": "pause"})
	if err := client.WithFieldValidation(e.c, metav1.FieldValidationStrict).Create(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	cur := e.get(t, u)
	if err := unstructured.SetNestedField(cur.Object, int64(25), "spec", "ipv4NetmaskLength"); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Update(e.ctx, cur, client.DryRunAll); err == nil || !strings.Contains(err.Error(), "create-only") {
		t.Fatalf("IPAM netmask update = %v, want a create-only refusal", err)
	}
	if calls := e.calls("CreateResource", "AWS::EC2::VPC"); len(calls) != 0 {
		t.Fatalf("admission test created a VPC: %v", calls)
	}
}
