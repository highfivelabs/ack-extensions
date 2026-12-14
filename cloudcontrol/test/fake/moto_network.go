// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package fake

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// ---- The VPC network types on moto's EC2 (BND-509) ----
//
// AWS::EC2::VPC, Subnet, SecurityGroup, RouteTable and NatGateway, the
// Cloud Control kinds that take over ACK's. Each serves the properties
// moto's EC2 holds. The VPC backend reports IPv4 and IPv6 CIDR
// associations. IPAM allocation, VPC encryption control, private DNS
// name options and regional NAT gateways are unproven on the fake.

// ec2Err turns moto's "not found" into the handler's NotFound.
func ec2Err(err error, id string) error {
	if strings.Contains(code(err), "NotFound") {
		return NotFound("%s", id)
	}
	return err
}

func ec2TagMap(tags []ec2types.Tag) map[string]string {
	m := map[string]string{}
	for _, t := range tags {
		m[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return m
}

func setTags(m map[string]any, tags []ec2types.Tag) {
	if t := ec2TagMap(tags); len(t) > 0 {
		m["Tags"] = tagList(t)
	}
}

func tagSpec(kind ec2types.ResourceType, m map[string]any) []ec2types.TagSpecification {
	tags := tagsOf(m["Tags"])
	if len(tags) == 0 {
		return nil
	}
	return []ec2types.TagSpecification{{ResourceType: kind, Tags: ec2Tags(tags)}}
}

func optString(m map[string]any, k string) *string {
	if v := str(m, k); v != "" {
		return aws.String(v)
	}
	return nil
}

func changedBool(prev, next map[string]any, k string) (bool, bool) {
	v, ok := next[k].(bool)
	return v, ok && prev[k] != next[k]
}

// VPC is the backend of a VPC, identified by its ID.
type VPC struct{ EC2 *ec2.Client }

// NewVPC makes the backend.
func NewVPC(cfg aws.Config) *VPC { return &VPC{EC2: ec2.NewFromConfig(cfg)} }

func (b *VPC) Create(ctx context.Context, m map[string]any) (string, error) {
	in := &ec2.CreateVpcInput{CidrBlock: optString(m, "CidrBlock"), TagSpecifications: tagSpec(ec2types.ResourceTypeVpc, m)}
	if t := str(m, "InstanceTenancy"); t != "" {
		in.InstanceTenancy = ec2types.Tenancy(t)
	}
	out, err := b.EC2.CreateVpc(ctx, in)
	if err != nil {
		return "", InvalidRequest("%v", err)
	}
	id := aws.ToString(out.Vpc.VpcId)
	return id, b.attributes(ctx, id, map[string]any{}, m)
}

func (b *VPC) attributes(ctx context.Context, id string, prev, next map[string]any) error {
	if v, ok := changedBool(prev, next, "EnableDnsSupport"); ok {
		if _, err := b.EC2.ModifyVpcAttribute(ctx, &ec2.ModifyVpcAttributeInput{VpcId: &id, EnableDnsSupport: &ec2types.AttributeBooleanValue{Value: &v}}); err != nil {
			return InvalidRequest("%v", err)
		}
	}
	if v, ok := changedBool(prev, next, "EnableDnsHostnames"); ok {
		if _, err := b.EC2.ModifyVpcAttribute(ctx, &ec2.ModifyVpcAttributeInput{VpcId: &id, EnableDnsHostnames: &ec2types.AttributeBooleanValue{Value: &v}}); err != nil {
			return InvalidRequest("%v", err)
		}
	}
	return nil
}

func (b *VPC) Read(ctx context.Context, id string) (map[string]any, error) {
	out, err := b.EC2.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{VpcIds: []string{id}})
	if err != nil {
		return nil, ec2Err(err, id)
	}
	for _, v := range out.Vpcs {
		if aws.ToString(v.VpcId) != id {
			continue
		}
		m := map[string]any{"VpcId": id, "CidrBlock": aws.ToString(v.CidrBlock), "InstanceTenancy": string(v.InstanceTenancy)}
		associations := make([]string, 0, len(v.CidrBlockAssociationSet))
		for _, assoc := range v.CidrBlockAssociationSet {
			if assoc.CidrBlockState != nil && assoc.CidrBlockState.State == ec2types.VpcCidrBlockStateCodeAssociated {
				associations = append(associations, aws.ToString(assoc.AssociationId))
			}
		}
		ipv6Blocks := make([]string, 0, len(v.Ipv6CidrBlockAssociationSet))
		for _, assoc := range v.Ipv6CidrBlockAssociationSet {
			if assoc.Ipv6CidrBlockState != nil && assoc.Ipv6CidrBlockState.State == ec2types.VpcCidrBlockStateCodeAssociated {
				ipv6Blocks = append(ipv6Blocks, aws.ToString(assoc.Ipv6CidrBlock))
			}
		}
		m["CidrBlockAssociations"] = associations
		m["Ipv6CidrBlocks"] = ipv6Blocks
		for name, attr := range map[string]ec2types.VpcAttributeName{"EnableDnsSupport": ec2types.VpcAttributeNameEnableDnsSupport, "EnableDnsHostnames": ec2types.VpcAttributeNameEnableDnsHostnames} {
			a, err := b.EC2.DescribeVpcAttribute(ctx, &ec2.DescribeVpcAttributeInput{VpcId: &id, Attribute: attr})
			if err != nil {
				return nil, err
			}
			val := a.EnableDnsSupport
			if attr == ec2types.VpcAttributeNameEnableDnsHostnames {
				val = a.EnableDnsHostnames
			}
			if val != nil {
				m[name] = aws.ToBool(val.Value)
			}
		}
		setTags(m, v.Tags)
		return m, nil
	}
	return nil, NotFound("%s", id)
}

func (b *VPC) Update(ctx context.Context, id string, prev, next map[string]any) error {
	if err := b.attributes(ctx, id, prev, next); err != nil {
		return err
	}
	return ec2SyncTags(ctx, b.EC2, id, prev, next)
}

func (b *VPC) Delete(ctx context.Context, id string) error {
	if _, err := b.Read(ctx, id); err != nil {
		return err
	}
	_, err := b.EC2.DeleteVpc(ctx, &ec2.DeleteVpcInput{VpcId: &id})
	return err
}

// Subnet is the backend of a subnet, identified by its ID.
type Subnet struct{ EC2 *ec2.Client }

// NewSubnet makes the backend.
func NewSubnet(cfg aws.Config) *Subnet { return &Subnet{EC2: ec2.NewFromConfig(cfg)} }

func (b *Subnet) Create(ctx context.Context, m map[string]any) (string, error) {
	out, err := b.EC2.CreateSubnet(ctx, &ec2.CreateSubnetInput{
		VpcId: optString(m, "VpcId"), CidrBlock: optString(m, "CidrBlock"), AvailabilityZone: optString(m, "AvailabilityZone"),
		TagSpecifications: tagSpec(ec2types.ResourceTypeSubnet, m),
	})
	if err != nil {
		return "", InvalidRequest("%v", err)
	}
	id := aws.ToString(out.Subnet.SubnetId)
	return id, b.attributes(ctx, id, map[string]any{}, m)
}

func (b *Subnet) attributes(ctx context.Context, id string, prev, next map[string]any) error {
	if v, ok := changedBool(prev, next, "MapPublicIpOnLaunch"); ok {
		if _, err := b.EC2.ModifySubnetAttribute(ctx, &ec2.ModifySubnetAttributeInput{SubnetId: &id, MapPublicIpOnLaunch: &ec2types.AttributeBooleanValue{Value: &v}}); err != nil {
			return InvalidRequest("%v", err)
		}
	}
	return nil
}

func (b *Subnet) Read(ctx context.Context, id string) (map[string]any, error) {
	out, err := b.EC2.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{SubnetIds: []string{id}})
	if err != nil {
		return nil, ec2Err(err, id)
	}
	for _, s := range out.Subnets {
		if aws.ToString(s.SubnetId) != id {
			continue
		}
		m := map[string]any{
			"SubnetId": id, "VpcId": aws.ToString(s.VpcId), "CidrBlock": aws.ToString(s.CidrBlock),
			"AvailabilityZone": aws.ToString(s.AvailabilityZone), "AvailabilityZoneId": aws.ToString(s.AvailabilityZoneId),
			"MapPublicIpOnLaunch": aws.ToBool(s.MapPublicIpOnLaunch),
		}
		setTags(m, s.Tags)
		return m, nil
	}
	return nil, NotFound("%s", id)
}

