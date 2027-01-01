# Changelog

Changes that alter what a kind does on a live account. Newest first. The
design and the reasons are in `docs/plan.md`.

## Unreleased

- Live runs on AWS no longer start from GitHub: the `live-aws` workflow is
  gone, and a person runs `hack/live/matrix.sh` on an offload VM of the
  live-test identity. No workflow here holds an AWS credential (HFL-1961).

### Changed

- **The managers are built on ACK runtime `main`** (`UPSTREAM.md` names the
  commit). Update the CRDs with the managers: conditions gain
  `observedGeneration`.
  - **A namespace's `services.k8s.aws/endpoint-url` annotation must be an
    absolute `https://` URL.** With any other value, such as an `http://` one,
    the managers built here make no AWS call for the namespace's objects, not
    even a delete: each keeps its finalizer and reports `ACK.Recoverable` until
    the annotation is fixed or removed. A manager run with
    `--allow-unsafe-aws-endpoint-urls` still accepts `http://`. ACK calls this
    a breaking change.
  - An object whose `IAMRoleSelector` is deleted after it was reconciled with
    it reports a terminal condition. It no longer falls back to the manager's
    own role.
  - A region or account that no longer matches the object's is reported in its
    conditions, as is an adopted or read-only object AWS does not have, and a
    `FieldExport` into a namespace that is not allowed.
  - A delete that fails leaves the object's spec as it was, and status is
    written right after a create.
- **ACK's own controllers move** to applicationautoscaling v1.11.0, ecr
  v1.13.0, eventbridge v1.11.0, kms v1.9.0, lambda v1.21.0, rds v1.16.1, s3
  v1.17.0, s3control v1.11.0 and wafv2 v1.11.0. Their permissions and IAM
  recommendations are unchanged.

### Fixed

- **A change to a write-only value inside a property AWS returns is sent**
  (a password in a list of users, say; Cloud Control kinds). Until now it was
  never sent and the object read synced. **Update the CRDs with the
  managers**: the old CRDs drop the new status field, and the change is then
  still not sent.
  - The upgrade itself sends nothing. Each object records a salted digest of
    what it declares (`status.cloudControl.nestedWriteOnlyDigest`) as what
    AWS has, and says so once with an `ACK.Advisory` condition
    (`WriteOnlyValuesRecorded`). **A change made to one of these values while
    the managers are being upgraded is missed**: change it again afterwards.
  - An update that fails after it was accepted is sent again. Before, its
    write-only values were recorded as sent.
- **A change to a write-only property or Secret keeps what AWS set** in the
  other properties that hold a write-only value. They were sent with only what
  the object declares; they are now sent, where they hold a declared value AWS
  does not return, over what AWS returned.
- **An object added with create-only values is refused** on the object
  (`ACK.Terminal`), like any other change to a create-only value, and nothing
  is sent for it. Before, the update carried it for AWS to refuse.

- **`AWS::KinesisAnalyticsV2::Application`**: `checkpointInterval` and
  `minPauseBetweenCheckpoints` could not be set on an amd64 cluster. Their
  maximum, 2^63, overflowed there and the API server refused every value.
  Update the CRD.

- **A `LogGroup` is no longer taken for another whose name starts with its
  own** (`cloudwatchlogs.aws.hfl.dev`). With `app-prod` in the account, a
  `LogGroup` named `app` was reported as existing, with the other group's
  settings, and was never created.
- **A `LogGroup`'s subscription filters are compared by name.** Listing them in
  another order, or leaving `distribution` unset where AWS holds the default,
  is no longer a change.

### Added

- **Pinpoint's push kinds** (`pinpoint.aws.hfl.dev`): `App`, seven push
  channels (`GCMChannel`, `ADMChannel`, `BaiduChannel` and four for Apple),
  `EventStream` and `PushTemplate`. Credentials come from Secrets. A new
  service: enable it in an `ACKContext` as `pinpoint`.
