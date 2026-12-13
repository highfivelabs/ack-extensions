# Upstream text for create-only fields (not opened)

Drafts for `aws-controllers-k8s` (BND-502, BND-507). Nothing here has been
opened upstream: agents never write to upstream, and the builder opens it,
signing the CLA as an individual. The patches are in
`patches/<service>-controller/`; each upstream pull request also needs the
controller's regenerated `apis/v1alpha1` markers (`make build-controller`).
Meanwhile this repository's install refuses these changes at admission
(`config/admission/create-only.yaml`).

Two changes, offered separately.

## Issue (aws-controllers-k8s/community)

**Title:** Resources report Synced=True while AWS keeps the old value of a create-only field

Changing a spec field AWS cannot modify is often accepted by the API server,
dropped by the controller's update, and reported as `ACK.ResourceSynced=True`
and `Ready=True`. The spec then says one thing and AWS another, with no
condition or event.

Reproduced on kind against moto with released controllers, for example
ec2-controller v1.23.1:

1. Create a `Subnet` with `cidrBlock: 10.60.11.0/24`; wait for Ready.
2. Change `cidrBlock` to `10.60.12.0/24`.
3. The object stays `Ready=True`, `ACK.ResourceSynced=True`. `DescribeSubnets`
   still shows `10.60.11.0/24`.

The same happens with `SecurityGroup.vpcID` and `.name`, `RouteTable.vpcID`,
`NATGateway.subnetID`, `Role.path`, and `Policy.description`.

Two causes:
* few fields are marked `is_immutable` (compare CloudFormation's
  `createOnlyProperties`);
* hand-written update functions return the desired object as the result.

## PR 1 (one per controller): mark create-only fields immutable

**Title:** Mark create-only fields `is_immutable`

Sets `is_immutable: true` on the spec fields CloudFormation lists in
`createOnlyProperties`, so the CRD refuses the change at admission instead of
the controller dropping it. Fields the controller's own update does change
(for example TransitGateway attachment subnets, or a DB instance's subnet
group, or a key ID that AWS answers with the key's ARN) are left unmarked,
as are objects the controller writes back from AWS's answer and
`conditionalCreateOnlyProperties`.

Note for reviewers: this is a behavior change for anyone relying on editing
these fields being accepted. A rule on an ID field does not cover its
reference field (`vpcID` against `vpcRef`); PR 2 covers that for ec2.

RDS names need one more thing first (aws-controllers-k8s/code-generator).
AWS stores identifiers in lower case and the controller writes them back, so
`self == oldSelf` leaves `Matrix-Mixed-Case` never synced. The rule has to be
`self.lowerAscii() == oldSelf.lowerAscii()`, which the generator cannot
emit. Leave those RDS fields out of PR 1 until it can.

## PR 2 (ec2-controller): fail updates that cannot apply a change

**Title:** Return a terminal error for changes an update has no AWS call for

The hand-written updates of Subnet, SecurityGroup, RouteTable, VPC and
NATGateway return `desired` as the result. A changed field with no modify call
is therefore reported as synced. They now return a terminal error naming the
field, as eks-controller does for `kubernetesNetworkConfig.ipFamily`. This also
catches a changed `vpcRef`, which a CRD rule cannot see.

## Other findings to raise

* route53 `HostedZone.hostedZoneConfig.comment`: AWS updates it in place; the
  controller never calls `UpdateHostedZoneComment` and reports Synced=True.
* A changed name on `DBInstance.dbInstanceIdentifier` or `DBSubnetGroup.name`
  creates a second resource and leaves the first behind (PR 1 refuses it).
* moto (getmoto/moto): `modify_db_subnet_group` pops the group and never stores
  it again (`moto/rds/models.py`).