func (b *Subnet) Update(ctx context.Context, id string, prev, next map[string]any) error {
	if err := b.attributes(ctx, id, prev, next); err != nil {
		return err
	}
	return ec2SyncTags(ctx, b.EC2, id, prev, next)
}

func (b *Subnet) Delete(ctx context.Context, id string) error {
	if _, err := b.Read(ctx, id); err != nil {
		return err
	}
	_, err := b.EC2.DeleteSubnet(ctx, &ec2.DeleteSubnetInput{SubnetId: &id})
	return err
}

// SecurityGroup is the backend of a security group with its rules in the
// type's SecurityGroupIngress and SecurityGroupEgress, identified by its
// ID. Rules to IPv4 ranges and to security groups are served.
type SecurityGroup struct{ EC2 *ec2.Client }

// NewSecurityGroup makes the backend.
func NewSecurityGroup(cfg aws.Config) *SecurityGroup {
	return &SecurityGroup{EC2: ec2.NewFromConfig(cfg)}
}

func rulePort(v any) *int32 {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case int64:
		f = float64(n)
	case json.Number:
		f, _ = n.Float64()
	default:
		return nil
	}
	return aws.Int32(int32(f))
}

// permissions turns the type's rules into EC2's; peer names the property
// that holds another group's ID.
func permissions(v any, peer string) []ec2types.IpPermission {
	l, _ := v.([]any)
	var out []ec2types.IpPermission
	for _, x := range l {
		r, _ := x.(map[string]any)
		p := ec2types.IpPermission{IpProtocol: aws.String(str(r, "IpProtocol")), FromPort: rulePort(r["FromPort"]), ToPort: rulePort(r["ToPort"])}
		if c := str(r, "CidrIp"); c != "" {
			p.IpRanges = []ec2types.IpRange{{CidrIp: &c, Description: optString(r, "Description")}}
		}
		if g := str(r, peer); g != "" {
			p.UserIdGroupPairs = []ec2types.UserIdGroupPair{{GroupId: &g, Description: optString(r, "Description")}}
		}
		out = append(out, p)
	}
	return out
}