- **Pinpoint's SMS, voice and email kinds**: `SMSChannel`, `VoiceChannel`,
  `EmailChannel`, `SMSTemplate` and `EmailTemplate`. AWS sends through these
  channels only for accounts that used them before 2025-05-20.
- **`Type`** (`cassandra.cloudcontrol.aws.hfl.dev`), **`CloudVmCluster`**
  (`odb`) and **`MailManagerIngressPoint`** (`ses`).
- **`Bot`** (`lex.cloudcontrol.aws.hfl.dev`), **`UserProfile`**
  (`datazone`), **`SourceEndpoint`** and **`DestinationEndpoint`**
  (`mediaconnect`), and **`RefreshSchedule`** (`quicksight`).
- **`Cluster`** (`emr.cloudcontrol.aws.hfl.dev`). An EMR cluster. One that
  ended, after its last step or when idle, is reported and never started
  again; delete the object and create it again for a new one.
- **`BackupAccessPoint`** (`backup.cloudcontrol.aws.hfl.dev`). An edit to its
  access policy, which AWS fixes when it is made and never returns, is
  refused rather than ignored.
- **`DataLakeSettings`** (`lakeformation.aws.hfl.dev`). An account's Lake
  Formation settings in one Region: its administrators, who may filter
  data outside, and whether new databases and tables are left to IAM. What
  the object leaves out keeps its value, and another's administrator is
  reported, never removed. Runs for an environment whose `ACKContext` names
  `lakeformation`.
- **`ListenerCertificate`** (`elbv2.aws.hfl.dev`). One extra (SNI)
  certificate on a load balancer listener. It never adds or removes the
  listener's default certificate. The operator runs its manager beside
  ACK's elbv2-controller.
- **`LogGroup` `spec.metricFilters`** (`cloudwatchlogs.aws.hfl.dev`). A list
  is made the group's metric filters exactly: filters not in it are deleted,
  and `[]` deletes them all. A `LogGroup` without the field leaves the
  group's filters alone.

### Fixed

- **Deleting an Organizations `PolicyAttachment` or `DelegatedAdministrator`,
  or a `Schedule`, never removes someone else's.** With its reference
  (`targetRef`, `accountRef`, `groupRef`) not resolved at that moment, because
  the object it names was gone or not synced, the delete detached the first
  target AWS listed for the policy, deregistered the first administrator
  listed for the service, or deleted the schedule of the same name in the
  `default` group. It left its own behind and reported nothing. Deleting a
  namespace was enough to cause it. A reference that had come to name another
  object moved the delete there too. A delete now removes what the object
  itself made, from its status, or nothing.
  - `PolicyAttachment` has two new status fields, `attachedPolicyID` and
    `attachedTargetID`, and `DelegatedAdministrator` has
    `registeredAccountID`. Update the CRDs with the managers. The first sync
    after that fills them in.
  - An object deleted before its status says what it made keeps its finalizer
    and removes nothing if it has a reference. That is a `PolicyAttachment`
    with a `policyRef` deleted before that first sync, and any of the three
    whose create never finished. Put the ID in the spec in place of the
    reference to finish the delete. A `Schedule` whose status names the
    `default` group and whose spec names another is refused too, and the
    error in the manager's log says how to finish each case.
  - An object whose reference comes to name another policy, target, account or
    group is refused with `ACK.Terminal` while what it made is still there, or
    when the new one exists already. If neither exists, it is made anew, as
    before.
  - `adopt` of a `PolicyAttachment` needs `spec.targetID`. It took the
    policy's first target.
- **An ElastiCache `ReplicationGroup` can be deleted when its auth token's
  Secret is gone**, with a version slot or without. It kept its finalizer,
  and the replication group kept running. Deleting a namespace, which
  removes both in no fixed order, was enough to cause it.
