// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

//go:build live

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/test/live"
	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
)

// The marks of tf-infra's live-test role (docs/live-runs.md): what it may
// make, and so all the mutation matrix can leave.
const (
	markKey    = "hfl.dev/live"
	markValue  = "ack-extensions"
	namePrefix = "hfl-live-ack-"
	zoneSuffix = ".hfl-live.test."
	iamNames   = "tests/immutable/iam-names.txt"
)

// matrixDeadline is how long deletes are retried: an EKS cluster or an RDS
// instance takes minutes to go, and what is in its subnets waits for it.
const matrixDeadline = 40 * time.Minute

type thing struct {
	id  string
	del func(context.Context) error
}

// matrix deletes what the mutation matrix made and fails unless a fresh
// listing then finds nothing. A listing that fails counts as not clean.
func matrix(ctx context.Context, fake string, list bool) error {
	var cfg aws.Config
	if fake != "" {
		c, err := fakeaws.Config(fake, live.Region())
		if err != nil {
			return err
		}
		cfg = c
	} else {
		r, err := live.Account(ctx, ".")
		if err != nil {
			return err
		}
		cfg = r.Config
	}
	deadline := time.Now().Add(matrixDeadline)
	for {
		things, err := matrixThings(ctx, cfg, fake != "")
		for _, t := range things {
			fmt.Printf("sweep: matrix: %s\n", t.id)
		}
		if err != nil {
			fmt.Printf("sweep: matrix: listing: %v\n", err)
		}
		if err == nil && len(things) == 0 {
			fmt.Println("sweep: matrix: nothing is left")
			return nil
		}
		if list || time.Now().After(deadline) {
			return fmt.Errorf("matrix: %d resource(s) left (listed above); listing error: %v", len(things), err)
		}
		for _, t := range things {
			if err := t.del(ctx); err != nil {
				fmt.Printf("sweep: matrix: %s: %v\n", t.id, err) // retried
			}
		}
		if fake == "" {
			time.Sleep(20 * time.Second)
		} else {
			time.Sleep(time.Second)
		}
	}
}

// code reports whether err is an AWS error with one of these codes.
func code(err error, codes ...string) bool {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return false
	}
	for _, c := range codes {
		if api.ErrorCode() == c {
			return true
		}
	}
	return false
}

// matrixThings lists what is under the marks, dependants first.
func matrixThings(ctx context.Context, cfg aws.Config, fake bool) ([]thing, error) {
	var out []thing
	var errs []error
	for _, f := range []func(context.Context, aws.Config, bool) ([]thing, error){
		eksThings, rdsThings, ec2Things, s3Things, zoneThings, kmsThings, iamThings,
	} {
		t, err := f(ctx, cfg, fake)
		out = append(out, t...)
		errs = append(errs, err)
	}
	return out, errors.Join(errs...)
}

// eksCall signs one EKS REST request: the module has no EKS client, and
// list and delete are all the sweep needs.
func eksCall(ctx context.Context, cfg aws.Config, method, path string, into any) error {
	base := "https://eks." + cfg.Region + ".amazonaws.com"
	if cfg.BaseEndpoint != nil {
		base = strings.TrimSuffix(*cfg.BaseEndpoint, "/")
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, nil)
	if err != nil {
		return err
	}
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return err
	}
	empty := sha256.Sum256(nil)
	if err := v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(empty[:]), "eks", cfg.Region, time.Now()); err != nil {
		return err
	}
	var client aws.HTTPClient = http.DefaultClient
	if cfg.HTTPClient != nil {
		client = cfg.HTTPClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("eks %s %s: %s: %s", method, path, resp.Status, body)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(body, into)
}

func eksThings(ctx context.Context, cfg aws.Config, _ bool) ([]thing, error) {
	var out []thing
	next := ""
	for {
		var page struct {
			Clusters  []string `json:"clusters"`
			NextToken string   `json:"nextToken"`
		}
		path := "/clusters"
		if next != "" {
			path += "?nextToken=" + url.QueryEscape(next)
		}
		if err := eksCall(ctx, cfg, http.MethodGet, path, &page); err != nil {
			return out, err
		}
		for _, name := range page.Clusters {
			if strings.HasPrefix(name, namePrefix) {
				out = append(out, thing{"eks cluster " + name, func(ctx context.Context) error {
					return eksCall(ctx, cfg, http.MethodDelete, "/clusters/"+url.PathEscape(name), nil)
				}})
			}
		}
		if next = page.NextToken; next == "" {
			return out, nil
		}
	}
}

