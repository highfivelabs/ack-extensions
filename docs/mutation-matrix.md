# The mutation matrix

What happens to a change after it is made to an ACK object: whether it is
applied, refused, or reported as applied while AWS keeps the old value
(BND-502). Measured on 2026-12-12 and 13 on kind against moto 5.2.5, with
ACK's released controllers (ec2 v1.23.1, iam v1.11.3, kms v1.7.0,
rds v1.14.2, s3 v1.15.0, route53 v1.8.0, eks v1.26.0). No run reached real
AWS yet: the workflow that makes one is `.github/workflows/live-aws.yml`
(BND-512; "Live, on real AWS" below). [`immutable-fields.md`](immutable-fields.md)
has how ACK decides what is immutable.

```sh
tests/immutable/matrix.sh             # released CRDs and controllers
PATCHED=1 tests/immutable/matrix.sh   # with patches/<service>-controller/
POLICY=1 tests/immutable/matrix.sh    # released ACK plus the install's policies
tests/immutable/cloudcontrol.sh       # the Cloud Control column
```

## Results

36 changes across 14 kinds, each on its own object. A **silent false success**
is an object that says `Ready=True` while AWS holds something else.

| | Released ACK | With `patches/` | Cloud Control (below) |
| --- | --- | --- | --- |
| Silent false success | 10 | 1 | 0 after this change's fix; 1 before it |
| Second resource made, first left behind, `Ready=True` | 2 | 0 | 0 of 1 name change |
| Refused at admission | 9 | 20 | 6: every create-only and name change |
| Not applied, and the object says so | 3 | 3 | 0 |
| Applied | 10 | 10 | 4 (3 in place, 1 conditional), by the fake |
| Not measurable on moto | 2 | 2 | - |

The Cloud Control column is 10 changes on 5 EC2 kinds, not the 36.

* **Released ACK:** the silent ones are `Subnet.cidrBlock`,
  `SecurityGroup.vpcID` and `.name`, `RouteTable.vpcID` and `.vpcRef`,
  `NATGateway.subnetID`, `Role.path`, `Policy.description`,
  `VPC.instanceTenancy` and `HostedZone.hostedZoneConfig.comment`. A changed
  `dbInstanceIdentifier` or `DBSubnetGroup.name` created a second resource.
* **With the patches:** the CRD rule refuses 20 changes; the ec2 hook patch
  ends `VPC.instanceTenancy` and `RouteTable.vpcRef` with a terminal
  condition. `HostedZone.hostedZoneConfig.comment` stays silent.

## The install's admission policies

`config/admission/create-only.yaml` (BND-507, `docs/plan.md` question 29)
refuses the same changes on the released CRDs and controllers: one
`ValidatingAdmissionPolicy` and binding per ACK kind, installed by
`config/default`. `hack/ack-immutable.sh` writes it from the fields the
patches mark, plus those `patches/ec2-controller/0002` refuses. The refusal
names the field:

```text
spec.cidrBlock cannot be changed after the resource is created: put it back, or delete the object and create it again
```

It differs from the patches in three ways:

* A change is refused before it is stored, `VPC.instanceTenancy` and
  `vpcRef` included, instead of a terminal condition afterwards.
* Replacing a create-only ID by its reference (`vpcID` by `vpcRef`), or the
  reference by the ID, is refused even where both name the same thing:
  admission cannot resolve a reference.
* A list of strings is compared as a set, so AWS answering in another order
  is not a change.
* It can be turned off per kind, by deleting that kind's
  `ValidatingAdmissionPolicyBinding` (README, "Install").

Objects and lists of objects that a controller writes back from AWS's answer
(`Instance.networkInterfaces`, for one) are not marked, here or in the
patches: the rule would refuse the controller's own write
([`immutable-create-only.md`](immutable-create-only.md) lists each). A change
to one behaves as on released ACK.

Like the CRD rule `self == oldSelf`, it compares a field only when the object
held it before and after, so the controller can fill in a value AWS chose.
The same opening is left: taking a field out and then setting another value,
in two edits, is not refused. Kinds served from ACK's `main` that the matrix
does not run are covered by `hack/ack-immutable/policy_test.go` (envtest, a
stand-in CRD per kind), which checks the policy, not the controller.

`HostedZone.hostedZoneConfig.comment` is still accepted and never sent: AWS
changes it in place, so no admission rule should refuse it. The fix is the
controller's (`UpdateHostedZoneComment`), listed for upstream.

### Measured with the policies (2026-12-13)

`POLICY=1 tests/immutable/matrix.sh` on a Spot VM: released ACK, moto, and the
policies installed. It runs one case more than the table under "Results"
(`Subnet.availabilityZone`), 37 in all:

| Outcome | Cases |
| --- | --- |
| Refused at admission | 23 |
| Applied (one on a `Cluster` that never reaches Ready on moto) | 10 |
| Not applied, and the object says so (`VPC.cidrBlocks`) | 1 |
| Silent false success (`HostedZone.hostedZoneConfig.comment`) | 1 |
| Not measurable on moto (`Bucket` tagging, `DBSubnetGroup.description`) | 2 |