- **An S3 `Object` is deleted from S3 even when its `bucketRef` cannot be
  resolved**: the `Bucket` object is gone, not synced or in a terminal
  state. The Kubernetes object went and the S3 object stayed, with nothing
  said. The delete now takes the bucket from the ARN in the status. An
  `Object` made to name another bucket (by `bucketRef`, or a `Bucket` made
  again under the same name) is now refused with `ACK.Terminal`. It used to
  leave its S3 object in the first bucket, and its delete could remove an
  object it never put. A `read-only` `Object` no longer has an ARN in its
  status, since a delete acts on that ARN.
- **An S3 `Object` can be deleted under a version slot** when the ConfigMap
  or Secret behind its content is gone, or S3 refuses the download (no
  `kms:Decrypt`, or an archived object). It kept its finalizer, and the
  object stayed in S3. The manager still needs `s3:GetObject`, which S3
  asks for to read an object's headers.
- **The version-slot guard now covers `LogGroup` and `ReplicaKey`.** It was
  documented to, but could not read their tags. A manager in one slot now
  refuses one that carries another slot's tag.
- **A value AWS rewrites is no longer taken for a change** on 42 Cloud
  Control kinds: a Neptune cluster named `MyCluster`, kept by AWS as
  `mycluster`, turned terminal once made. On upgrade such an object syncs.
- The ElastiCache manager may read ACK's cache parameter groups, subnet
  groups, snapshots and user groups, so `cacheSubnetGroupRef` and the other
  references to them resolve.
- **The CloudWatch Logs, EFS and ElastiCache managers are now deployed**
  (HFL-1551). The operator had no image for them, so their kinds
  (`LogGroup`, the EFS kinds, `CacheCluster`, `ReplicationGroup`) were
  never reconciled. On upgrade it runs each beside ACK's controller of that
  service, and any object of ours already applied starts to reconcile.
  Grant each manager's ServiceAccount the role it needs, as for the others.
- **The `LifecycleHook` and `TrafficSourceAttachment` CRDs are now
  installed** (HFL-1551).

### Changed

- **Beside-ACK managers require a selected tenant role** (HFL-1035).
  Before upgrading, configure CARM or an IAMRoleSelector for affected
  resources. Deployments dedicated to one tenant can explicitly continue
  using the base role by setting `aws.hfl.dev/allow-base-identity: "true"`
  on the source ACK Deployment before upgrading. Objects held for a missing
  role report `TenantRoleRequired`. Annotation-driven extensions have
  no per-object role lookup. Use an `ACKContext` or the explicit base-role
  opt-in for those extensions. A held extension records a
  `TenantRoleRequired` Warning Event on the object.

- **A change AWS cannot apply to an ACK object is refused at admission**
  (BND-507, `docs/plan.md` question 29): the install now carries a
  `ValidatingAdmissionPolicy` per ACK kind for its create-only fields
  (`config/admission/create-only.yaml`). Before, several were accepted and
  reported synced while AWS kept the old value. A manifest or pipeline that
  edits such a field now gets an error naming it. Delete a kind's binding to
  turn its policy off.
- **A rule beside an owner that syncs the whole set is refused**
  (open questions 3 and 7, answered 2026-11-15): a
  `SecurityGroupIngress`/`SecurityGroupEgress` whose `groupRef` names an
  ACK `SecurityGroup` listing `ingressRules`/`egressRules` (the same
  direction), and a `RolePolicyAttachment` whose `roleRef` names an ACK
  `Role` listing `policies`, now go `ACK.Terminal` with a message naming
  the owner and its field, and nothing is sent to AWS. Before, they were
  made and then undone at the owner's next sync. A plain `groupId` or
  `roleName` is not checked. The Cloud Control rule is `refuseWhenSet` on
  a reference in `cloudcontrol/types.yaml`.

### Added

- **Cloud Control kinds that take over ACK's ec2 kinds** (BND-509):
  `VPC`, `Subnet`, `SecurityGroup`, `RouteTable` and `NatGateway` in
  `ec2.cloudcontrol.aws.hfl.dev`, installed only by `config/replace-ack`,
  untested on real AWS. `docs/cloudcontrol-replacements.md` has the
  migration and what they do not manage.