func rdsThings(ctx context.Context, cfg aws.Config, _ bool) ([]thing, error) {
	c := rds.NewFromConfig(cfg)
	var out []thing
	var errs []error
	dbs := rds.NewDescribeDBInstancesPaginator(c, &rds.DescribeDBInstancesInput{})
	for dbs.HasMorePages() {
		page, err := dbs.NextPage(ctx)
		if err != nil {
			errs = append(errs, err)
			break
		}
		for _, d := range page.DBInstances {
			id, status := aws.ToString(d.DBInstanceIdentifier), aws.ToString(d.DBInstanceStatus)
			if !strings.HasPrefix(id, namePrefix) {
				continue
			}
			out = append(out, thing{"rds instance " + id + " (" + status + ")", func(ctx context.Context) error {
				if status == "deleting" {
					return nil
				}
				_, err := c.DeleteDBInstance(ctx, &rds.DeleteDBInstanceInput{DBInstanceIdentifier: &id,
					SkipFinalSnapshot: aws.Bool(true), DeleteAutomatedBackups: aws.Bool(true)})
				return err
			}})
		}
	}
	snaps := rds.NewDescribeDBSnapshotsPaginator(c, &rds.DescribeDBSnapshotsInput{SnapshotType: aws.String("manual")})
	for snaps.HasMorePages() {
		page, err := snaps.NextPage(ctx)
		if err != nil {
			errs = append(errs, err)
			break
		}
		for _, s := range page.DBSnapshots {
			id := aws.ToString(s.DBSnapshotIdentifier)
			if strings.HasPrefix(id, namePrefix) {
				out = append(out, thing{"rds snapshot " + id, func(ctx context.Context) error {
					_, err := c.DeleteDBSnapshot(ctx, &rds.DeleteDBSnapshotInput{DBSnapshotIdentifier: &id})
					return err
				}})
			}
		}
	}
	groups := rds.NewDescribeDBSubnetGroupsPaginator(c, &rds.DescribeDBSubnetGroupsInput{})
	for groups.HasMorePages() {
		page, err := groups.NextPage(ctx)
		if err != nil {
			errs = append(errs, err)
			break
		}
		for _, g := range page.DBSubnetGroups {
			name := aws.ToString(g.DBSubnetGroupName)
			if strings.HasPrefix(name, namePrefix) {
				out = append(out, thing{"rds subnet group " + name, func(ctx context.Context) error {
					_, err := c.DeleteDBSubnetGroup(ctx, &rds.DeleteDBSubnetGroupInput{DBSubnetGroupName: &name})
					return err
				}})
			}
		}
	}
	return out, errors.Join(errs...)
}