No case made a second resource, and the mixed-case `DBInstance` synced. The run
fails unless each case the patches closed is refused with a message naming the
field.

## Live, on real AWS

`.github/workflows/live-aws.yml` runs this matrix with the install's
policies on the sandbox account (`docs/live-runs.md`, "The mutation matrix
on real AWS"). The column is filled from the first approved run's
`summary.md`.

| Kind | Class | Change | moto, with the policies | Real AWS |
| --- | --- | --- | --- | --- |
| VPC | in-place | `tags` | applied | |
| VPC | create-only | `cidrBlocks (primary)` | not applied, reported | |
| VPC | create-only | `instanceTenancy (conditional)` | refused at admission | |
| Subnet | in-place | `mapPublicIPOnLaunch` | applied | |
| Subnet | create-only | `cidrBlock` | refused at admission | |
| Subnet | create-only | `availabilityZone` | refused at admission | |
| SecurityGroup | in-place | `ingressRules` | applied | |
| SecurityGroup | create-only | `vpcID` | refused at admission | |
| SecurityGroup | name | `name` | refused at admission | |
| RouteTable | in-place | `routes` | applied | |
| RouteTable | create-only | `vpcID` | refused at admission | |
| RouteTable | create-only | `vpcRef` | refused at admission | |
| NATGateway | in-place | `tags` | applied | |
| NATGateway | create-only | `subnetID` | refused at admission | |
| HostedZone | in-place | `hostedZoneConfig.comment` | silent false success | |
| HostedZone | name | `name` | refused at admission | |
| RecordSet | in-place | `ttl` | applied | |
| RecordSet | create-only | `hostedZoneID` | refused at admission | |
| RecordSet | name | `name` | refused at admission | |
| Role | in-place | `description` | applied | |
| Role | create-only | `path` | refused at admission | |
| Role | name | `name` | refused at admission | |
| Policy | in-place | `policyDocument` | applied | |
| Policy | create-only | `description` | refused at admission | |
| Policy | name | `name` | refused at admission | |
| Key | in-place | `description` | refused at admission | |
| Key | create-only | `keySpec (AWS: fixed; not in CloudFormation's list)` | refused at admission | |
| Bucket | in-place | `tagging` | not measurable on moto | |
| Bucket | name | `name` | refused at admission | |
| DBInstance | in-place | `allocatedStorage` | applied | |
| DBInstance | create-only | `storageEncrypted` | refused at admission | |
| DBInstance | name | `dbInstanceIdentifier` | refused at admission | |
| DBSubnetGroup | in-place | `description` | not measurable on moto | |
| DBSubnetGroup | name | `name` | refused at admission | |
| Cluster | in-place | `logging` | applied (object never Ready on moto) || not run (`plan.md` question 32) |
| Cluster | create-only | `roleARN` | refused at admission | |
| Cluster | name | `name` | refused at admission | |

## What the patches are

The patches themselves install nothing: ACK's controllers run from upstream's
images, and their CRDs from ACK's charts.

* `patches/<service>-controller/0001-immutable-create-only-fields.patch`,
  generated by `hack/ack-immutable.sh` from CloudFormation's
  `createOnlyProperties`: `generator.yaml` and the CRD rule it emits. Every
  field, its mapping and every exclusion:
  [`immutable-create-only.md`](immutable-create-only.md). The API server can
  now refuse an edit it accepted before. A field the controller really does
  change in place is excluded.
* RDS names AWS compares without regard to case have the CRD rule
  `self.lowerAscii() == oldSelf.lowerAscii()`. With the plain rule, an
  instance written as `Matrix-Mixed-Case` never synced: the controller writes
  AWS's lower-cased value back into the spec, and the rule refused it. The
  same rule lets the manifest, with its own spelling, be applied again. The
  generator cannot emit this rule, so these are in the CRDs only.
* `patches/ec2-controller/0002-refuse-unapplied-changes.patch`: the
  hand-written updates of `Subnet`, `SecurityGroup`, `RouteTable`, `VPC` and
  `NATGateway` returned the desired object as what AWS holds. They now end with
  a terminal error on a changed field they have no call for. It also covers a
  changed reference (`vpcRef`), which a rule on `vpcID` cannot see.

## False successes by hook

| Case | Where (at the pin) | Patched |
| --- | --- | --- |
| `Subnet`, `SecurityGroup`, `RouteTable`, `NATGateway`, `VPC.instanceTenancy` | ec2-controller `9303654c`, `pkg/resource/{subnet/hooks.go:29, security_group/hooks.go:880, route_table/hooks.go:130, nat_gateway/hooks.go:43, vpc/hooks.go:328}` | yes, 0002 |
| `Role.path` | iam-controller `91ed7f35`, `pkg/resource/role/sdk.go:396` (`sdkUpdate`) | refused at admission (0001) |
| `Policy.description` | iam-controller `91ed7f35`, `pkg/resource/policy/hooks.go:40` | refused at admission (0001) |
| `HostedZone.hostedZoneConfig.comment` | route53-controller v1.8.0 (`3ca023e1`), `pkg/resource/hosted_zone/hook.go:46`: no `UpdateHostedZoneComment` call | no: route53-controller is not pinned here; listed for upstream |

## The Cloud Control comparison

Could the Cloud Control kinds (`docs/cloudcontrol.md`) take these types over
instead? `tests/immutable/cloudcontrol.sh` serves `VPC`, `Subnet`,
`SecurityGroup`, `RouteTable` and `NatGateway` as Cloud Control kinds in a
throwaway copy of this repository and changes them through the real manager.

| Kind | Class | Change | Admission | Object after | Cloud after | Outcome |
| --- | --- | --- | --- | --- | --- | --- |
| VPC | in-place | `EnableDnsSupport` | accepted | Ready=True, ResourceSynced=True | `true` → `false` (1 UpdateResource) | applied by the fake |
| VPC | create-only | `CidrBlock` | refused: spec.cidrBlock: Invalid value: "10.1.0.0/16": cidrBlock is create-only (CloudFormation createOnlyProperties): it cannot change after the resource is made | Ready=True, ResourceSynced=True | `"10.0.0.0/16"` → `"10.0.0.0/16"` (0 UpdateResource) | refused at admission |
| VPC | conditional | `InstanceTenancy` | accepted | Ready=True, ResourceSynced=True | `"default"` → `"dedicated"` (1 UpdateResource) | applied by the fake |
| Subnet | in-place | `MapPublicIpOnLaunch` | accepted | Ready=True, ResourceSynced=True | `false` → `true` (1 UpdateResource) | applied by the fake |
| Subnet | create-only | `CidrBlock` | refused: spec.cidrBlock: Invalid value: "10.0.2.0/24": cidrBlock is create-only (CloudFormation createOnlyProperties): it cannot change after the resource is made | Ready=True, ResourceSynced=True | `"10.0.1.0/24"` → `"10.0.1.0/24"` (0 UpdateResource) | refused at admission |
| SecurityGroup | in-place | `SecurityGroupIngress` | accepted | Ready=True, ResourceSynced=True | `null` → `[{"CidrIp":"10.0.0.0/8","FromPort":443,"IpProtocol":"tcp","ToPort":443}]` (1 UpdateResource) | applied by the fake |
| SecurityGroup | create-only | `GroupDescription` | refused: spec.groupDescription: Invalid value: "b": groupDescription is create-only (CloudFormation createOnlyProperties): it cannot change after the resource is made | Ready=True, ResourceSynced=True | `"a"` → `"a"` (0 UpdateResource) | refused at admission |
| SecurityGroup | name | `GroupName` | refused: spec.groupName: Invalid value: "new": groupName is create-only (CloudFormation createOnlyProperties): it cannot change after the resource is made | Ready=True, ResourceSynced=True | `"old"` → `"old"` (0 UpdateResource) | refused at admission |
| RouteTable | create-only | `VpcId` | refused: spec.vpcId: Invalid value: "vpc-b": vpcId is create-only (CloudFormation createOnlyProperties): it cannot change after the resource is made | Ready=True, ResourceSynced=True | `"vpc-a"` → `"vpc-a"` (0 UpdateResource) | refused at admission |
| NatGateway | create-only | `SubnetId` | refused: spec.subnetId: Invalid value: "subnet-b": subnetId is create-only (CloudFormation createOnlyProperties): it cannot change after the resource is made | Ready=True, ResourceSynced=True | `"subnet-a"` → `"subnet-a"` (0 UpdateResource) | refused at admission |

| Case | Object after | Cloud after |
| --- | --- | --- |
| create-only value differs in AWS | Ready=False, ResourceSynced=False, Terminal: CidrBlock is create-only (CloudFormation createOnlyProperties) and differs from AWS (desired 10.0.1.0/24, AWS 10.9.9.0/24): it cannot be updated; delete and re-create the object to change it | `CidrBlock` = `"10.9.9.0/24"` (0 UpdateResource) |
| in-place value changed in AWS | Ready=True, ResourceSynced=True | `MapPublicIpOnLaunch` = `false` (1 UpdateResource) |
| AWS answers SUCCESS and ignores the change | Ready=Unknown, ResourceSynced=Unknown | `MapPublicIpOnLaunch` = `false` (4 UpdateResource in 30s) |

* **Create-only changes are refused at admission**, from the schema's
  `createOnlyProperties`, with no per-type code.
* **The reconciler compares the spec with a fresh `GetResource`** and reports
  `Terminal` for a create-only value that differs. That also covers what a CRD
  rule cannot see. It does not write the values it read back into the object,
  so the object never shows what AWS holds for a writable field.
* **One silent false success was ours, and is fixed here.** A top-level
  property with a write-only value anywhere inside it was taken whole from the
  object, so a changed `SecurityGroupIngress` rule was never sent. 38 of the
  1,366 served types have such a property (45 properties). The object's value
  now stands only while AWS shows everything else it asks for.
* **It still trusts the handler.** Where `UpdateResource` answers success and
  changes nothing, the object does not reach `Terminal`: it is sent again on
  every resync and never says why.
* **Conditional create-only values are sent** (`InstanceTenancy`), and the
  real handler decides.

So Cloud Control kinds avoid ACK's two causes by construction, on the
operator's side. Whether they avoid false successes on real AWS depends on each
type's handler, which only a live run shows. Taking these types over would also
mean a second kind for what ACK serves, references between them, and migrating
objects (`docs/plan.md` section 9, question 30).

## The fakes, and where they agree

The matrix runs on moto and on AWS Emulator (`FAKE_AWS=moto`,
`FAKE_AWS=aws-emulator`; the default, `auto`, is the emulator for every
service). 33 of the 37 cases agree on both, and the four that do not are gaps
of moto (`Bucket.tagging`, `DBSubnetGroup.description`, the EKS `Cluster`
cases that never reach Ready there): [`fake-cloud-agreement.md`](fake-cloud-agreement.md).
Outcomes below that say "on moto" were measured on moto only.

## What the fakes cannot show

* **Cloud Control column:** the schema fake keeps the model it is sent. It does
  not model EC2: no validation, defaults, replacement, partial success or
  eventual consistency, and "applied by the fake" means only that the request
  was made. No real handler's answer to a create-only, conditional or ignored
  change was seen.
* moto applies an RDS engine change the real API refuses (BND-500).
* moto's `ModifyDBSubnetGroup` removes the group (`moto/rds/models.py`), so the
  `DBSubnetGroup.description` row says nothing about ACK.
* The s3 controller never reaches Ready on a moto bucket, so `Bucket` tagging
  is untested; the EKS `Cluster` objects never reach Ready either, though
  their changes still show in moto.
* How AWS refuses a change, and therefore whether ACK says `Terminal` or
  retries, is moto's answer here, not AWS's.

## Every writable field

From CloudFormation's schemas, for the spec fields of each kind (references
left out). "In place" is every writable field the schema lists as neither
create-only nor conditionally create-only; it says nothing about whether ACK's
update code sends it (`HostedZone.hostedZoneConfig` above). The lists for every
pinned kind are in [`immutable-create-only.md`](immutable-create-only.md).

