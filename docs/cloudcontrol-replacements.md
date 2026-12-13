# Cloud Control kinds that take over ACK's

Some ACK kinds report `Ready=True` while AWS keeps the old value, or make a
second resource and leave the first behind
([`mutation-matrix.md`](mutation-matrix.md), BND-502). Decided by Brandon,
2026-12-13 ([`plan.md`](plan.md) section 9, question 30): Cloud Control kinds
([`cloudcontrol.md`](cloudcontrol.md)) start replacing ACK's for the affected
types now. The alternative, waiting for the live runs, was not taken.

**Nothing here has run on real AWS.** Everything below was shown on the fake
(moto and the fake Cloud Control over it). Live runs decide whether these
kinds stay, and no ACK kind is retired before they agree.

## Every kind and field where released ACK was wrong

From the mutation matrix, on ACK's released controllers. "Full CRUD" is
whether the type's CloudFormation registry schema has create, read, update,
delete and list handlers, which Cloud Control needs.

| ACK kind and field | What ACK did | CloudFormation type | Full CRUD | The property is | Cloud Control kind here |
| --- | --- | --- | --- | --- | --- |
| ec2 `Subnet.cidrBlock` | synced, unchanged | `AWS::EC2::Subnet` | yes | create-only | yes, this slice |
| ec2 `Subnet.availabilityZone` | synced, unchanged | `AWS::EC2::Subnet` | yes | create-only | yes, this slice |
| ec2 `SecurityGroup.vpcID` | synced, unchanged | `AWS::EC2::SecurityGroup` | yes | create-only | yes, this slice |
| ec2 `SecurityGroup.name` | synced, unchanged | `AWS::EC2::SecurityGroup` | yes | create-only | yes, this slice |
| ec2 `RouteTable.vpcID`, `.vpcRef` | synced, unchanged | `AWS::EC2::RouteTable` | yes | create-only | yes, this slice |
| ec2 `NATGateway.subnetID` | synced, unchanged | `AWS::EC2::NatGateway` | yes | create-only | yes, this slice |
| ec2 `VPC.instanceTenancy` | synced, unchanged | `AWS::EC2::VPC` | yes | conditionally create-only | yes, this slice |
| iam `Role.path` | synced, unchanged | `AWS::IAM::Role` | yes | create-only | not served |
| iam `Policy.description` | synced, unchanged | `AWS::IAM::ManagedPolicy` | yes | create-only | not served |
| route53 `HostedZone.hostedZoneConfig.comment` | synced, unchanged | `AWS::Route53::HostedZone` | yes | updatable | not served |
| rds `DBInstance.dbInstanceIdentifier` | second instance, first left | `AWS::RDS::DBInstance` | yes | create-only | not served |
| rds `DBSubnetGroup.name` | second group, first left | `AWS::RDS::DBSubnetGroup` | yes | create-only | not served |

`Subnet.availabilityZone` is from BND-500's run
([`immutable-fields.md`](immutable-fields.md)). Every type above can be
served by Cloud Control; the five "not served" ones need a line each in
`cloudcontrol/types.yaml`, a fake backend and the same adoption check.
`HostedZone.hostedZoneConfig.comment` is updatable, so it is the one row
where only the handler decides whether Cloud Control does better.

Separately, the install refuses the create-only rows at admission on ACK's
own kinds (BND-507, question 29).

## The install switch

The default install has none of these kinds. To add them:

```sh
kubectl apply --server-side -k cloudcontrol/config/crds-replacing-ack
```

or install `config/replace-ack` (everything `config/default` installs, plus
these CRDs) in its place. Then:

- **Name them in the environment's `CloudControlContext`** (`kinds:
  [VPC.ec2, Subnet.ec2, SecurityGroup.ec2, RouteTable.ec2, NatGateway.ec2,
  ...]`), or name no kinds at all. A running manager picks up a CRD installed
  later only when it restarts.
- **Name them when making the environment's role** (`task cloudcontrol:iam
  ... KINDS=...`, listing every kind the environment uses). A role made with
  `KINDS` empty leaves these five out.

**Turning the switch off.** Removing these CRDs (`kubectl delete -k`, or a
pruning tool moved back to `config/default`) deletes every object of these
kinds, and a running manager then deletes their resources in AWS. First:

1. Annotate every object of these kinds
   `services.k8s.aws/deletion-policy=retain`, and check it is there.
2. Delete the objects, and adopt the resources with ACK if wanted.
3. Then remove the CRDs.

| Cloud Control kind (`ec2.cloudcontrol.aws.hfl.dev`) | Takes over (`ec2.services.k8s.aws`) | References |
| --- | --- | --- |
| `VPC` | `VPC` | |
| `Subnet` | `Subnet` | `vpcRef` |
| `SecurityGroup` | `SecurityGroup` | `vpcRef` |
| `RouteTable` | `RouteTable` | `vpcRef` |
| `NatGateway` | `NATGateway` | `vpcRef`, `subnetRef`, `allocationRef` (ACK's `ElasticIPAddress`) |

## Moving an object without recreating the resource

The resource is never deleted: ACK lets go of it, and the Cloud Control
object adopts it by its ID. `TestAdoptFromACK`
(`cloudcontrol/test/e2e/ec2_replace_test.go`) does this with ACK's released
ec2-controller making all five objects on moto.

**Read "What these kinds do not manage" first.** A route table with routes
should not move yet.

**Order:** move what points at an object before the object itself:
`NATGateway`, `RouteTable` and `SecurityGroup`, then `Subnet`, then `VPC`.
Every other object that references the ACK object (`vpcRef`, `subnetRefs`,
ACK's kinds or ours) must first be given the ID instead, or its reference
stops resolving.

The install's create-only policies (BND-507,
[`immutable-create-only.md`](immutable-create-only.md)) refuse that swap on an
ACK object where the field is create-only, even though the ID names the same
resource: `spec.vpcRef cannot be replaced by spec.vpcID`. For such an object,
delete its kind's binding, make the swap, and apply the policies again:

```sh
kubectl delete validatingadmissionpolicybinding ack-extensions-create-only-ec2-subnets
# make the swap
kubectl apply --server-side -k config/admission
```

While the binding is gone, no create-only change to that kind is refused.
`TestAdoptFromACK` runs with the policies installed and checks both the
refusal and the swap without the binding.

For each object:

1. Note its ID (`status.vpcID`, `status.subnetID`, `status.id`,
   `status.routeTableID`, `status.natGatewayID`).
2. Tell ACK to keep the resource, and check the annotation is there:
   ```sh
   kubectl annotate vpcs.ec2.services.k8s.aws net services.k8s.aws/deletion-policy=retain
   ```
3. Delete the ACK object. Nothing in AWS changes.
4. Create the Cloud Control object with the same name, or any name:
   ```yaml
   apiVersion: ec2.cloudcontrol.aws.hfl.dev/v1alpha1
   kind: Subnet
   metadata:
     name: public-a
     annotations:
       services.k8s.aws/adoption-policy: adopt
       services.k8s.aws/adoption-fields: '{"identifier": "subnet-0123456789abcdef0"}'
   spec:
     vpcId: vpc-0123456789abcdef0
   ```
   Give what the kind requires (`vpcId` for a subnet or route table,
   `groupDescription` for a security group, nothing for a VPC or NAT
   gateway). **Give IDs, not references**: the adoption writes `spec` from
   AWS, and an object with `vpcRef` cannot also take `vpcId`, so `spec` stays
   unfilled.
5. Wait for `ACK.ResourceSynced=True`. `spec` now holds what AWS holds,
   without the `services.k8s.aws/*` tags.

The one change AWS sees is that ACK's two tags
(`services.k8s.aws/controller-version` and `services.k8s.aws/namespace`) are
rewritten with this manager's values.

**After adoption the object owns the resource:** deleting it deletes the
resource unless it is annotated `deletion-policy: retain` or the context's
`deletionPolicy` is `retain`.

To go back, do the same the other way: retain, delete, and adopt with ACK.

## What this retires, once live runs agree

ACK's ec2 `VPC`, `Subnet`, `SecurityGroup`, `RouteTable` and `NATGateway`.
Until then both are installed side by side and ACK's stay the default. Never
point an ACK object and a Cloud Control object at one resource.

What has to be true first:

1. A live run of the five Cloud Control types agrees with the fake: the
   handlers refuse or apply what the fake did, and an adoption changes only the
   tags. None has been run, and the `live-aws` workflow
   ([`live-runs.md`](live-runs.md)) does not do it: its mutation matrix runs
   ACK's kinds only.
2. The fields below are covered, or nothing in use needs them.

## What these kinds do not manage

A Cloud Control type is narrower than ACK's kind of the same name. What ACK
managed and these do not stays in AWS as it was, managed by nobody:

| ACK field | CloudFormation type it lives in | Served here |
| --- | --- | --- |
| `RouteTable.routes` | `AWS::EC2::Route` | no |
| `Subnet.routeTables` (associations) | `AWS::EC2::SubnetRouteTableAssociation` | no |
| `VPC.cidrBlocks` after the first | `AWS::EC2::VPCCidrBlock` | no |
| `VPC.disallowSecurityGroupDefaultRules` | none | no |

Security group rules are covered: they are inline
(`securityGroupIngress`, `securityGroupEgress`).

## What the fake cannot show

- Any real handler: its answer to a create-only, conditional or ignored
  change, the defaults it fills, and whether a `GetResource` of a resource
  ACK made returns properties the fake does not (which adoption would then
  write into `spec`).
- IPAM, IPv6, VPC encryption control, private DNS name options and regional
  NAT gateways: the fake's backends for these five types do not serve them
  (`cloudcontrol/test/fake/moto_network.go`).
- Real permissions: the generated IAM policies of these kinds have not been
  used against AWS.