// ec2Things are the tagged network resources, in the order they can go.
// What AWS makes inside a VPC (its default route table, security group and
// network ACL) goes with it.
func ec2Things(ctx context.Context, cfg aws.Config, _ bool) ([]thing, error) {
	c := ec2.NewFromConfig(cfg)
	marked := []ec2types.Filter{{Name: aws.String("tag:" + markKey), Values: []string{markValue}}}
	var out []thing
	var errs []error

	nats, err := c.DescribeNatGateways(ctx, &ec2.DescribeNatGatewaysInput{Filter: marked})
	errs = append(errs, err)
	if err == nil {
		for _, g := range nats.NatGateways {
			if g.State == ec2types.NatGatewayStateDeleted {
				continue
			}
			id, state := aws.ToString(g.NatGatewayId), g.State
			out = append(out, thing{"ec2 NAT gateway " + id + " (" + string(state) + ")", func(ctx context.Context) error {
				if state == ec2types.NatGatewayStateDeleting {
					return nil
				}
				_, err := c.DeleteNatGateway(ctx, &ec2.DeleteNatGatewayInput{NatGatewayId: &id})
				return err
			}})
		}
	}
	addrs, err := c.DescribeAddresses(ctx, &ec2.DescribeAddressesInput{Filters: marked})
	errs = append(errs, err)
	if err == nil {
		for _, a := range addrs.Addresses {
			id := aws.ToString(a.AllocationId)
			out = append(out, thing{"ec2 address " + id, func(ctx context.Context) error {
				_, err := c.ReleaseAddress(ctx, &ec2.ReleaseAddressInput{AllocationId: &id})
				return err
			}})
		}
	}
	igws, err := c.DescribeInternetGateways(ctx, &ec2.DescribeInternetGatewaysInput{Filters: marked})
	errs = append(errs, err)
	if err == nil {
		for _, g := range igws.InternetGateways {
			id := aws.ToString(g.InternetGatewayId)
			out = append(out, thing{"ec2 internet gateway " + id, func(ctx context.Context) error {
				for _, a := range g.Attachments {
					if _, err := c.DetachInternetGateway(ctx, &ec2.DetachInternetGatewayInput{InternetGatewayId: &id, VpcId: a.VpcId}); err != nil {
						return err
					}
				}
				_, err := c.DeleteInternetGateway(ctx, &ec2.DeleteInternetGatewayInput{InternetGatewayId: &id})
				return err
			}})
		}
	}
	tables, err := c.DescribeRouteTables(ctx, &ec2.DescribeRouteTablesInput{Filters: marked})
	errs = append(errs, err)
	if err == nil {
		for _, t := range tables.RouteTables {
			main := false
			for _, a := range t.Associations {
				main = main || aws.ToBool(a.Main)
			}
			if main {
				continue // goes with its VPC
			}
			id := aws.ToString(t.RouteTableId)
			out = append(out, thing{"ec2 route table " + id, func(ctx context.Context) error {
				_, err := c.DeleteRouteTable(ctx, &ec2.DeleteRouteTableInput{RouteTableId: &id})
				return err
			}})
		}
	}
	sgs, err := c.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{Filters: marked})
	errs = append(errs, err)
	if err == nil {
		for _, g := range sgs.SecurityGroups {
			if aws.ToString(g.GroupName) == "default" {
				continue // goes with its VPC
			}
			id := aws.ToString(g.GroupId)
			out = append(out, thing{"ec2 security group " + id, func(ctx context.Context) error {
				_, err := c.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{GroupId: &id})
				return err
			}})
		}
	}
	subnets, err := c.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{Filters: marked})
	errs = append(errs, err)
	if err == nil {
		for _, s := range subnets.Subnets {
			id := aws.ToString(s.SubnetId)
			out = append(out, thing{"ec2 subnet " + id, func(ctx context.Context) error {
				_, err := c.DeleteSubnet(ctx, &ec2.DeleteSubnetInput{SubnetId: &id})
				return err
			}})
		}
	}
	vpcs, err := c.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{Filters: marked})
	errs = append(errs, err)
	if err == nil {
		for _, v := range vpcs.Vpcs {
			id := aws.ToString(v.VpcId)
			out = append(out, thing{"ec2 VPC " + id, func(ctx context.Context) error {
				_, err := c.DeleteVpc(ctx, &ec2.DeleteVpcInput{VpcId: &id})
				return err
			}})
		}
	}
	return out, errors.Join(errs...)
}

// s3Things are the run's buckets; the matrix puts no objects in them.
func s3Things(ctx context.Context, cfg aws.Config, fake bool) ([]thing, error) {
	c := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = fake })
	res, err := c.ListBuckets(ctx, &s3.ListBucketsInput{})
	if err != nil {
		return nil, err
	}
	var out []thing
	for _, b := range res.Buckets {
		name := aws.ToString(b.Name)
		if strings.HasPrefix(name, namePrefix) {
			out = append(out, thing{"s3 bucket " + name, func(ctx context.Context) error {
				_, err := c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: &name})
				return err
			}})
		}
	}
	return out, nil
}

func zoneThings(ctx context.Context, cfg aws.Config, _ bool) ([]thing, error) {
	c := route53.NewFromConfig(cfg)
	var out []thing
	pages := route53.NewListHostedZonesPaginator(c, &route53.ListHostedZonesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return out, err
		}
		for _, z := range page.HostedZones {
			name, id := aws.ToString(z.Name), aws.ToString(z.Id)
			if !strings.HasSuffix(name, zoneSuffix) {
				continue
			}
			out = append(out, thing{"route53 zone " + name + " " + id, func(ctx context.Context) error {
				records, err := c.ListResourceRecordSets(ctx, &route53.ListResourceRecordSetsInput{HostedZoneId: &id})
				if err != nil {
					return err
				}
				var changes []r53types.Change
				for _, r := range records.ResourceRecordSets {
					// A zone's own NS and SOA go with it.
					if aws.ToString(r.Name) == name && (r.Type == r53types.RRTypeNs || r.Type == r53types.RRTypeSoa) {
						continue
					}
					changes = append(changes, r53types.Change{Action: r53types.ChangeActionDelete, ResourceRecordSet: &r})
				}
				if len(changes) > 0 {
					if _, err := c.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{HostedZoneId: &id,
						ChangeBatch: &r53types.ChangeBatch{Changes: changes}}); err != nil {
						return err
					}
				}
				_, err = c.DeleteHostedZone(ctx, &route53.DeleteHostedZoneInput{Id: &id})
				return err
			}})
		}
	}
	return out, nil
}