| Kind | CloudFormation type | Create-only | Conditional | In place |
| --- | --- | --- | --- | --- |
| VPC | `AWS::EC2::VPC` | `ipv4IPAMPoolID`, `ipv4NetmaskLength` | `instanceTenancy` | `amazonProvidedIPv6CIDRBlock`, `cidrBlocks`, `disallowSecurityGroupDefaultRules`, `enableDNSHostnames`, `enableDNSSupport`, `enableNetworkAddressUsageMetrics`, `ipv6CIDRBlock`, `ipv6CIDRBlockNetworkBorderGroup`, `ipv6IPAMPoolID`, `ipv6NetmaskLength`, `ipv6Pool`, `tags` |
| Subnet | `AWS::EC2::Subnet` | `availabilityZone`, `availabilityZoneID`, `cidrBlock`, `ipv6Native`, `outpostARN`, `vpcID` | `ipv6CIDRBlock` | `assignIPv6AddressOnCreation`, `customerOwnedIPv4Pool`, `enableDNS64`, `enableResourceNameDNSAAAARecord`, `enableResourceNameDNSARecord`, `hostnameType`, `mapPublicIPOnLaunch`, `routeTables`, `tags` |
| SecurityGroup | `AWS::EC2::SecurityGroup` | `description`, `name`, `vpcID` | - | `egressRules`, `ingressRules`, `tags` |
| RouteTable | `AWS::EC2::RouteTable` | `vpcID` | - | `routes`, `tags` |
| NATGateway | `AWS::EC2::NatGateway` | `allocationID`, `availabilityMode`, `connectivityType`, `subnetID`, `vpcID` | - | `availabilityZoneAddresses`, `tags` |
| HostedZone | `AWS::Route53::HostedZone` | `delegationSetID`, `name` | - | `hostedZoneConfig`, `tags`, `vpc`, `vpcs` |
| RecordSet | `AWS::Route53::RecordSet` | `hostedZoneID` | - | `aliasTarget`, `cidrRoutingConfig`, `failover`, `geoLocation`, `healthCheckID`, `multiValueAnswer`, `name`, `recordType`, `region`, `resourceRecords`, `setIdentifier`, `ttl`, `weight` |
| Role | `AWS::IAM::Role` | `name`, `path` | - | `assumeRolePolicyDocument`, `description`, `inlinePolicies`, `maxSessionDuration`, `permissionsBoundary`, `policies`, `tags` |
| Policy | `AWS::IAM::ManagedPolicy` | `description`, `name`, `path` | - | `policyDocument`, `tags` |
| Key | `AWS::KMS::Key` | - | - | `bypassPolicyLockoutSafetyCheck`, `customKeyStoreID`, `description`, `enableKeyRotation`, `keySpec`, `keyUsage`, `multiRegion`, `origin`, `policy`, `tags` |
| Bucket | `AWS::S3::Bucket` | `name`, `namespace` | - | `abac`, `accelerate`, `acl`, `analytics`, `cors`, `createBucketConfiguration`, `encryption`, `grantFullControl`, `grantRead`, `grantReadACP`, `grantWrite`, `grantWriteACP`, `intelligentTiering`, `inventory`, `lifecycle`, `logging`, `metrics`, `notification`, `objectLockConfiguration`, `objectLockEnabledForBucket`, `objectOwnership`, `ownershipControls`, `policy`, `publicAccessBlock`, `replication`, `requestPayment`, `tagging`, `versioning`, `website` |
| DBInstance | `AWS::RDS::DBInstance` | `backupTarget`, `characterSetName`, `customIAMInstanceProfile`, `dbClusterIdentifier`, `dbInstanceIdentifier`, `dbName`, `dbSubnetGroupName`, `kmsKeyID`, `masterUsername`, `ncharCharacterSetName`, `sourceRegion`, `storageEncrypted`, `timezone` | `autoMinorVersionUpgrade`, `availabilityZone`, `backupRetentionPeriod`, `dbClusterSnapshotIdentifier`, `dbParameterGroupName`, `dbSnapshotIdentifier`, `engine`, `multiAZ`, `performanceInsightsKMSKeyID`, `preferredMaintenanceWindow`, `sourceDBInstanceIdentifier` | `allocatedStorage`, `caCertificateIdentifier`, `copyTagsToSnapshot`, `databaseInsightsMode`, `dbInstanceClass`, `deletionProtection`, `destinationRegion`, `domain`, `domainIAMRoleName`, `enableCloudwatchLogsExports`, `enableCustomerOwnedIP`, `enableIAMDatabaseAuthentication`, `engineVersion`, `iops`, `licenseModel`, `manageMasterUserPassword`, `masterUserPassword`, `masterUserSecretKMSKeyID`, `maxAllocatedStorage`, `monitoringInterval`, `monitoringRoleARN`, `networkType`, `optionGroupName`, `performanceInsightsEnabled`, `performanceInsightsRetentionPeriod`, `port`, `preSignedURL`, `preferredBackupWindow`, `processorFeatures`, `promotionTier`, `publiclyAccessible`, `replicaMode`, `storageThroughput`, `storageType`, `tags`, `tdeCredentialARN`, `tdeCredentialPassword`, `useDefaultProcessorFeatures`, `vpcSecurityGroupIDs` |
| DBSubnetGroup | `AWS::RDS::DBSubnetGroup` | `name` | - | `description`, `subnetIDs`, `tags` |
| Cluster | `AWS::EKS::Cluster` | `bootstrapSelfManagedAddons`, `encryptionConfig`, `name`, `outpostConfig`, `roleARN`, `kubernetesNetworkConfig.ipFamily (nested)`, `kubernetesNetworkConfig.serviceIpv4Cidr (nested)`, `accessConfig.bootstrapClusterCreatorAdminPermissions (nested)` | - | `accessConfig`, `clientRequestToken`, `computeConfig`, `controlPlaneScalingConfig`, `deletionProtection`, `kubeAPIServerConfig`, `kubeControllerManagerConfig`, `kubeSchedulerConfig`, `kubernetesNetworkConfig`, `logging`, `remoteNetworkConfig`, `resourcesVPCConfig`, `storageConfig`, `tags`, `upgradePolicy`, `version`, `zonalShiftConfig` |