// rules is permissions the other way: one rule per peer.
func rules(perms []ec2types.IpPermission, peer string) []any {
	var out []any
	for _, p := range perms {
		base := func() map[string]any {
			r := map[string]any{"IpProtocol": aws.ToString(p.IpProtocol)}
			if aws.ToString(p.IpProtocol) != "-1" {
				if p.FromPort != nil {
					r["FromPort"] = float64(*p.FromPort)
				}
				if p.ToPort != nil {
					r["ToPort"] = float64(*p.ToPort)
				}
			}
			return r
		}
		for _, c := range p.IpRanges {
			r := base()
			r["CidrIp"] = aws.ToString(c.CidrIp)
			if d := aws.ToString(c.Description); d != "" {
				r["Description"] = d
			}
			out = append(out, r)
		}
		for _, g := range p.UserIdGroupPairs {
			r := base()
			r[peer] = aws.ToString(g.GroupId)
			if d := aws.ToString(g.Description); d != "" {
				r["Description"] = d
			}
			out = append(out, r)
		}
	}
	return out
}

func (b *SecurityGroup) Create(ctx context.Context, m map[string]any) (string, error) {
	name := str(m, "GroupName")
	if name == "" {
		name = "sg-" + str(m, "GroupDescription")
	}
	out, err := b.EC2.CreateSecurityGroup(ctx, &ec2.CreateSecurityGroupInput{
		GroupName: &name, Description: optString(m, "GroupDescription"), VpcId: optString(m, "VpcId"),
		TagSpecifications: tagSpec(ec2types.ResourceTypeSecurityGroup, m),
	})
	if err != nil {
		return "", InvalidRequest("%v", err)
	}
	id := aws.ToString(out.GroupId)
	return id, b.sync(ctx, id, map[string]any{}, m)
}

