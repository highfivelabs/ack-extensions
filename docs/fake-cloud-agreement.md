# Fake cloud agreement: AWS Emulator and moto

Written 2026-12-15 (HFL-1318). AWS Emulator is the first fake of the
kind-based runs, moto the fallback per service
([`aws-emulator.md`](aws-emulator.md), "On kind and in Docker"). This page
says, per kind, where the two fakes give the same answer and where they do
not, and which kinds neither fake can show. **Live runs stay the authority**
([`live-runs.md`](live-runs.md)): both fakes are tests of our side of the
conversation, and neither evaluates IAM or resource policies.

Measured with AWS Emulator **1.0.338** (the pin of `hack/aws-emulator.sh`),
moto 5.2.5, ACK's released controllers at the pins in `upstream.yaml`, kind
v1.37.0. The same runs on release 1.0.1245 (2026-12-15) are noted where they
differ. Reproduce: `task fake-aws:agreement` (the matrix on both, then the
table), `FAKE_AWS=moto|aws-emulator task immutable:run`, and
`.github/workflows/live-aws.yml` with `dry_run` (one job per fake).

## Summary

| Run | What | moto | AWS Emulator 1.0.338 | Agree |
| --- | --- | --- | --- | --- |
| `tests/immutable/matrix.sh`, released CRDs | 37 cases, 14 kinds | 37 run | 37 run | **33 of 37** (1.0.1245: 33 of 37, the same four) |
| `live-aws.yml` dry run (create-only admission policies installed) | 36 cases | 36 run | 36 run | **34 of 36** |
| `tests/immutable/run.sh` (what ACK's own controllers do when an immutable field changes) | 45 checks | 45 ok, 0 mismatch | 45 ok, 0 mismatch | **45 of 45**, the same lines |
| `tests/e2e`, the ACK-generated kinds | every test | all pass | all but the 19 below, and 3 that run on moto only | **19 differ**, each an operation the emulator lacks |
| `cloudcontrol/test/e2e`, the 13 Cloud Control kinds with a moto backend | 13 tests | 13 pass | 0 pass | **0 of 13** (its Cloud Control keeps types in its own store, `aws-emulator.md`) |

The first three rows were run for this page. The last two are from
[`aws-emulator.md`](aws-emulator.md); the ACK-kind row is the list in
`tests/e2e/aws-emulator-expected-failures.yaml`, which CI checks on every run.

## The mutation matrix, case by case

Each case changes one field of one kind on kind and records the admission
answer, what the object says, the value the fake holds and what happens
after a revert (`mutation-matrix.md`). "Agree" compares the admission answer
and the outcome.

**Released CRDs, no admission policies** (`FAKE_AWS=moto` and
`FAKE_AWS=aws-emulator`, `tests/immutable/matrix.sh`):

| Kind | Class | Change | moto: admission, outcome | AWS Emulator: admission, outcome | Agree |
| --- | --- | --- | --- | --- | --- |
| VPC | in-place | `tags` | accepted, applied | accepted, applied | yes |
| VPC | create-only | `cidrBlocks (primary)` | accepted, not applied, reported | accepted, not applied, reported | yes |
| VPC | create-only | `instanceTenancy (conditional)` | accepted, **silent false success** | accepted, **silent false success** | yes |
| Subnet | in-place | `mapPublicIPOnLaunch` | accepted, applied | accepted, applied | yes |
| Subnet | create-only | `cidrBlock` | accepted, **silent false success** | accepted, **silent false success** | yes |
| Subnet | create-only | `availabilityZone` | accepted, **silent false success** | accepted, **silent false success** | yes |
| SecurityGroup | in-place | `ingressRules` | accepted, applied | accepted, applied | yes |
| SecurityGroup | create-only | `vpcID` | accepted, **silent false success** | accepted, **silent false success** | yes |
| SecurityGroup | name | `name` | accepted, **silent false success** | accepted, **silent false success** | yes |
| RouteTable | in-place | `routes` | accepted, applied | accepted, applied | yes |
| RouteTable | create-only | `vpcID` | accepted, **silent false success** | accepted, **silent false success** | yes |
| RouteTable | create-only | `vpcRef` | accepted, **silent false success** | accepted, **silent false success** | yes |
| NATGateway | in-place | `tags` | accepted, applied | accepted, applied | yes |
| NATGateway | create-only | `subnetID` | accepted, **silent false success** | accepted, **silent false success** | yes |
| HostedZone | in-place | `hostedZoneConfig.comment` | accepted, **silent false success** | accepted, **silent false success** | yes |
| HostedZone | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| RecordSet | in-place | `ttl` | accepted, applied | accepted, applied | yes |
| RecordSet | create-only | `hostedZoneID` | refused, refused at admission | refused, refused at admission | yes |
| RecordSet | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| Role | in-place | `description` | accepted, applied | accepted, applied | yes |
| Role | create-only | `path` | accepted, **silent false success** | accepted, **silent false success** | yes |
| Role | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| Policy | in-place | `policyDocument` | accepted, applied | accepted, applied | yes |
| Policy | create-only | `description` | accepted, **silent false success** | accepted, **silent false success** | yes |
| Policy | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| Key | in-place | `description` | refused, refused at admission | refused, refused at admission | yes |
| Key | create-only | `keySpec (AWS: fixed; not in CloudFormation's list)` | refused, refused at admission | refused, refused at admission | yes |
| Bucket | in-place | `tagging` | accepted, not tested on moto | accepted, applied | **no** |
| Bucket | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| DBInstance | in-place | `allocatedStorage` | accepted, applied | accepted, applied | yes |
| DBInstance | create-only | `storageEncrypted` | accepted, not applied, reported | accepted, not applied, reported | yes |
| DBInstance | name | `dbInstanceIdentifier` | accepted, **new resource made, old one left behind, Ready** | accepted, **new resource made, old one left behind, Ready** | yes |
| DBSubnetGroup | in-place | `description` | accepted, untrusted: moto loses the subnet group on modify | accepted, applied | **no** |
| DBSubnetGroup | name | `name` | accepted, **new resource made, old one left behind, Ready** | accepted, **new resource made, old one left behind, Ready** | yes |
| Cluster | in-place | `logging` | accepted, applied (object never Ready on moto) | accepted, applied, not Ready | **no** |
| Cluster | create-only | `roleARN` | accepted, not applied, reported (object never Ready on moto) | accepted, **silent false success** | **no** |
| Cluster | name | `name` | refused, refused at admission | refused, refused at admission | yes |

**33 of 37 agree.** The four that do not
are all gaps of moto, where the emulator, built from the services' API
models, answers as AWS does:

| Case | moto | AWS Emulator | Which is right |
| --- | --- | --- | --- |
| `Bucket.tagging` | the read fails (`ClientError`): not measurable | applied | the emulator: S3 tagging is read and written |
| `DBSubnetGroup.description` | `ModifyDBSubnetGroup` loses the group (`moto/rds/models.py`): untrusted | applied | the emulator |
| `Cluster.logging` | the EKS cluster never reaches Ready on moto | applied, the cluster not Ready while it updates | the emulator: AWS holds a cluster `UPDATING` after a change |
| `Cluster.roleARN` | not applied, reported (never Ready, so nothing to judge) | silent false success | the emulator, which lets the object reach Ready: ACK accepts the change and never sends it, and the matrix flags it as it flags the same on `Subnet`, `Role` and `VPC` |

Where the table says "silent false success" on both fakes, ACK's controller
accepts a create-only change and never applies it; that is the finding of
`mutation-matrix.md`, and both fakes show it. Cases where only the
emulator's own gaps matter:

- `VPC.cidrBlocks (primary)`: both report the change as not applied. The
  message differs (moto: `OperationNotPermitted`; the emulator:
  `DisassociateVpcCidrBlock` "scaffolded but not implemented"). The outcome
  is the same, the reason is not AWS's either way.
- `DBInstance.allocatedStorage`: applied on both; on the emulator the revert
  to 20 GiB (a decrease, which AWS refuses too) ends `Terminal`, with a
  message about gp3's size (`Invalid storage size for engine name mysql and
  storage type gp3`) rather than the decrease.

**With the install's create-only admission policies** (the dry run of
`live-aws.yml`, on a Linux runner; `hack/live/matrix.sh dry-run`):

| Kind | Class | Change | moto: admission, outcome | AWS Emulator: admission, outcome | Agree |
| --- | --- | --- | --- | --- | --- |
| VPC | in-place | `tags` | accepted, applied | accepted, applied | yes |
| VPC | create-only | `cidrBlocks (primary)` | accepted, not applied, reported | accepted, not applied, reported | yes |
| VPC | create-only | `instanceTenancy (conditional)` | refused, refused at admission | refused, refused at admission | yes |
| Subnet | in-place | `mapPublicIPOnLaunch` | accepted, applied | accepted, applied | yes |
| Subnet | create-only | `cidrBlock` | refused, refused at admission | refused, refused at admission | yes |
| Subnet | create-only | `availabilityZone` | refused, refused at admission | refused, refused at admission | yes |
| SecurityGroup | in-place | `ingressRules` | accepted, applied | accepted, applied | yes |
| SecurityGroup | create-only | `vpcID` | refused, refused at admission | refused, refused at admission | yes |
| SecurityGroup | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| RouteTable | in-place | `routes` | accepted, applied | accepted, applied | yes |
| RouteTable | create-only | `vpcID` | refused, refused at admission | refused, refused at admission | yes |
| RouteTable | create-only | `vpcRef` | refused, refused at admission | refused, refused at admission | yes |
| NATGateway | in-place | `tags` | accepted, applied | accepted, applied | yes |
| NATGateway | create-only | `subnetID` | refused, refused at admission | refused, refused at admission | yes |
| HostedZone | in-place | `hostedZoneConfig.comment` | accepted, **silent false success** | accepted, **silent false success** | yes |
| HostedZone | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| RecordSet | in-place | `ttl` | accepted, applied | accepted, applied | yes |
| RecordSet | create-only | `hostedZoneID` | refused, refused at admission | refused, refused at admission | yes |
| RecordSet | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| Role | in-place | `description` | accepted, applied | accepted, applied | yes |
| Role | create-only | `path` | refused, refused at admission | refused, refused at admission | yes |
| Role | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| Policy | in-place | `policyDocument` | accepted, applied | accepted, applied | yes |
| Policy | create-only | `description` | refused, refused at admission | refused, refused at admission | yes |
| Policy | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| Key | in-place | `description` | refused, refused at admission | refused, refused at admission | yes |
| Key | create-only | `keySpec (AWS: fixed; not in CloudFormation's list)` | refused, refused at admission | refused, refused at admission | yes |
| Bucket | in-place | `tagging` | accepted, not tested on moto | accepted, applied | **no** |
| Bucket | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| DBInstance | in-place | `allocatedStorage` | accepted, applied | accepted, applied | yes |
| DBInstance | create-only | `storageEncrypted` | refused, refused at admission | refused, refused at admission | yes |
| DBInstance | name | `dbInstanceIdentifier` | refused, refused at admission | refused, refused at admission | yes |
| DBSubnetGroup | in-place | `description` | accepted, untrusted: moto loses the subnet group on modify | accepted, applied | **no** |
| DBSubnetGroup | name | `name` | refused, refused at admission | refused, refused at admission | yes |
| Cluster | create-only | `roleARN` | refused, refused at admission | refused, refused at admission | yes |
| Cluster | name | `name` | refused, refused at admission | refused, refused at admission | yes |

**34 of 36 agree**; the two that do not are moto's
gaps again (`Bucket.tagging`, `DBSubnetGroup.description`). The admission
policies refuse the create-only changes on both, so the matrix's silent false
successes are the policies' to catch, not the fakes'. (The EKS `Cluster`
`logging` case has no row in either dry-run table, where the local runs have
one.)

## `tests/immutable/run.sh`

The cases of `immutable-fields.md` (RDS `DBInstance`, S3 `Bucket`, EC2 `VPC`,
`Subnet` and `SecurityGroup`, the region annotation, references) give the
same 45 checks on both fakes: admission, Ready after the change, the fake's
state after the change, Ready after the revert. No expectation had to be
written for one fake only.

## The ACK-kind tests (`tests/e2e`)

Every test of `tests/e2e` passes on moto. On the emulator (CI's
`task test:aws-emulator:ack`) these 19 fail at 1.0.338, each
because the emulator lacks the operation named; the list is
`tests/e2e/aws-emulator-expected-failures.yaml` and CI fails if one of them
passes. `TestSingletonsReadOnANewObject`, `TestSingletonsObserveLifted` and
`TestPinpoint` run on moto only: each starts a moto of its own. Every other test passes on
both.

| Test | What the emulator lacks |
| --- | --- |
| `TestAutoScalingGroup` | Auto Scaling CreateOrUpdateTags (501, a scaffold) |
| `TestScalingPolicy` | Auto Scaling DeletePolicy (a scaffold; the object is never deleted) |
| `TestScheduledAction` | Auto Scaling DescribeScheduledActions (501) |
| `TestResourceTag` | EC2 DescribeTags (501) |
| `TestVPNConnection` | EC2 CreateVpnConnection (a stub) |
| `TestConnection` | EventBridge CreateConnection's managed Secrets Manager secret (GetSecretValue on its SecretArn is ResourceNotFoundException) |
| `TestAccountPasswordPolicy` | IAM DeleteAccountPasswordPolicy (GetAccountPasswordPolicy still answers a policy after it) |
| `TestSSHPublicKey` | IAM UpdateSSHPublicKey (a scaffold) |
| `TestIAMVirtualMFADevice` | IAM DeleteVirtualMFADevice (a scaffold) |
| `TestReplicaKey` | KMS PutKeyPolicy on a replica key in a second Region (one Region per emulator; the policy never reads back) |
| `TestOrganizationsOrganization` | Organizations ListAWSServiceAccessForOrganization (a scaffold); EnablePolicyType and DisablePolicyType refuse valid input |
| `TestOrganizationsPolicy` | Organizations CreatePolicy (no policy made) |
| `TestOrganizationsPolicyAttachment` | Organizations CreatePolicy (no policy made) |
| `TestOrganizationsDelegatedAdministrator` | Organizations CreateAccount (a scaffold) |
| `TestOrganizationsAccountPlacement` | Organizations CreateAccount (a scaffold) |
| `TestDefaultNetworkACL` | EC2 CreateTags on a network ACL (InvalidNetworkAclID.NotFound for the default ACL DescribeNetworkAcls returned) |
| `TestEFSFileSystemAndMountTarget` | EFS FileSystem lifecycle/policy and DescribeMountTargetSecurityGroups |
| `TestElastiCacheReplicationGroupAndCacheCluster` | ElastiCache CreateReplicationGroup stays creating and DeleteReplicationGroup is missing |
| `TestKeyPair` | EC2 DeleteTags on a key pair (InvalidID for the ID the emulator itself gave it) |

## What neither fake can show

| Kind or case | Why | Where it is tested |
| --- | --- | --- |
| `kms.aws.hfl.dev` `ReplicaKey` | a replica lives in a second Region; the emulator has one Region (the replica in `eu-west-1` is never there) | moto (`TestReplicaKey`), then a live run |
| `ecr.aws.hfl.dev` `ReplicationConfiguration` | its destinations are other Regions and accounts; neither fake replicates | the configuration on both; replication on a live run |
| the five `organizations.aws.hfl.dev` kinds | several accounts: the emulator has one, which starts inside an organization, and `CreateAccount` and `CreatePolicy` are not implemented | moto, then a live run in a management account |
| `lambda.aws.hfl.dev` `Permission`, resource policies (the Secrets Manager and ECR registry policy kinds) | the policy is stored, never evaluated, and a principal of another account cannot be tried | stored on both; effect on a live run |
| `s3control.aws.hfl.dev` `PublicAccessBlock` | settings are accepted and not enforced on S3 calls (the emulator's own issues say so) | the settings round trip on both; enforcement on a live run |
| IAM kinds whose point is an effect (`RolePolicyAttachment`, permission boundaries, the create-only admission policies' IAM side) | no IAM evaluation | attachments round trip on both; the effect on a live run |
| the 13 Cloud Control kinds with a moto backend | the emulator's Cloud Control does not reach the service (0 of 13) | moto and the schema fake |

State is in memory on both: a restarted fake loses every resource, so a
test that restarts a fake tests nothing.

## Which fake answers which service

`tests/immutable/fake-aws.map` is empty: in the kind-based runs the emulator
answers every service, because it agreed with moto on every case but four, and
moto was the one at fault in those. The Go tests are unchanged: `task check`
and the Cloud Control tests stay on moto and the schema fake; the emulator
runs the ACK-kind tests beside them in CI.

Where a service's score would decide it, the release's fidelity scores
(`scores.json.gz` of each release, checks passed of checks run) for the
services behind these kinds:

| Service API | 1.0.338 | 1.0.1245 | Service API | 1.0.338 | 1.0.1245 |
| --- | ---: | ---: | --- | ---: | ---: |
| EC2 | 41% | 81% | IAM | 58% | 88% |
| RDS | 42% | 86% | KMS | 76% | 94% |
| S3 | 66% | 90% | Route 53 | 67% | 86% |
| EKS | 64% | 88% | STS | 48% | 83% |
| Auto Scaling | 29% | 94% | S3 Control | 50% | 29% |
| Lambda | 55% | 85% | CloudWatch Logs | 60% | 91% |
| EventBridge | 74% | 92% | Scheduler | 68% | 96% |
| ECR | 63% | 82% | EFS | 58% | 89% |
| ElastiCache | 49% | 86% | Secrets Manager | 68% | 95% |

Two readings. The pin is old: 1.0.1245 scores 80 to 96% where 1.0.338 scored
29 to 76%, and it agrees with moto on the same 33 of 37 matrix cases, so
moving the pin is worth doing. It is not done here, because the CI gate is
judged against the 1.0.338 expected-failures list and moving the pin means
rereading that list (`aws-emulator.md`, "In CI"). And S3 Control fell, from
50% to 29%: `PublicAccessBlock` is the one kind on it, and it stays proven on
moto and on 1.0.338.