`KMS Key`: CloudFormation lists nothing as create-only, though AWS fixes
`keySpec`, `keyUsage`, `origin` and `multiRegion` at creation; ACK marks them
upstream. ACK also marks `description` immutable, which AWS can change.

## Released ACK

| Kind | Class | Change | Admission | Object after | Cloud before → after | Outcome | After revert |
| --- | --- | --- | --- | --- | --- | --- | --- |
| VPC | in-place | `tags` | accepted | Ready=True, Synced=True | `"a"` → `"b"` | applied | Ready=True, Synced=True, cloud `"a"` |
| VPC | create-only | `cidrBlocks (primary)` | accepted | Ready=False, Synced=Unknown, Recoverable: api error OperationNotPermitted: The vpc CIDR block with association ID vpc-cidr-assoc-4a8d02bd8c1d74fbd may n | `"10.63.0.0/16"` → `"10.63.0.0/16"` | not applied, reported | Ready=True, Synced=True, cloud `"10.63.0.0/16"` |
| VPC | create-only | `instanceTenancy (conditional)` | accepted | Ready=True, Synced=True | `"default"` → `"default"` | **silent false success** | Ready=True, Synced=True, cloud `"default"` |
| Subnet | in-place | `mapPublicIPOnLaunch` | accepted | Ready=True, Synced=True | `false` → `true` | applied | Ready=True, Synced=True, cloud `false` |
| Subnet | create-only | `cidrBlock` | accepted | Ready=True, Synced=True | `"10.60.11.0/24"` → `"10.60.11.0/24"` | **silent false success** | Ready=True, Synced=True, cloud `"10.60.11.0/24"` |
| SecurityGroup | in-place | `ingressRules` | accepted | Ready=True, Synced=True | `[443]` → `[8443]` | applied | Ready=True, Synced=True, cloud `[443]` |
| SecurityGroup | create-only | `vpcID` | accepted | Ready=True, Synced=True | `"vpc-56a6377eefffabb78"` → `"vpc-56a6377eefffabb78"` | **silent false success** | Ready=True, Synced=True, cloud `"vpc-56a6377eefffabb78"` |
| SecurityGroup | name | `name` | accepted | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | **silent false success** | Ready=True, Synced=True, cloud `{"new": false, "old": true}` |
| RouteTable | in-place | `routes` | accepted | Ready=True, Synced=True | `false` → `true` | applied | Ready=True, Synced=True, cloud `false` |
| RouteTable | create-only | `vpcID` | accepted | Ready=True, Synced=True | `"vpc-56a6377eefffabb78"` → `"vpc-56a6377eefffabb78"` | **silent false success** | Ready=True, Synced=True, cloud `"vpc-56a6377eefffabb78"` |
| RouteTable | create-only | `vpcRef` | accepted | Ready=True, Synced=True | `"vpc-56a6377eefffabb78"` → `"vpc-56a6377eefffabb78"` | **silent false success** | Ready=True, Synced=True, cloud `"vpc-56a6377eefffabb78"` |
| NATGateway | in-place | `tags` | accepted | Ready=True, Synced=True | `"a"` → `"b"` | applied | Ready=True, Synced=True, cloud `"a"` |
| NATGateway | create-only | `subnetID` | accepted | Ready=True, Synced=True | `"subnet-8fe9b07de63c39312"` → `"subnet-8fe9b07de63c39312"` | **silent false success** | Ready=True, Synced=True, cloud `"subnet-8fe9b07de63c39312"` |
| HostedZone | in-place | `hostedZoneConfig.comment` | accepted | Ready=True, Synced=True | `"a"` → `"a"` | **silent false success** | Ready=True, Synced=True, cloud `"a"` |
| HostedZone | name | `name` | refused: spec.name: Invalid value: "new.matrix.test": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| RecordSet | in-place | `ttl` | accepted | Ready=True, Synced=True | `300` → `600` | applied | Ready=True, Synced=True, cloud `300` |
| RecordSet | create-only | `hostedZoneID` | refused: spec.hostedZoneID: Invalid value: "FNLVE5G8YIBYIUM3J8WURI": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| RecordSet | name | `name` | refused: spec.name: Invalid value: "newrec": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| Role | in-place | `description` | accepted | Ready=True, Synced=True | `"a"` → `"b"` | applied | Ready=True, Synced=True, cloud `"a"` |
| Role | create-only | `path` | accepted | Ready=True, Synced=True | `"/a/"` → `"/a/"` | **silent false success** | Ready=True, Synced=True, cloud `"/a/"` |
| Role | name | `name` | refused: spec.name: Invalid value: "role-name-new": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| Policy | in-place | `policyDocument` | accepted | Ready=True, Synced=True | `"s3:GetObject"` → `"s3:PutObject"` | applied | Ready=True, Synced=True, cloud `"s3:GetObject"` |
| Policy | create-only | `description` | accepted | Ready=True, Synced=True | `"a"` → `"a"` | **silent false success** | Ready=True, Synced=True, cloud `"a"` |
| Policy | name | `name` | refused: spec.name: Invalid value: "pol-name-new": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| Key | in-place | `description` | refused: spec.description: Invalid value: "b": Value is immutable once set | Ready=True, Synced=True | `"a"` → `"a"` | refused at admission | -, cloud `"a"` |
| Key | create-only | `keySpec (AWS: fixed; not in CloudFormation's list)` | refused: spec.keySpec: Invalid value: "RSA_2048": Value is immutable once set | Ready=True, Synced=True | `"SYMMETRIC_DEFAULT"` → `"SYMMETRIC_DEFAULT"` | refused at admission | -, cloud `"SYMMETRIC_DEFAULT"` |
| Bucket | in-place | `tagging` | accepted | Ready=False, Synced=False, Recoverable: Reconciling to sync additional fields | `"error: ClientError"` → `"error: ClientError"` | not tested on moto | Ready=False, Synced=False, Recoverable: Reconciling to sync additional fields, cloud `"error: ClientError"` |
| Bucket | name | `name` | refused: spec.name: Invalid value: "matrix-bkt-new": Value is immutable once set | Ready=False, Synced=False, Recoverable: Reconciling to sync additional fields | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| DBInstance | in-place | `allocatedStorage` | accepted | Ready=True, Synced=True | `20` → `30` | applied | Ready=True, Synced=True, cloud `20` |
| DBInstance | create-only | `storageEncrypted` | accepted | Ready=False, Synced=False | `false` → `false` | not applied, reported | Ready=True, Synced=True, cloud `false` |
| DBInstance | name | `dbInstanceIdentifier` | accepted | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": true, "old": true}` | **new resource made, old one left behind, Ready** | Ready=True, Synced=True, cloud `{"new": true, "old": true}` |
| DBSubnetGroup | in-place | `description` | accepted | Ready=True, Synced=True | `"a"` → `"error: DBSubnetGroupNotFoundFault"` | untrusted: moto loses the subnet group on modify | Ready=True, Synced=True, cloud `"a"` |
| DBSubnetGroup | name | `name` | accepted | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": true, "old": true}` | **new resource made, old one left behind, Ready** | Ready=True, Synced=True, cloud `{"new": true, "old": true}` |
| Cluster | in-place | `logging` | accepted | Ready=False, Synced=False | `false` → `true` | applied (object never Ready on moto) | Ready=False, Synced=False, cloud `false` |
| Cluster | create-only | `roleARN` | accepted | Ready=False, Synced=False | `"arn:aws:iam::123456789012:role/matrix-eks-a"` → `"arn:aws:iam::123456789012:role/matrix-eks-a"` | not applied, reported (object never Ready on moto) | Ready=False, Synced=False, cloud `"arn:aws:iam::123456789012:role/matrix-eks-a"` |
| Cluster | name | `name` | refused: spec.name: Invalid value: "eks-name-new": Value is immutable once set | Ready=False, Synced=False | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |

## With `patches/`

| Kind | Class | Change | Admission | Object after | Cloud before → after | Outcome | After revert |
| --- | --- | --- | --- | --- | --- | --- | --- |
| VPC | in-place | `tags` | accepted | Ready=True, Synced=True | `"a"` → `"b"` | applied | Ready=True, Synced=True, cloud `"a"` |
| VPC | create-only | `cidrBlocks (primary)` | accepted | Ready=False, Synced=Unknown, Recoverable: api error OperationNotPermitted: The vpc CIDR block with association ID vpc-cidr-assoc-155c5c2bf03d76869 may n | `"10.63.0.0/16"` → `"10.63.0.0/16"` | not applied, reported | Ready=True, Synced=True, cloud `"10.63.0.0/16"` |
| VPC | create-only | `instanceTenancy (conditional)` | accepted | Ready=False, Synced=False, Terminal: Spec.InstanceTenancy cannot be changed after the resource is created | `"default"` → `"default"` | not applied, reported | Ready=True, Synced=True, cloud `"default"` |
| Subnet | in-place | `mapPublicIPOnLaunch` | accepted | Ready=True, Synced=True | `false` → `true` | applied | Ready=True, Synced=True, cloud `false` |
| Subnet | create-only | `cidrBlock` | refused: spec.cidrBlock: Invalid value: "10.60.12.0/24": Value is immutable once set | Ready=True, Synced=True | `"10.60.11.0/24"` → `"10.60.11.0/24"` | refused at admission | -, cloud `"10.60.11.0/24"` |
| SecurityGroup | in-place | `ingressRules` | accepted | Ready=True, Synced=True | `[443]` → `[8443]` | applied | Ready=True, Synced=True, cloud `[443]` |
| SecurityGroup | create-only | `vpcID` | refused: spec.vpcID: Invalid value: "vpc-bc8943d497a823725": Value is immutable once set | Ready=True, Synced=True | `"vpc-87351182052ae1d9b"` → `"vpc-87351182052ae1d9b"` | refused at admission | -, cloud `"vpc-87351182052ae1d9b"` |
| SecurityGroup | name | `name` | refused: spec.name: Invalid value: "sg-name-new": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| RouteTable | in-place | `routes` | accepted | Ready=True, Synced=True | `false` → `true` | applied | Ready=True, Synced=True, cloud `false` |
| RouteTable | create-only | `vpcID` | refused: spec.vpcID: Invalid value: "vpc-bc8943d497a823725": Value is immutable once set | Ready=True, Synced=True | `"vpc-87351182052ae1d9b"` → `"vpc-87351182052ae1d9b"` | refused at admission | -, cloud `"vpc-87351182052ae1d9b"` |
| RouteTable | create-only | `vpcRef` | accepted | Ready=False, Synced=False, Terminal: Spec.VPCID cannot be changed after the resource is created | `"vpc-87351182052ae1d9b"` → `"vpc-87351182052ae1d9b"` | not applied, reported | Ready=True, Synced=True, cloud `"vpc-87351182052ae1d9b"` |
| NATGateway | in-place | `tags` | accepted | Ready=True, Synced=True | `"a"` → `"b"` | applied | Ready=True, Synced=True, cloud `"a"` |
| NATGateway | create-only | `subnetID` | refused: spec.subnetID: Invalid value: "subnet-f8392b47259e5a11c": Value is immutable once set | Ready=True, Synced=True | `"subnet-97ab46d3f608245c3"` → `"subnet-97ab46d3f608245c3"` | refused at admission | -, cloud `"subnet-97ab46d3f608245c3"` |
| HostedZone | in-place | `hostedZoneConfig.comment` | accepted | Ready=True, Synced=True | `"a"` → `"a"` | **silent false success** | Ready=True, Synced=True, cloud `"a"` |
| HostedZone | name | `name` | refused: spec.name: Invalid value: "new.matrix.test": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| RecordSet | in-place | `ttl` | accepted | Ready=True, Synced=True | `300` → `600` | applied | Ready=True, Synced=True, cloud `300` |
| RecordSet | create-only | `hostedZoneID` | refused: spec.hostedZoneID: Invalid value: "GTZY254R2Z6M7BI4AZ0EDS": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| RecordSet | name | `name` | refused: spec.name: Invalid value: "newrec": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| Role | in-place | `description` | accepted | Ready=True, Synced=True | `"a"` → `"b"` | applied | Ready=True, Synced=True, cloud `"a"` |
| Role | create-only | `path` | refused: spec.path: Invalid value: "/b/": Value is immutable once set | Ready=True, Synced=True | `"/a/"` → `"/a/"` | refused at admission | -, cloud `"/a/"` |
| Role | name | `name` | refused: spec.name: Invalid value: "role-name-new": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| Policy | in-place | `policyDocument` | accepted | Ready=True, Synced=True | `"s3:GetObject"` → `"s3:PutObject"` | applied | Ready=True, Synced=True, cloud `"s3:GetObject"` |
| Policy | create-only | `description` | refused: spec.description: Invalid value: "b": Value is immutable once set | Ready=True, Synced=True | `"a"` → `"a"` | refused at admission | -, cloud `"a"` |
| Policy | name | `name` | refused: spec.name: Invalid value: "pol-name-new": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| Key | in-place | `description` | refused: spec.description: Invalid value: "b": Value is immutable once set | Ready=True, Synced=True | `"a"` → `"a"` | refused at admission | -, cloud `"a"` |
| Key | create-only | `keySpec (AWS: fixed; not in CloudFormation's list)` | refused: spec.keySpec: Invalid value: "RSA_2048": Value is immutable once set | Ready=True, Synced=True | `"SYMMETRIC_DEFAULT"` → `"SYMMETRIC_DEFAULT"` | refused at admission | -, cloud `"SYMMETRIC_DEFAULT"` |
| Bucket | in-place | `tagging` | accepted | Ready=False, Synced=False, Recoverable: Reconciling to sync additional fields | `"error: ClientError"` → `"error: ClientError"` | not tested on moto | Ready=False, Synced=False, Recoverable: Reconciling to sync additional fields, cloud `"error: ClientError"` |
| Bucket | name | `name` | refused: spec.name: Invalid value: "matrix-bkt-new": Value is immutable once set | Ready=False, Synced=False, Recoverable: Reconciling to sync additional fields | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| DBInstance | in-place | `allocatedStorage` | accepted | Ready=True, Synced=True | `20` → `30` | applied | Ready=True, Synced=True, cloud `20` |
| DBInstance | create-only | `storageEncrypted` | refused: spec.storageEncrypted: Invalid value: true: Value is immutable once set | Ready=True, Synced=True | `false` → `false` | refused at admission | -, cloud `false` |
| DBInstance | name | `dbInstanceIdentifier` | refused: spec.dbInstanceIdentifier: Invalid value: "db-name-new": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| DBSubnetGroup | in-place | `description` | accepted | Ready=True, Synced=True | `"a"` → `"error: DBSubnetGroupNotFoundFault"` | untrusted: moto loses the subnet group on modify | Ready=True, Synced=True, cloud `"a"` |
| DBSubnetGroup | name | `name` | refused: spec.name: Invalid value: "dbsg-new": Value is immutable once set | Ready=True, Synced=True | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |
| Cluster | in-place | `logging` | accepted | Ready=False, Synced=False | `false` → `true` | applied (object never Ready on moto) | Ready=False, Synced=False, cloud `false` |
| Cluster | create-only | `roleARN` | refused: spec.roleARN: Invalid value: "arn:aws:iam::123456789012:role/matrix-eks-b": Value is immutable once set | Ready=False, Synced=False | `"arn:aws:iam::123456789012:role/matrix-eks-a"` → `"arn:aws:iam::123456789012:role/matrix-eks-a"` | refused at admission | -, cloud `"arn:aws:iam::123456789012:role/matrix-eks-a"` |
| Cluster | name | `name` | refused: spec.name: Invalid value: "eks-name-new": Value is immutable once set | Ready=False, Synced=False | `{"new": false, "old": true}` → `{"new": false, "old": true}` | refused at admission | -, cloud `{"new": false, "old": true}` |

With the patched CRDs, the mixed-case RDS identifier synced and held
`matrix-mixed-case`.