// sync replaces a direction's rules when the request changes them.
func (b *SecurityGroup) sync(ctx context.Context, id string, prev, next map[string]any) error {
	cur, err := b.group(ctx, id)
	if err != nil {
		return err
	}
	if v, ok := next["SecurityGroupIngress"]; ok && !reflect.DeepEqual(prev["SecurityGroupIngress"], v) {
		if len(cur.IpPermissions) > 0 {
			if _, err := b.EC2.RevokeSecurityGroupIngress(ctx, &ec2.RevokeSecurityGroupIngressInput{GroupId: &id, IpPermissions: cur.IpPermissions}); err != nil {
				return InvalidRequest("%v", err)
			}
		}
		if p := permissions(v, "SourceSecurityGroupId"); len(p) > 0 {
			if _, err := b.EC2.AuthorizeSecurityGroupIngress(ctx, &ec2.AuthorizeSecurityGroupIngressInput{GroupId: &id, IpPermissions: p}); err != nil {
				return InvalidRequest("%v", err)
			}
		}
	}
	if v, ok := next["SecurityGroupEgress"]; ok && !reflect.DeepEqual(prev["SecurityGroupEgress"], v) {
		if len(cur.IpPermissionsEgress) > 0 {
			if _, err := b.EC2.RevokeSecurityGroupEgress(ctx, &ec2.RevokeSecurityGroupEgressInput{GroupId: &id, IpPermissions: cur.IpPermissionsEgress}); err != nil {
				return InvalidRequest("%v", err)
			}
		}
		if p := permissions(v, "DestinationSecurityGroupId"); len(p) > 0 {
			if _, err := b.EC2.AuthorizeSecurityGroupEgress(ctx, &ec2.AuthorizeSecurityGroupEgressInput{GroupId: &id, IpPermissions: p}); err != nil {
				return InvalidRequest("%v", err)
			}
		}
	}
	return nil
}

func (b *SecurityGroup) group(ctx context.Context, id string) (*ec2types.SecurityGroup, error) {
	out, err := b.EC2.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{GroupIds: []string{id}})
	if err != nil {
		return nil, ec2Err(err, id)
	}
	for i := range out.SecurityGroups {
		if aws.ToString(out.SecurityGroups[i].GroupId) == id {
			return &out.SecurityGroups[i], nil
		}
	}
	return nil, NotFound("%s", id)
}

func (b *SecurityGroup) Read(ctx context.Context, id string) (map[string]any, error) {
	g, err := b.group(ctx, id)
	if err != nil {
		return nil, err
	}
	m := map[string]any{
		"Id": id, "GroupId": id, "GroupName": aws.ToString(g.GroupName),
		"GroupDescription": aws.ToString(g.Description), "VpcId": aws.ToString(g.VpcId),
	}
	if r := rules(g.IpPermissions, "SourceSecurityGroupId"); len(r) > 0 {
		m["SecurityGroupIngress"] = r
	}
	if r := rules(g.IpPermissionsEgress, "DestinationSecurityGroupId"); len(r) > 0 {
		m["SecurityGroupEgress"] = r
	}
	setTags(m, g.Tags)
	return m, nil
}

func (b *SecurityGroup) Update(ctx context.Context, id string, prev, next map[string]any) error {
	if err := b.sync(ctx, id, prev, next); err != nil {
		return err
	}
	return ec2SyncTags(ctx, b.EC2, id, prev, next)
}

func (b *SecurityGroup) Delete(ctx context.Context, id string) error {
	if _, err := b.group(ctx, id); err != nil {
		return err
	}
	_, err := b.EC2.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{GroupId: &id})
	return err
}

// RouteTable is the backend of a route table, identified by its ID. The
// type has no routes or associations: they are types of their own.
type RouteTable struct{ EC2 *ec2.Client }

// NewRouteTable makes the backend.
func NewRouteTable(cfg aws.Config) *RouteTable { return &RouteTable{EC2: ec2.NewFromConfig(cfg)} }