- **Fixed: adopting a Cloud Control resource could remove its tags**
  (BND-509). Where the adoption's write of `spec` was refused (a create-only
  property the object did not give), the next update replaced every tag
  with the controller's two. On an object with `adoption-policy: adopt` that
  lists no tags, the default tags are now laid over the tags AWS holds.
- **`s3.aws.hfl.dev` `Bucket`**: ACK s3-controller `v1.15.0`'s `Bucket`,
  the same kind in our group, fixed: ACK's read panics (a nil pointer) on
  a bucket whose `GetBucketEncryption` answers
  `ServerSideEncryptionConfigurationNotFoundError` (S3-compatible stores,
  moto); ours reads it as having no default encryption. An intentional
  overlap with ACK's `Bucket` (`docs/plan.md` section 6.38 and section 8,
  item 15), retired when ACK releases the fix; never point both at one
  bucket. `s3.aws.hfl.dev/force-destroy` works on it as on ACK's. The s3
  manager now needs the S3 actions of a bucket's configuration
  (`task ack:iam`).
- **`ec2.aws.hfl.dev` `DefaultNetworkACL`, `DefaultRouteTable` and
  `DefaultVPC`** (ACKQ16-1; Terraform's `aws_default_network_acl`,
  `aws_default_route_table`, `aws_default_vpc`): take over a VPC's default
  network ACL and main route table (by `vpcID` or `vpcRef`) and the
  region's default VPC (no reference). Entries, subnet associations,
  routes, propagating VPN gateways, DNS settings and tags become the
  spec's, exclusively; nothing is created or deleted.
- **`ec2.aws.hfl.dev` `DefaultSecurityGroup`** (open question 16;
  Terraform's `aws_default_security_group`): takes over a VPC's default
  security group, found by `vpcID` or `vpcRef` (ACK's `VPC`). Its rules
  and tags become the spec's, exclusively: EC2's default egress rule is
  revoked unless listed, and a rule added outside Kubernetes (or by a
  `SecurityGroupIngress`/`SecurityGroupEgress` on the same group) is revoked.
  Deleting the object leaves the group and its rules.
- **References to ACK's ec2 kinds** (open question 16): `VPNGateway.vpcRef`,
  `VPNConnection.transitGatewayRef`, `VPNGatewayRoutePropagation.routeTableRef`,
  `VolumeAttachment.instanceRef`, `Volume.availabilityZoneRef`.
- **Fields ACK's own kinds lack, as annotations on ACK's objects**
  (`docs/extensions.md`; open question 1, answered 2026-11-13): on ACK's
  `Key`, `kms.aws.hfl.dev/rotation-period-in-days` (the rotation period)
  and `kms.aws.hfl.dev/enabled` (enable or disable the key), set by our
  kms manager; on ACK's `Bucket`, `s3.aws.hfl.dev/force-destroy` (empty
  the bucket on delete), by a new S3 manager beside ACK's s3-controller
  (`services/s3`). Every service manager now calls `pkg/extend` (generator
  patch 0004). Notes to upstream drafted in `docs/upstream-notes.md`.
- **`ec2.cloudcontrol.aws.hfl.dev` `SecurityGroupIngress` and
  `SecurityGroupEgress`**: standalone security group rules, Terraform's
  `aws_vpc_security_group_ingress_rule` and `_egress_rule` (`docs/plan.md`
  section 9, question 7), generated from Cloud Control's
  `AWS::EC2::SecurityGroupIngress` and `...Egress`. `groupRef` and the
  peer group's reference name ACK's `SecurityGroup`, the prefix list's
  ACK's `ManagedPrefixList`. A rule on a group whose ACK `SecurityGroup`
  lists rules is revoked at that group's next sync (documented; not
  refused).