// kmsThings are the tagged keys not yet scheduled for deletion, which is as
// gone as a key gets for seven days.
func kmsThings(ctx context.Context, cfg aws.Config, _ bool) ([]thing, error) {
	c := kms.NewFromConfig(cfg)
	var out []thing
	var errs []error
	pages := kms.NewListKeysPaginator(c, &kms.ListKeysInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return out, err
		}
		for _, k := range page.Keys {
			id := aws.ToString(k.KeyId)
			tags, err := c.ListResourceTags(ctx, &kms.ListResourceTagsInput{KeyId: &id})
			if err != nil {
				// The role reads the tags of its own keys only.
				if !code(err, "AccessDeniedException") {
					errs = append(errs, err)
				}
				continue
			}
			mine := false
			for _, t := range tags.Tags {
				mine = mine || aws.ToString(t.TagKey) == markKey && aws.ToString(t.TagValue) == markValue
			}
			if !mine {
				continue
			}
			d, err := c.DescribeKey(ctx, &kms.DescribeKeyInput{KeyId: &id})
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if d.KeyMetadata.KeyState == kmstypes.KeyStatePendingDeletion {
				continue
			}
			out = append(out, thing{"kms key " + id, func(ctx context.Context) error {
				_, err := c.ScheduleKeyDeletion(ctx, &kms.ScheduleKeyDeletionInput{KeyId: &id, PendingWindowInDays: aws.Int32(7)})
				return err
			}})
		}
	}
	return out, errors.Join(errs...)
}

// iamThings looks up each name of tests/immutable/iam-names.txt: the role
// may read its own roles and policies but not list IAM.
func iamThings(ctx context.Context, cfg aws.Config, _ bool) ([]thing, error) {
	c := iam.NewFromConfig(cfg)
	file, err := os.Open(iamNames)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	account, err := accountID(ctx, cfg)
	if err != nil {
		return nil, err
	}
	var out []thing
	var errs []error
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		f := strings.Fields(lines.Text())
		if len(f) != 2 || f[0] == "#" || f[0] != "role" && f[0] != "policy" {
			continue
		}
		name := namePrefix + f[1]
		if f[0] == "role" {
			if _, err := c.GetRole(ctx, &iam.GetRoleInput{RoleName: &name}); err != nil {
				if !code(err, "NoSuchEntity") {
					errs = append(errs, err)
				}
				continue
			}
			out = append(out, thing{"iam role " + name, func(ctx context.Context) error { return deleteRole(ctx, c, name) }})
			continue
		}
		arn := "arn:aws:iam::" + account + ":policy/" + name
		if _, err := c.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: &arn}); err != nil {
			if !code(err, "NoSuchEntity") {
				errs = append(errs, err)
			}
			continue
		}
		out = append(out, thing{"iam policy " + name, func(ctx context.Context) error { return deletePolicy(ctx, c, arn) }})
	}
	return out, errors.Join(append(errs, lines.Err())...)
}

func deleteRole(ctx context.Context, c *iam.Client, name string) error {
	attached, err := c.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{RoleName: &name})
	if err != nil {
		return err
	}
	for _, p := range attached.AttachedPolicies {
		if _, err := c.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{RoleName: &name, PolicyArn: p.PolicyArn}); err != nil {
			return err
		}
	}
	inline, err := c.ListRolePolicies(ctx, &iam.ListRolePoliciesInput{RoleName: &name})
	if err != nil {
		return err
	}
	for _, p := range inline.PolicyNames {
		if _, err := c.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{RoleName: &name, PolicyName: &p}); err != nil {
			return err
		}
	}
	_, err = c.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: &name})
	return err
}

func deletePolicy(ctx context.Context, c *iam.Client, arn string) error {
	versions, err := c.ListPolicyVersions(ctx, &iam.ListPolicyVersionsInput{PolicyArn: &arn})
	if err != nil {
		return err
	}
	for _, v := range versions.Versions {
		if !v.IsDefaultVersion {
			if _, err := c.DeletePolicyVersion(ctx, &iam.DeletePolicyVersionInput{PolicyArn: &arn, VersionId: v.VersionId}); err != nil {
				return err
			}
		}
	}
	_, err = c.DeletePolicy(ctx, &iam.DeletePolicyInput{PolicyArn: &arn})
	return err
}

// accountID is the account the credentials are in.
func accountID(ctx context.Context, cfg aws.Config) (string, error) {
	out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.Account), nil
}