func (b *RouteTable) Create(ctx context.Context, m map[string]any) (string, error) {
	out, err := b.EC2.CreateRouteTable(ctx, &ec2.CreateRouteTableInput{VpcId: optString(m, "VpcId"), TagSpecifications: tagSpec(ec2types.ResourceTypeRouteTable, m)})
	if err != nil {
		return "", InvalidRequest("%v", err)
	}
	return aws.ToString(out.RouteTable.RouteTableId), nil
}

func (b *RouteTable) Read(ctx context.Context, id string) (map[string]any, error) {
	out, err := b.EC2.DescribeRouteTables(ctx, &ec2.DescribeRouteTablesInput{RouteTableIds: []string{id}})
	if err != nil {
		return nil, ec2Err(err, id)
	}
	for _, r := range out.RouteTables {
		if aws.ToString(r.RouteTableId) != id {
			continue
		}
		m := map[string]any{"RouteTableId": id, "VpcId": aws.ToString(r.VpcId)}
		setTags(m, r.Tags)
		return m, nil
	}
	return nil, NotFound("%s", id)
}

func (b *RouteTable) Update(ctx context.Context, id string, prev, next map[string]any) error {
	return ec2SyncTags(ctx, b.EC2, id, prev, next)
}

func (b *RouteTable) Delete(ctx context.Context, id string) error {
	if _, err := b.Read(ctx, id); err != nil {
		return err
	}
	_, err := b.EC2.DeleteRouteTable(ctx, &ec2.DeleteRouteTableInput{RouteTableId: &id})
	return err
}

// NatGateway is the backend of a zonal NAT gateway, identified by its ID.
// moto keeps a deleted gateway with state "deleted"; the read treats it as
// gone.
type NatGateway struct{ EC2 *ec2.Client }

// NewNatGateway makes the backend.
func NewNatGateway(cfg aws.Config) *NatGateway { return &NatGateway{EC2: ec2.NewFromConfig(cfg)} }

func (b *NatGateway) Create(ctx context.Context, m map[string]any) (string, error) {
	in := &ec2.CreateNatGatewayInput{SubnetId: optString(m, "SubnetId"), AllocationId: optString(m, "AllocationId"), TagSpecifications: tagSpec(ec2types.ResourceTypeNatgateway, m)}
	if t := str(m, "ConnectivityType"); t != "" {
		in.ConnectivityType = ec2types.ConnectivityType(t)
	}
	out, err := b.EC2.CreateNatGateway(ctx, in)
	if err != nil {
		return "", InvalidRequest("%v", err)
	}
	return aws.ToString(out.NatGateway.NatGatewayId), nil
}

func (b *NatGateway) Read(ctx context.Context, id string) (map[string]any, error) {
	out, err := b.EC2.DescribeNatGateways(ctx, &ec2.DescribeNatGatewaysInput{NatGatewayIds: []string{id}})
	if err != nil {
		return nil, ec2Err(err, id)
	}
	for _, n := range out.NatGateways {
		if aws.ToString(n.NatGatewayId) != id || n.State == ec2types.NatGatewayStateDeleted {
			continue
		}
		m := map[string]any{"NatGatewayId": id, "SubnetId": aws.ToString(n.SubnetId), "VpcId": aws.ToString(n.VpcId)}
		if t := string(n.ConnectivityType); t != "" {
			m["ConnectivityType"] = t
		}
		for _, a := range n.NatGatewayAddresses {
			if v := aws.ToString(a.AllocationId); v != "" {
				m["AllocationId"] = v
			}
		}
		setTags(m, n.Tags)
		return m, nil
	}
	return nil, NotFound("%s", id)
}

func (b *NatGateway) Update(ctx context.Context, id string, prev, next map[string]any) error {
	return ec2SyncTags(ctx, b.EC2, id, prev, next)
}

func (b *NatGateway) Delete(ctx context.Context, id string) error {
	if _, err := b.Read(ctx, id); err != nil {
		return err
	}
	_, err := b.EC2.DeleteNatGateway(ctx, &ec2.DeleteNatGatewayInput{NatGatewayId: &id})
	return err
}