- **References on Cloud Control kinds** (`docs/cloudcontrol.md` section
  12, item 4): `ec2.cloudcontrol.aws.hfl.dev` `VPCBlockPublicAccessExclusion`
  takes `vpcRef` and `subnetRef`, `SecurityGroupVpcAssociation` `groupRef`
  and `vpcRef`, and `EIPAssociation` `allocationRef`, `instanceRef` and
  `networkInterfaceRef`, each naming ACK's kind (or our
  `NetworkInterface`) by its Kubernetes name. The ID fields they fill are
  no longer required on their own: one of the ID or its reference is.
- **`s3control.aws.hfl.dev` `PublicAccessBlock`**: the account's S3 Block
  Public Access settings, Terraform's `aws_s3_account_public_access_block`,
  in a new service, `services/s3control` (`docs/plan.md` section 6.36).
- **`ec2.aws.hfl.dev` `ResourceTag`**: one tag on an EC2 resource made
  elsewhere, Terraform's `aws_ec2_tag` (`docs/plan.md` section 6.35).

### Changed

- **`wafv2.aws.hfl.dev` `WebACLAssociation` is generated** (`docs/plan.md`
  section 6.17). Its behaviour is the same, except: `spec.webACLARN` may
  change (the new web ACL is associated, replacing the old); setting both
  `webACLARN` and `webACLRef` is refused at reconcile, not by the CRD;
  the CRD has no `aws`/`hfl` categories or short name, as the other
  generated kinds; `status.ackResourceMetadata.arn` is not set.

### Fixed

- **The Cloud Control manager of a context naming no kinds no longer runs
  out of memory** (RECCC, `docs/cloudcontrol.md` section 11). It served
  all 1,345 kinds in a fixed 256Mi and was OOMKilled within seconds of
  each start, so Cloud Control objects stayed at their first reconcile
  ("Unable to determine if desired resource state matches latest observed
  state"). The operator now sizes its memory to the kinds served (801Mi
  limit for all of them), and the manager serves only the kinds whose CRD
  is installed.
- **`iam.aws.hfl.dev` `AccountAlias`: a new object for the account's
  current alias takes it over.** When `CreateAccountAlias` answers
  `EntityAlreadyExists` (an error IAM's API reference lists for it) and
  the account's alias is the one asked for, the object syncs instead of
  going terminal; another account's alias is still terminal
  (`docs/plan.md` section 6.21). Found by aws-emulator; moto accepted it.

- **`rds.aws.hfl.dev` `OptionGroup`: the read works on AWS.** It sent
  `DescribeOptionGroups` with `OptionGroupName` together with
  `EngineName` and `MajorEngineVersion`, a combination AWS's API
  reference rules out; it now names the group only (`docs/plan.md`
  section 6.2). Found by aws-emulator; moto accepted it.

### Changed

- **Cloud Control kinds: no value checks under `status`** (open question
  20, answered 2026-11-11; `docs/plan.md` section 9). A status value
  AWS returns outside the pinned schema (a new enum value, a longer
  string, a number out of range) no longer makes the API server refuse
  the manager's status update. `status` keeps its types and structure;
  `spec` keeps its validation. 103 CRDs changed.

- **`organizations.aws.hfl.dev` `Organization`: `enabledPolicyTypes` and
  `awsServiceAccessPrincipals` are additive** (decision A3,
  2026-11-10; `docs/plan.md` section 6.28). Before, each list was the
  whole truth and anything enabled outside Kubernetes was disabled. Now
  an entry enabled outside Kubernetes is kept and reported in
  `status.unmanagedEnabledPolicyTypes` or
  `status.unmanagedAWSServiceAccessPrincipals`, for Bundt to offer to
  import. The object disables only what it owns
  (`status.ownedEnabledPolicyTypes`,
  `status.ownedAWSServiceAccessPrincipals`): entries it enabled or found
  enabled while listed. A listed entry disabled outside Kubernetes is
  still put back.

  **Upgrading:** an existing object has no owned lists yet. Its first
  reconcile after the upgrade takes on the listed entries that are
  enabled and reports the rest as unmanaged; nothing is disabled.
