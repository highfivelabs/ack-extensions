# ack-extensions plan

Status, 2026-11-15: the repository has thirty-six kinds:

- `applicationautoscaling.aws.hfl.dev` `ScheduledAction`;
- `autoscaling.aws.hfl.dev` `ScalingPolicy` and `ScheduledAction`;
- `ec2.aws.hfl.dev` `CustomerGateway`, `DefaultSecurityGroup`, `LaunchTemplate` (ACK's, fixed: section 6.43), `VPNGateway`, `VPNConnection`,
  `VPNGatewayRoutePropagation`, `NetworkInterfacePermission`, `ResourceTag`, `KeyPair`,
  `Volume` and `VolumeAttachment`;
- `ecr.aws.hfl.dev` `ReplicationConfiguration`;
- `eventbridge.aws.hfl.dev` `Connection` and `APIDestination`;
- `iam.aws.hfl.dev` `RolePolicyAttachment`, `UserGroupMembership`, `LoginProfile`, `SSHPublicKey`, `AccountAlias`, `AccountPasswordPolicy`, `AccessKey`, `VirtualMFADevice` and
  `OpenIDConnectProvider` (ACK's, fixed: section 6.42);
- `kms.aws.hfl.dev` `ReplicaKey`;
- `lambda.aws.hfl.dev` `Permission`;
- `organizations.aws.hfl.dev` `AccountPlacement`, `DelegatedAdministrator`,
  `Organization`, `Policy` and `PolicyAttachment`;
- `rds.aws.hfl.dev` `OptionGroup`;
- `rds.aws.hfl.dev` `DBProxyTarget`;
- `rds.aws.hfl.dev` `DBRoleAssociation`;
- `s3control.aws.hfl.dev` `PublicAccessBlock`;
- `scheduler.aws.hfl.dev` `ScheduleGroup` and `Schedule`;
- `wafv2.aws.hfl.dev` `WebACLAssociation`.

There is an operator that runs our managers per environment (one per
controller in each namespace with an `ACKContext`, as that environment's
own role through EKS Pod Identity; section 7.6) or beside ACK's
controllers as the same AWS identity, and tests against a fake AWS (moto), in Go and on
kind (section 8). Beside them, a generic Cloud Control route
(`docs/cloudcontrol.md`): kinds generated from CloudFormation registry
schemas in `<service>.cloudcontrol.aws.hfl.dev` (three so far:
`iam` `SAMLProvider`, `ec2` `TransitGatewayRouteTable`, `guardduty`
`Detector`), served by one generic manager per environment that a
`CloudControlContext` enables, as that environment's own AWS role through
EKS Pod Identity. There is no image registry, release or remote yet.
This document says how it is built, why, how it stays in step with ACK,
how it is tested, which gaps come next, and what is left.

## 1. How ACK is built

- **One controller per AWS service, one repository each.** Examples are
  `aws-controllers-k8s/rds-controller` and `iam-controller`; there are 80
  or so. Each is its own Go module, released on its own, with its own
  Helm chart (`<service>-chart`), image, ServiceAccount
  (`ack-<service>-controller`) and IAM role.
- **Generated from the AWS SDK's model.** `aws-controllers-k8s/code-generator`
  (`ack-generate`) reads the service's Smithy model from `aws-sdk-go-v2`
  (`codegen/sdk-codegen/aws-models/<service>.json`, at a pinned SDK tag)
  and a `generator.yaml`. From them it writes:
  - the API types (`apis/v1alpha1`);
  - the resource managers (`pkg/resource/<resource>/{sdk,delta,manager,...}.go`);
  - the controller's `main.go`;
  - RBAC and the Helm chart.

  A resource is found from `Create<X>`/`Describe<X>`/`Delete<X>`
  operations; `generator.yaml` renames fields, marks them immutable or
  read-only, ignores resources and shapes, and points at **hook
  templates** (`templates/hooks/...`) that splice hand-written code into
  the generated paths. Hand-written code lives beside it (`hooks.go`).
- **One shared runtime.** `aws-controllers-k8s/runtime` is a Go module.
  Every controller links it, and it holds:
  - the reconciler and the resource-manager interfaces;
  - references between kinds, adoption and field exports;
  - region and account selection: the annotations, the cross-account role
    maps (CARM) and `IAMRoleSelector`;
  - the AWS credential chain and the flags every controller shares.
- **Tests.** Generated code has unit tests with mocked SDK clients. The
  end-to-end tests are Python (`test/e2e`) and run against real AWS
  accounts in ACK's Prow infrastructure (`test-infra`). There is no fake
  AWS upstream.

## 2. How a gap kind is built here

**Our kinds live in our groups**, `<service>.aws.hfl.dev`, reconciled by
our process, never by ACK's. ACK's controllers only reconcile the kinds
compiled into them, so a gap kind in `rds.services.k8s.aws` would never
be picked up by ACK's rds-controller. It would also clash with ACK's CRD
the day ACK ships the same kind.

**One module, one directory per service**, `services/<service>/`, laid
out as an ACK controller repository is:

| Path | What | Generated? |
| --- | --- | --- |
| `generator.yaml`, `metadata.yaml`, `templates/hooks/` | the generator's input: only the kinds ACK lacks; every resource ACK already has is ignored | no |
| `apis/v1alpha1/` | API types | yes, plus hand-written kinds |
| `pkg/resource/<kind>/` | resource managers | yes, plus hand-written `hooks.go` and hand-written kinds |
| `cmd/controller/main.go` | the service's manager | yes |
| `cmd/controller/handwritten.go` | registers the hand-written kinds and the ACK kinds they reference | no |

Two ways to build a kind:

1. **Generated**, when the AWS API has a Create/Describe/Delete shape the
   generator recognises (`OptionGroup`), or a Put/Describe/Delete shape
   mapped to one in `generator.yaml`'s `operations`, as ACK does for its
   own Put-shaped kinds (`ScalingPolicy`, and the two `ScheduledAction`s). The `generator.yaml` entry and
   hook templates are ACK's, copied from upstream where they exist, and
   the generated code is regenerated here, never copied.
2. **Hand-written on ACK's runtime interfaces**, when the API's shape is
   not one the generator reads:
   - `AttachRolePolicy`/`DetachRolePolicy` (`RolePolicyAttachment`, as
     upstream PR #184 does);
   - `RegisterDBProxyTargets`/`DeregisterDBProxyTargets` (`DBProxyTarget`);
   - `AddRoleToDBCluster`/`AddRoleToDBInstance` and their
     `RemoveRoleFrom...` (`DBRoleAssociation`);
   - `AddPermission`/`GetPolicy`/`RemovePermission` (`Permission`);
   - `ReplicateKey` in one Region and `DescribeKey`/`ScheduleKeyDeletion`
     in another (`ReplicaKey`).

   The files follow the generated layout (descriptor, resource,
   identifiers, manager, manager factory, references, delta, sdk), so the
   runtime treats them like any generated kind.

**`hack/generate.sh`** does what ACK's `scripts/build-controller.sh` does
for one controller, for each of our services:

1. `ack-generate apis` and `controller`;
2. rewrite the generated imports of ACK's own module path to ours
   (ACK's templates hard-code `github.com/aws-controllers-k8s/<service>-controller`);
3. replace every file that carries the generator's header, and leave
   hand-written files alone;
4. controller-gen v0.19.0, the version ACK pins, for deepcopy, CRDs
   (`config/crds/bases`) and the managers' RBAC (`config/rbac`);
5. gofmt and goimports.

`task check` fails if it changes anything committed. Generation is
deterministic: two runs give identical trees.

**The group suffix.** Our kinds are generated with the generator's
`--api-group-suffix` flag, which began as our patch 0001 and is upstream
(code-generator#762, merged 2026-12-22). The patches left to the
generator are listed in `UPSTREAM.md`.

**What is not forked.** ACK's runtime and the controllers whose kinds we
reference come in as Go modules at released versions, unchanged. Only the
generator is fetched as source (it is a tool, not linked), at the pin,
with the patches.

## 3. Keeping in step with ACK

**Track ACK's `main`; never wait on an upstream pull request or release**
(the builder, 2026-11-24, for all of the KRM extensions repositories).
The builder, verbatim: "I think we shoudl not wait and make the
extensions repo take these or build them and pull ahead. we can afford
right now to have some churn in having folks transition and actually
want to see what that experience looks like" and "let's reverse the
earlier decision. I think if it's in PR we have no idea how long it'll
take to land. for all krm extnsions repos let's take changes that land
on main and of course those on official releases but our latest build
should have the contents of their main + any fixes + what we extend".
So:

- **A gap with an upstream pull request is built now**, from the pull
  request's code where it works, otherwise here: EC2 `KeyPair` (#396),
  Secrets Manager rotation (#69), the Logs metric filter (#61), Network
  Manager (F13: #3, #4, #16, through Cloud Control) and every other
  "wait" in section 5, `docs/coverage/foundation.md` and
  `cloudcontrol/excluded.yaml`.
- **The pins follow `main`.** The code generator, the runtime and every
  referenced controller move to the head of their `main` at least weekly
  and before every release of ours, not to their latest release (the
  procedure below still applies, with `main` commits in place of release
  tags). A controller whose `main` will not build with the others stays
  at its last good commit, recorded in `UPSTREAM.md` with the reason.
  As built, a controller whose released image the operator runs stays on
  releases, since its `main` has no image (section 7.7).
- **Our latest build is ACK `main` + our fixes + our extensions.** What
  ACK's `main` has and no release has yet ships in our build; our fixes
  ship as `patches/` and fixed copies (below); our kinds ship as ours.
  The builder, 2026-11-24, on what the build carries, verbatim: "our build
  has the contents of their main - if there are merged but unreleased
  contents in their repo that we coudl use to fill in gaps on attributes
  or resources, we shoudl take them and publish them on our extensions
  controller". So upstream stays installed beside us at its release, and
  our extensions controller serves what upstream has merged on its main
  branch but not released, wherever it fills a gap in resources or
  attributes: as our own kinds in our API group (copied by the copy-
  upstream rule), or as field kinds on upstream's kinds. When upstream
  releases it, ours retires.
- **Versions follow upstream's.** The builder, 2026-11-24, verbatim: "this
  raises the crtiicality of tracking main through automation across all of
  our extensions providers. we shuld probably match the versions of the
  upstream if we're going to do this - e.g. perhaps we would ship
  1.162.0-1, 1.162.0-2, and 1.162.0-3 as we ship our extensions from their
  main"; asked how, given that semver sorts 1.162.0-1 below 1.162.0, the
  builder chose "1.162.1-hfl.N". So a build of ours is versioned
  `X.Y.(Z+1)-hfl.N`: X.Y.Z is the ACK runtime's and code generator's (they
  release together, `v0.67.0` both; ACK's controllers have versions of
  their own)'s nearest release at or before the pinned main commit (for
  ACK, the runtime and code generator release at or before the pinned
  commits), and N counts our builds since that release, from 1. Config
  Connector 1.162.0 plus main gives 1.162.1-hfl.1, 1.162.1-hfl.2 and so
  on; when upstream releases 1.163.0 and the pin passes it, the next build
  is 1.163.1-hfl.1. It sorts after upstream's X.Y.Z and before its next
  release in every semver tool (Helm, Go, image tags), as Go's pseudo-
  versions do. The git tag is `v` plus the version; images and the install
  manifest carry the same. Tracking main is automated (factory), not left
  to an agent remembering to.
- **Transition is expected.** When ACK ships a kind or field we carry,
  ours retires as below. Users moving across is accepted churn, and the
  experience is worth observing and writing down.
- Unchanged: the copy-upstream rule, `patches/`, never editing
  `third_party/`, the merge gate, and the live-run rules.
- `docs/coverage/` still measures "official" at each controller's latest
  release; measuring it at `main` is a follow-up.

- `UPSTREAM.md` holds the pins (code generator, runtime, the referenced
  controllers, the SDK model tag) and a table of every copied file with
  its source commit and change. Each copied file says so in its header.
- **Moving the pin.** Each source moves on its own, at least weekly: the
  generator and runtime to `main`, a controller this repository only
  copies from to `main`, and a controller whose released image the
  operator runs to its newest release. A source that conflicts with our
  copy, or widens a manager's permissions, is held and listed with its
  reason in `UPSTREAM.md`.
  1. Update `upstream.yaml`, `UPSTREAM.md` and `go.mod`'s runtime and
     controller versions; re-copy or merge the copied files that changed.
  2. Run `task upstream generate`, `hack/ack-controllers.sh`,
     `task ack:immutable`, `task upstream:yaml-render`, then `task check`.

  elbv2-controller is a direct Go module (since 2026-11-16,
  for `WebACLAssociation`'s `resourceRef` and `Permission`'s
  `targetGroupRef`; `UPSTREAM.md`), kept by the builder's answer
  (2026-11-17, item ACKELBV2: "ACKELBV2: as recommended (Yes: it was
  already in the dependency graph indirectly (v1.7.0); importing it
  directly gives the reference code real types and CRDs. The catalog pins
  v1.10.0, which needs a newer ACK runtime; move to it with the next
  runtime pin bump.)"). It moved past `v1.10.0` on 2026-12-30.

  Keep the AWS SDK modules at the versions ACK's controllers use, so
  shared dependencies are the ones ACK tests with. Adding the EC2 client
  for the tests at `@latest` moved `aws-sdk-go-v2` from `v1.41.5` to
  `v1.47.8`; it is pinned to ACK ec2-controller's `v1.290.1` instead.
- **Copied from open pull requests.** PR #184 (iam-controller, head
  `78eb350e`), PR #257 (rds-controller, head `32c3cb23`) and PR #396
  (ec2-controller, head `91d99b7a`, `KeyPair`, section 6.50). Both are open
  and conflict with their base (`mergeable_state: dirty`). When either
  changes, re-copy from the new head. When either merges and ships in a
  release, retire ours.
- **Retiring a kind.** When ACK ships the kind or field:
  1. Mark ours deprecated.
  2. Migrate each object: re-create it in ACK's group, adopting the AWS
     resource (ACK's `services.k8s.aws/adoption-policy` with
     `adoption-fields`).
  3. Delete ours with `services.k8s.aws/deletion-policy: retain`.
  4. After a support window, remove our kind.
- **Fixed copies of ACK's kinds** (the builder's standing rule,
  2026-11-15, item ACKQ1-1: "Never copy an ACK kind into our group
  unless we're extending it with known bits that it is missing or
  broken." and "for any kinds that are broken or have missing
  attributes, we should fill those gaps and ship the fixes in our own
  krm-extensions repos for those identtical but fixed kinds"). Where one
  of ACK's kinds is broken or lacks attributes a chart needs, and the gap
  cannot be filled beside it (an annotation acted on by our manager,
  `docs/extensions.md`), we ship the same kind in our group
  (`<service>.aws.hfl.dev`), generated from the controller's own
  `generator.yaml` and hooks at the pinned version, with only the fix or
  the missing fields added, each recorded in `UPSTREAM.md` as a change to
  the copy and paired with a note to upstream (`docs/upstream-notes.md`).
  Such a kind is an **intentional overlap** with ACK's: its section says
  why it exists (with the upstream issue's link), which of the two to
  use, never to point both at one AWS resource, and when it retires
  (above). No copy is made without a known missing or broken bit.

  Applied, 2026-11-15: s3-controller's `Bucket` (broken: the read panics
  on a bucket without default encryption, section 8 item 15). Not
  applied, by the same answer: `Instance` and ACM `Certificate`'s
  validation method wait for upstream (open question 23); the other
  create-time gaps of section 5 ("Gaps on ACK's own kinds": `DBInstance`
  restores, `RecordSet` overwrite) are candidates under this rule when a
  chart needs them and upstream has not taken the note.

## 4. Testing with a fake AWS

**AWS Emulator first, moto the fallback (decided 2026-11-12, wired on kind
2026-12-15, HFL-1318).** Where AWS Emulator
([`docs/aws-emulator.md`](aws-emulator.md)) covers a call it is preferred
over moto: it is generated from the services' API models, so its responses
and errors follow AWS's. The kind-based runs (the mutation matrix, the
immutable-field run, the live matrix's dry run) use it for every service
(`tests/immutable/fake-aws.map` names any that go to moto instead), in a
container built from its pinned release. `task check`, the Cloud Control
e2e tests and `task operator-e2e` still run on moto and the schema fake,
and CI runs the ACK-kind tests on both. Per-case agreement of the two fakes,
and the kinds neither can show (policy evaluation, a second account or
Region): [`fake-cloud-agreement.md`](fake-cloud-agreement.md). AWS Emulator
is not a security test, and live runs stay the authority. Sections 4.1 to
4.4 are moto's.

### 4.1 The choice: moto in server mode

| Option | Verdict |
| --- | --- |
| **moto** (`getmoto/moto`, Apache-2.0), server mode | **Chosen.** Real HTTP endpoints for IAM, RDS (option groups, proxies, proxy targets, role associations except their removal), EC2 and STS, in-memory, started per test on a free port. Pinned at `5.2.5`: the pip package in `hack/moto-requirements.txt` for the Go tests, and the `motoserver/moto:5.2.5` image by digest for kind. |
| LocalStack | Rejected. The community repository is archived (2026-03), and the unified image needs a LocalStack account under its EULA, free only for non-commercial use. That is not something an open-source project's tests can depend on. |
| ACK's own approach | Not hermetic: end-to-end tests run against real AWS accounts in ACK's Prow. |
| Recorded HTTP (go-vcr) | Kept for later: recordings need a real AWS account to record once, and they do not exercise the controller's reads after its writes the way a stateful fake does. |

ACK's runtime already takes `--aws-endpoint-url` and
`--aws-identity-endpoint-url` (with `--allow-unsafe-aws-endpoint-urls`
for plain HTTP). That is how the Helm chart points a controller anywhere.
So the managers need no fake-cloud switch of our own: the tests start
the real binaries with the flags the chart passes, pointed at moto, with
the credentials `testing`/`testing`.

### 4.2 The harness

`pkg/test/harness` runs, per test:

- moto, from `.cache/moto-venv` (`hack/moto.sh`), or `MOTO_URL` to use
  one already running;
- envtest (a real kube-apiserver and etcd, Kubernetes 1.35) with our
  CRDs, ACK's core CRDs (`services.k8s.aws`) and ACK's iam and rds CRDs,
  read from the Go modules at the pinned versions;
- the service's real controller binary (`services/<service>/cmd/controller`),
  built once, started with ACK's chart arguments against moto.

The tests assert on two sides: the Kubernetes object (conditions,
status) and the fake cloud through the real AWS SDK clients.

### 4.3 Results (`task test`; latest 2026-11-09 on a Spot VM, linux amd64, Go 1.27.3)

```text
--- PASS: TestUserGroupMembership
    the user is put in the listed groups and a group it was in for
    another reason is left (no update across three resyncs); a group
    taken off the list is removed and one added is added; a removal
    outside Kubernetes is put back; the user cannot change; userRef and
    groupRefs resolve to ACK's User and Group; deletion-policy retain
    leaves the user in the groups; delete removes the listed groups and
    leaves the others
--- PASS: TestManagedIgnoresOtherGroups, TestChanges,
          TestGroupOrderIsNoDrift (membership unit tests)
--- PASS: TestLoginProfile
    a login profile is made from a Kubernetes Secret's password and
    settles (no update across three resyncs); passwordResetRequired is
    updated; the user cannot change; deletion-policy retain leaves the
    profile; delete deletes it
--- PASS: TestDefaultResetIsNoDrift, TestSetResetIsCompared
          (login profile unit tests)
--- PASS: TestSSHPublicKey
    a key is uploaded, active, and settles (no update across three
    resyncs); it is deactivated; a reactivation outside Kubernetes is
    put back; the body cannot change; deletion-policy retain leaves the
    key; delete deletes it
--- PASS: TestStatusDefaultAndBodyAreNoDrift, TestStatusIsCompared
          (SSH public key unit tests)
--- PASS: TestAccountAlias
    the alias is set and settles (no update across three resyncs); an
    alias set outside Kubernetes is put back; the CRD refuses what IAM
    would; the alias cannot change; deletion-policy retain leaves it;
    delete deletes it
--- PASS: TestSameAliasIsNoDrift (account alias unit test)
--- PASS: TestAccountPasswordPolicy
    the policy is set, IAM's defaults are no drift, and it settles (no
    update across three resyncs); a changed length is put; a change
    outside Kubernetes is put back; the CRD refuses what IAM would;
    deletion-policy retain leaves the policy; delete deletes it
--- PASS: TestUnsetFieldsAreNoDrift, TestSetFieldsAreCompared
          (password policy unit tests)
--- PASS: TestRolePolicyAttachment
    create attaches the policy; references resolve to ACK's Role; delete
    detaches the policy; deletion-policy retain keeps the attachment
--- PASS: TestOptionGroup
    create makes the group, then adds its options; an option taken off
    the spec is removed; the engine cannot change; delete removes the group
--- PASS: TestDBProxyTarget
    an instance is registered and synced; a cluster is registered as a
    tracked cluster; both an instance and a cluster is refused by the CRD;
    references resolve to ACK's DBProxy and DBInstance; delete deregisters
--- PASS: TestAllTargetsAvailable, TestRegisteredExactlyOne,
          TestSyncedFollowsTargetHealth (db_proxy_target unit tests)
--- PASS: TestDBRoleAssociation
    a role is associated with a cluster and synced; a role is associated
    with an instance; the CRD refuses an instance without a feature, both
    a cluster and an instance, and no role; the role cannot change;
    references resolve to ACK's DBCluster and Role; deletion-policy
    retain leaves the role associated; delete calls
    RemoveRoleFromDBCluster and keeps the object while it fails (moto
    does not implement it, section 4.4)
--- PASS: TestScalingPolicy
    a target-tracking policy is put; a changed target is put again;
    server defaults are no drift (no update across three resyncs); the
    policy name cannot change; deletion-policy retain leaves the
    policy; delete removes the policies
--- PASS: TestScheduledAction
    a recurring action is put and settles; a changed schedule is put
    again; a one-time action is put with its start time; a one-time
    action that ran (deleted from moto as AWS would) is completed, not
    put again; the action name cannot change; deletion-policy retain
    leaves the action; delete removes the actions
--- PASS: TestCompletedOneTimeAction, TestDeleteCompletedCallsNothing
          (scheduled_action unit tests, with a fake clock)
--- PASS: TestApplicationScheduledAction
    a recurring action is put and settles (no update across three
    resyncs); a changed capacity and schedule is put again; the target
    cannot change; deletion-policy retain leaves the action; delete
    removes the action
--- PASS: TestCustomerGateway
    a customer gateway is made, tagged, and available; its tags change;
    its address cannot change; deletion-policy retain leaves the gateway;
    delete deletes the gateway (listed as deleted, the object gone)
--- PASS: TestVpnGateway
    a VPN gateway is made, tagged, and attached to its VPC; it moves to
    another VPC; its ASN cannot change; deletion-policy retain leaves the
    gateway attached; delete detaches and deletes the gateway
--- PASS: TestVolumeAttachment
    the referenced volume is attached and settles (no update across
    three resyncs); the device cannot change; a detach outside
    Kubernetes is put back; deletion-policy retain leaves the volume
    attached; delete detaches the volume
--- PASS: TestAttachmentTo, TestDeviceIsCompared, TestAttachedIsSynced
          (volume attachment unit tests)
--- PASS: TestVolume
    a volume is made, tagged, and available; it grows; its zone cannot
    change; EC2's defaults are no drift (no update across three
    resyncs); deletion-policy retain leaves the volume; delete deletes
    the volume
--- PASS: TestConnection
    a connection is made with the Secret's password (read from the
    connection's managed secret in moto); it settles, the secrets read
    back as no drift (no update across three resyncs); a changed
    parameter is updated; the name cannot change; deletion-policy retain
    leaves the connection; delete deletes it
--- PASS: TestSchedule
    a schedule is made in the referenced group and settles (no update
    across three resyncs: Scheduler's defaults are no drift); a changed
    expression and state are updated; the name cannot change;
    deletion-policy retain leaves the schedule; delete deletes it
--- PASS: TestDefaultsAreNoDrift, TestSetStateIsCompared
          (schedule unit tests)
--- PASS: TestScheduleGroup
    a group is made, tagged, and settles (no update across three
    resyncs); its tags are synced; the name cannot change;
    deletion-policy retain leaves the group; delete deletes it
--- PASS: TestOurServices, TestReconcileBeside
          (the operator runs the scheduler manager beside ACK's
          EventBridge controller, with its identity, and removes it
          with that controller)
--- PASS: TestApiDestination
    an API destination is made through the referenced connection (its
    ARN from our Connection's status); a changed rate limit is updated;
    the name cannot change; deletion-policy retain leaves the
    destination; delete deletes it
--- PASS: TestDefaultRateLimitIsNoDrift, TestSetRateLimitIsCompared
          (API destination unit tests)
--- PASS: TestReplicationConfiguration
    create puts the rules; a changed rule is put again; a rule changed
    outside Kubernetes is put back; the CRD refuses what ECR would (a
    filter type ECR does not have, a registry that is not an account
    ID); another account's registry is refused, and the registry is
    unchanged; delete puts no rules; deletion-policy retain leaves them
--- PASS: TestRoundTrip, TestDeltaNoFiltersIsNoFilters,
          TestNilConfigurationIsNoRules, TestRegistryMismatch
          (replication configuration unit tests)
--- PASS: TestKeepSecretsIsNoDrift, TestKeepSecretsKeepsOtherDrift
          (connection unit tests)
--- PASS: TestWebACLAssociation
    the referenced web ACL (ACK's WebACL, its ARN from status) is
    associated and settles (no update across three resyncs); the
    resource cannot change; a disassociation outside Kubernetes is put
    back; deletion-policy retain leaves the association; delete
    disassociates
--- PASS: TestOtherWebACLIsDrift (web ACL association unit test)
--- PASS: TestReplicaKey
    a replica is made in its Region (tags put there); a policy is put on
    the replica only; the replica Region cannot change; references
    resolve to ACK's Key; deletion-policy retain leaves the replica;
    delete schedules the replica's deletion, never the primary key's
    (the primary key checked Enabled and untagged after every step)
--- PASS: TestDeleteNeverReachesThePrimaryRegion,
          TestFindReadsTheReplicaInItsRegion, TestSyncedWhenEnabled,
          TestTagsAreASet, TestThePrimaryKeyIsFoundByItsRegion,
          TestDeleteRefusesAnARNFromAnotherRegion, TestKeyIDInRegion
          (replica_key unit tests, against a stand-in
          that records each call's signed Region)
--- PASS: TestPermission
    a service may invoke the function; an account may invoke an alias
    (the spec keeps the account ID as written); the CRD refuses no
    function, a statement ID Lambda refuses and an unknown auth type; a
    statement cannot change; a statement removed outside Kubernetes is
    added back; references resolve to ACK's Function; deletion-policy
    retain leaves the statement; delete removes the statement
--- PASS: TestObservedSpec, TestFindStatementMissing, TestFillUnset,
          TestPermissionARN (permission unit tests)
--- PASS: TestAssociatedExactlyOne, TestMatchingRoleAndFeature,
          TestSyncedFollowsAssociationStatus, TestDeleteRemovesTheRole
          (db_role_association unit tests; the last against a stand-in
          for RDS's RemoveRoleFrom... responses)
--- PASS: the OptionGroup hook tests copied from PR #257
--- PASS: TestManagerArgs, TestReconcile (the operator against envtest)
```

Each end-to-end test was also run against a deliberately broken
controller to show it can fail:

- With `DetachRolePolicy` removed, the delete step failed: "policy
  detached and object gone: not within 1m0s: still attached".
- With `DBProxyTarget`'s readiness rule replaced by `true`,
  `TestSyncedFollowsTargetHealth` failed: "IsSynced with a REGISTERING
  target".
- With `DBRoleAssociation`'s delete returning before
  `RemoveRoleFromDBCluster`, the delete step failed: "the removal
  attempted and the object kept: not within 1m30s: object not kept".
- With `ReplicaKey`'s replica-Region client replaced by the manager's
  own (pull request #112's behaviour), `TestDeleteNeverReachesThePrimaryRegion`
  failed: "ScheduleKeyDeletion reached the primary key's Region
  us-west-2".
- With the completion rule's finalizer check removed,
  `TestCompletedOneTimeAction` failed: "never created by this object (no
  finalizer): completed true, want false".
- With `ScalingPolicy`'s server-defaults hook removed from its delta,
  the defaults step failed: "the policy was put again 3 times across
  resyncs: the server's defaults read as drift".
- With `Permission`'s read overwriting fields the spec sets,
  `TestFillUnset` failed: "principal rewritten to
  arn:aws:iam::210987654321:root".
- With its readiness rule replaced by `true`,
  `TestSyncedFollowsAssociationStatus` failed: "IsSynced with status
  "PENDING" = true, want false".

### 4.4 What moto does differently from AWS

- **Key pairs** (section 6.50): a malformed public key is
  `InvalidKeyPair.Format` on moto, `InvalidKey.Format` on AWS (terminal
  in our `KeyPair`, retried on moto); a deleted key pair read by ID is an
  empty list on moto, `InvalidKeyPair.NotFound` on AWS.
- **The REGISTERING state.** moto reports a new proxy target REGISTERING
  only in the `RegisterDBProxyTargets` response, and AVAILABLE on every
  read after. ACK's runtime reads right after a create and keeps that
  status, so the not-yet-available path cannot be seen end to end. On
  AWS it lasts minutes. The rule is unit-tested instead.
- **A proxy that does not exist.** moto answers `DescribeDBProxyTargets`
  on such a proxy with a server error (a Python `KeyError`), where AWS
  returns `DBProxyNotFoundFault`. Our code handles the AWS fault; the
  tests never delete the proxy first.
- **Instance identifiers.** moto does not check them on registration
  (AWS does).
- **The target group name.** moto's `DescribeDBProxyTargets` ignores it
  (there is only `default` on AWS too).
- **Option group names.** moto lower-cases them, so the tests use lower
  case, as AWS stores them.
- **IAM.** moto does not enforce it by default, so the tests prove which
  identity a pod presents, not that AWS would authorise it.
- **Access keys** (probed 2026-11-09): moto answers as AWS does here: a
  40-character secret returned only by the create, a third key for one
  user refused (`LimitExceeded`), and `NoSuchEntity` for an unknown user's
  `ListAccessKeys` and for a key deleted twice. It does not enforce the
  key: any key signs a moto request.
- **Removing a role from a cluster or instance.** moto 5.2.5 implements
  `AddRoleToDBCluster` and `AddRoleToDBInstance`, but not
  `RemoveRoleFromDBCluster` or `RemoveRoleFromDBInstance`: it answers
  both with a bare HTTP 500. They are unchecked in moto's
  `IMPLEMENTATION_COVERAGE.md` on its master (2026-11-08), so a newer
  moto would not help. `TestDBRoleAssociation` shows that deleting the
  object calls `RemoveRoleFromDBCluster` and keeps the object while the
  call fails. That a successful removal, or an association already gone
  (`DBClusterRoleNotFound`, `DBInstanceRoleNotFound`, or the database
  gone), releases the object is unit-tested
  (`db_role_association/sdk_test.go`) against a stand-in serving the
  responses RDS documents, not against a fake with state.
- **A function's versions and aliases share one policy in moto.** AWS
  keeps one policy per function, version and alias. moto keeps one for the
  function and all its versions and aliases, and its `RemovePermission`
  ignores the qualifier. `TestPermission` shows that a qualified
  statement is sent with its qualifier and read back with it, not that
  the policies are separate.
- **An account principal.** moto stores `Principal: "210987654321"` as
  given; AWS stores `{"AWS": "arn:aws:iam::210987654321:root"}`. Our read
  keeps a field the spec sets as written, so neither form is drift. Both
  forms are unit-tested.
- **The event source token.** moto drops `EventSourceToken` from the
  statement, where AWS writes a `lambda:EventSourceToken` condition. Only
  the unit tests read it back.
- **EC2 Auto Scaling policies.**
  - moto keys policies by name alone, across groups (AWS keys them by
    group and name), and `DeletePolicy` ignores the group.
  - It checks neither that the group exists nor the policy's parameters.
  - It returns a default cooldown of 300 for a simple scaling policy
    (AWS returns one only when it was set), never returns `Enabled`, and
    returns an empty `PredictiveScalingConfiguration` for every policy.
  - The read treats an empty predictive configuration as none. Server
    defaults count as no drift (section 6.6). `TestScalingPolicy` shows
    the object then stays synced across resyncs.
- **EC2 Auto Scaling scheduled actions.** moto stores an action as
  given. It does not compute a recurring action's next start time, does
  not delete a one-time action after it runs, and returns no
  `ScheduledActionARN`. `TestScheduledAction` deletes a one-time action
  from moto itself once its start time passes, as AWS would.
- **Application Auto Scaling scheduled actions.** moto stores an action
  as given. It does not require a registered scalable target, does not
  check the schedule expression, and returns the time zone only when one
  was set.
- **EC2 customer gateways.** moto keeps a deleted gateway listed in
  state `deleted`, as AWS does, and creates one `available` at once (AWS
  goes through `pending`). It does not check that the address is
  public.
- **EC2 VPN gateways.** moto attaches and detaches at once (`attached`,
  `detached`; AWS goes through `attaching` and `detaching`, and refuses
  to delete a gateway until it is detached). It keeps a deleted gateway
  listed in state `deleted`, as AWS does. It does not implement
  `EnableVgwRoutePropagation` or `DisableVgwRoutePropagation` (server
  errors, probed 2026-11-09), so `VPNGatewayRoutePropagation` is unproven
  on the fake (section 6.34).
- **EC2 VPN connections** (probed 2026-11-09). moto makes a connection
  `available` at once (AWS goes through `pending` for minutes), keeps a
  deleted one listed in state `deleted`, as AWS does, deletes one twice
  without an error, and answers `InvalidVpnConnectionID.NotFound` for an
  unknown ID. It returns no `Options` at all (AWS returns every tunnel's
  options, its outside IP address and its pre-shared key) and no device
  configuration with keys in it. It has none of
  `ModifyVpnTunnelOptions`, `ModifyVpnConnectionOptions`,
  `ModifyVpnConnection` or `CreateVpnConnectionRoute` (server errors).
- **EC2 network interface permissions** (probed 2026-11-09). moto has
  none of `CreateNetworkInterfacePermission`,
  `DescribeNetworkInterfacePermissions` or
  `DeleteNetworkInterfacePermission` (a server error), so the kind is
  unproven on the fake.
- **EBS volumes.** moto creates a volume `available` at once (AWS goes
  through `creating`), applies `ModifyVolume` at once (AWS goes through
  `modifying` and `optimizing`), and removes a deleted volume at once.
  It fills in a volume type when the spec leaves it out, which
  `TestVolume` shows is no drift. It attaches and detaches at once (the
  attach answers `attaching`, the next read `attached`), takes any AMI for
  the test's instance, and does not refuse a volume already attached
  elsewhere (AWS answers `VolumeInUse`).
- **ECR replication.** moto accepts one replication rule at most ("This
  feature is disabled" for more; AWS allows ten), and does not check that
  a destination account lets this one replicate into it (on AWS, its
  registry policy must). It never replicates images.
- **EventBridge connections.** moto marks a connection `AUTHORIZED` at
  once (an OAuth connection is `AUTHORIZING` first on AWS). It stores
  the credentials in a Secrets Manager secret, as EventBridge does, which
  the test reads. It returns `AuthParameters` as given, where AWS omits
  the secrets. The read hook keeps the spec's secrets either way.
- **EventBridge Scheduler groups.** moto makes a group `ACTIVE` and
  deletes it at once (AWS goes through `DELETING`, and deletes the
  group's schedules), and keeps its tags.
- **EventBridge Scheduler schedules.** moto does not check that a
  schedule's target or role exist, or that the role trusts Scheduler; it
  fills in the same defaults AWS does (UTC, `ENABLED`, the retry
  policy). It never runs a schedule.
- **EventBridge API destinations.** moto marks a destination `ACTIVE` at
  once and, when the spec leaves the rate limit out, reports none (AWS
  reports 300 per second). A unit test shows that default is no drift.
- **WAFv2 associations.** moto keeps a web ACL's list of resources. It
  does not check that the resource exists, and associating a resource
  with a second web ACL adds it there without taking it off the first
  (AWS replaces the association).
- **IAM login profiles.** moto stores the password, which no IAM API
  returns, so the test cannot read it back. It ignores
  `PasswordResetRequired` on create (the update sets it) and does not
  check the account's password policy.
- **IAM SSH public keys.** moto does not parse the key body (IAM
  refuses one that is not a valid RSA key of 2048 bits or more), returns
  it as uploaded, and does not refuse a key the user already has.
- **IAM account alias.** moto replaces the alias on create, as AWS
  does, and does not check that another account already has it (AWS
  answers `EntityAlreadyExists`).
- **IAM password policy.** moto stores the policy and fills IAM's
  defaults for fields left out, as AWS does; it checks the lengths and
  ages IAM limits.
- **IAM virtual MFA devices** (probed 2026-11-09). moto returns the seed
  and the QR code from the create, as AWS does (the seed 64 Base32
  characters; the "QR code" 64 random bytes, not a PNG), refuses a second device of the same path and
  name (`EntityAlreadyExists`), pages the list at 100 with a marker, and
  answers `NoSuchEntity` for a device deleted twice. It differs from AWS
  in four ways: its `ListVirtualMFADevices` returns every device's seed
  and QR code again (AWS returns neither after the create; the kind
  ignores both fields, so nothing reads them); it deletes a device that is
  enabled for a user (AWS answers `DeleteConflict`); its
  `EnableMFADevice` takes any two six-digit codes; and it has none of the
  MFA device tag calls nor `GetMFADevice` (a server error).
- **KMS replica keys.**
  - moto keeps a replica in its own Region's backend, under the primary
    key's key ID, as AWS does.
  - It applies no `Tags` given to `ReplicateKey`. The read then finds
    none, and the update that follows puts them; `TestReplicaKey` shows
    that path.
  - A new replica is `Enabled` at once. On AWS it is `Creating` first;
    the readiness rule is unit-tested.
  - moto's `ReplicateKey` copies the key shallowly, so the replica shares
    its primary key's `MultiRegionConfiguration`. Describing the replica
    then writes `REPLICA` into it, and from then on the primary key in its
    own Region also reports `MultiRegionKeyType: REPLICA`. The first
    end-to-end run failed on this. The read now checks that the primary
    key's `PrimaryKey.Region` is the manager's Region, which means the
    same on AWS.
  - moto's `ScheduleKeyDeletion` does not resolve a key ARN (a server
    error, `KeyError`); AWS accepts a key ID or an ARN, and refuses an ARN
    from another Region. The manager sends the replica's key ID to the
    replica's Region, after checking that the replica's ARN is in that
    Region, which stands in for AWS's check.
- **Organizations policies.**
  - moto stores any text as a policy's content, whatever its type, and
    returns it re-serialised (`json.dumps`: a space after each colon and
    comma), where AWS returns the text as given. It creates a policy of
    type `TAG_POLICY`, `AISERVICES_OPT_OUT_POLICY` and
    `RESOURCE_CONTROL_POLICY`, answers `InvalidInputException` for
    `DECLARATIVE_POLICY_EC2` and `CHATBOT_POLICY`, and a server error for
    a `BACKUP_POLICY` with an empty document.
  - It refuses a second policy with the same name
    (`DuplicatePolicyException`), as AWS does, keeps tags and
    `UpdatePolicy`'s name, description and content, and answers
    `PolicyNotFoundException` for an unknown id.
  - It needs an organization first (`CreateOrganization`); the test
    makes one with the SDK.
  - It accepts a second `AttachPolicy` of the same policy to the same
    target and a second `DetachPolicy` (AWS answers
    `DuplicatePolicyAttachmentException` and `PolicyNotAttachedException`),
    does not check that the policy type is enabled on the root, and lets
    the last SCP be detached. It answers `OrganizationalUnitNotFoundException`
    for an unknown OU, and attaches `FullAWSAccess` to the root when the
    organization is made, as AWS does.
  - Delegated administrators: moto refuses the management account
    (`ConstraintViolationException`), a second registration
    (`AccountAlreadyRegisteredException`), a second deregistration
    (`AccountNotRegisteredException`) and a principal it does not know
    (`InvalidInputException`, including `sso.amazonaws.com`), as AWS does
    for the first three. It does not require trusted access for the
    service, and takes more than one administrator for a service.
  - Organizations (probed 2026-11-09): `DescribeOrganization` answers
    `AWSOrganizationsNotInUseException` with no organization, and
    `CreateOrganization` a second time `AlreadyInOrganizationException`,
    as AWS does. A new organization's root has no policy type enabled
    (`ListRoots`), while `DescribeOrganization`'s deprecated
    `AvailablePolicyTypes` says SCPs are. `EnablePolicyType` twice answers
    `PolicyTypeAlreadyEnabledException`, `DisablePolicyType` of a type not
    enabled `PolicyTypeNotEnabledException`, as AWS does; moto enables
    SCPs and trusted access on a consolidated-billing organization, which
    AWS refuses, and never reports a `PENDING_ENABLE` status.
    `EnableAWSServiceAccess` and `DisableAWSServiceAccess` are idempotent;
    moto refuses a principal it does not know (`InvalidInputException`)
    and accepts `sso.amazonaws.com`. `DeleteOrganization` deletes an
    organization with no member accounts and refuses one with members
    (`OrganizationNotEmptyException`), as AWS does. `EnableAllFeatures`
    is not implemented.
  - Account moves: moto's `MoveAccount` does not check that the account
    is in `SourceParentId`, and moves an account to the parent it is
    already in (AWS answers `SourceParentNotFoundException` and
    `DuplicateAccountException`); for an unknown parent it answers
    `ParentNotFoundException` (AWS: `SourceParentNotFoundException` or
    `DestinationParentNotFoundException`). `ListParents` and
    `DescribeAccount` answer as AWS does, `AccountNotFoundException` for
    an unknown account (AWS answers `ListParents` with
    `ChildNotFoundException`).
- **An association's status.** moto marks a new association `ACTIVE` at
  once. On AWS it is `PENDING` first, and `INVALID` when RDS cannot assume
  the role. The rule (synced only when `ACTIVE`) is unit-tested.
- **Role ARNs and features.** moto checks neither that the role exists
  nor that the engine supports the feature (AWS does both). It refuses a
  second association with the same role or the same feature, as AWS
  does.
- **S3 Control's account-level calls** (probed 2026-11-12, moto 5.2.5;
  section 6.36). AWS serves them at `{AccountId}.s3-control.{region}`,
  and the SDK's endpoint rules put the account in front of a custom
  endpoint's host too (`123456789012.127.0.0.1:<port>`), which nothing
  resolves; moto is reached on its own host (`pkg/endpoint`, with
  `--allow-unsafe-aws-endpoint-urls`) and takes the account from the
  `x-amz-account-id` header, routing `/v20180820/` paths signed for `s3`
  to S3 Control. It keeps one account's block, reports all four settings
  (false unless set), as AWS does, answers
  `NoSuchPublicAccessBlockConfiguration` (404) when there is none, and
  refuses another account's ID with `AccessDenied`. A delete with no
  configuration succeeds; what AWS answers there is unchecked (the kind
  never deletes twice: a not-found read ends the delete). Not modelled:
  that a change takes a few minutes to apply on AWS, and that the
  settings block anything (moto applies no account-level block to S3
  calls).
- **A KMS key's rotation period** (probed 2026-11-15, moto 5.2.5; the
  `Key` extension, `docs/extensions.md`). moto takes `EnableKeyRotation`
  with `RotationPeriodInDays` and never returns it: `GetKeyRotationStatus`
  has `KeyRotationEnabled` only, with or without a period. So the
  extension sets the period again on every resync on moto (it cannot
  compare), and the period reaching AWS is shown by unit tests of the
  request, not end to end. `EnableKey`, `DisableKey` and
  `ScheduleKeyDeletion`'s window (`DeletionDate`) behave as on AWS.
- **Emptying a bucket** (probed 2026-11-15, moto 5.2.5; the `Bucket`
  extension). moto has versioning, delete markers, `ListObjectVersions`,
  `DeleteObjects` (with `BypassGovernanceRetention`, which it accepts),
  multipart uploads, and refuses `DeleteBucket` with `BucketNotEmpty`, as
  AWS does. Not modelled: Object Lock refusing a delete (unit-tested
  instead), and paging past 1,000 versions (unit-tested). Nor that real
  S3 refuses `BypassGovernanceRetention` on a bucket without Object Lock
  (`InvalidArgument`, live run `ackx-11160411-5872`), which the extension
  then sent on every delete, so force-destroy never emptied a bucket on
  real S3; it now reads the bucket's Object Lock configuration first and
  bypasses only when Object Lock is enabled (the unit tests' fake refuses
  the header as S3 does).
- **A transit gateway's options** (probed 2026-11-23, moto 5.2.5; the
  `TransitGateway` extension, `docs/extensions.md`). moto's
  `ModifyTransitGateway` keeps whatever options it is given and
  `DescribeTransitGateways` returns them: `SecurityGroupReferencingSupport`
  and the two default route table IDs are shown end to end
  (`TestTransitGatewayExtension`). It reports no
  `SecurityGroupReferencingSupport` until one is set (the extension reads
  none as `disable`, AWS's default). Not modelled: `EncryptionSupport`
  (moto keeps the request's string and answers an empty object, with no
  `EncryptionState`, so encryption in transit is unit-tested only); that
  a gateway is `pending`, then `modifying` after a change (moto answers
  `available` at once; the waits are unit-tested); that a default route
  table belongs to the gateway (moto takes any ID); and an unknown
  gateway, which moto answers with a bare HTTP 500 (AWS:
  `InvalidTransitGatewayID.NotFound`).
- **A trail's logging and selectors** (probed 2026-11-23, moto 5.2.5; the
  `Trail` extension, `docs/extensions.md`). moto has `StartLogging`,
  `StopLogging`, `GetTrailStatus`, `PutEventSelectors` and
  `GetEventSelectors` (with `AdvancedEventSelectors`: there is no separate
  `PutAdvancedEventSelectors` in CloudTrail's API), `PutInsightSelectors`
  and `GetInsightSelectors`, and finds a trail by ARN, as AWS does. It
  differs: a new trail has no event selector (AWS gives it the default:
  all management events); putting event selectors after advanced ones
  keeps the advanced ones (AWS replaces them, so the extension would put
  again on every resync on moto); `PutInsightSelectors` appends to the
  trail's selectors instead of replacing them, and a trail without
  Insights answers an empty list (AWS: `InsightNotEnabledException`).
  `TestTrailExtension` keeps to what moto shows as AWS does; the switch
  back to event selectors and Insights turned off are unit-tested against
  a fake that answers as AWS does. A trail's bucket needs no policy on
  moto (AWS refuses `CreateTrail` without one; the test puts the
  documented one).

## 5. Candidates, ranked

**The ranking (2026-11-09)** follows the usage-ranked gap list in
`highfivelabs/krm-packages` `docs/aws.md`, section 5. That list counts which of
the most-downloaded terraform-aws-modules (Terraform Registry downloads,
2026-11-09) need something ACK lacks, and ranks the gaps by how many of the
top 25 modules need them. Candidates from this plan's earlier tables that
the catalog does not rank follow it, from rank 19.

The rules are unchanged:

- **Never wait on upstream** (section 3, "Track ACK's main", decided
  2026-11-24; this replaced "upstream first: build only what upstream has
  neither released nor has in a pull request close to merging").
  A gap with an open upstream pull request is built now, from the pull
  request's code where it works; "wait for the release" and "wait for
  #NNN" are no longer reasons to skip one. The table's older "skipped:
  close to merging" and "wait" rows are candidates again.
- **Open questions.** Skip anything blocked on an open question
  (section 9), and say so here.
- **The fake cloud.** Prove what moto can show, and list the rest as not
  proven. Where moto implements none of a kind's API, nothing could be
  proven, so it waits.

Upstream was read on 2026-11-09 with read-only `gh`: each ACK controller's
latest release and its `generator.yaml`, open pull requests, and the
`community` issues. moto support is moto's `IMPLEMENTATION_COVERAGE.md` on
its master (5.2.5 is the pin).

| Rank | Candidate | Upstream (2026-11-09) | moto | Status |
| --- | --- | --- | --- | --- |
| 1 | Lambda `Permission` (`AddPermission`/`RemovePermission`) | No PR; `community` issues #3051 and #2659 are open. lambda-controller `v1.19.0`'s `Alias.permissions` adds permissions to an alias only. | yes | built: `Permission` |
| 2 | Secrets Manager rotation on `Secret` | secretsmanager-controller PR #69 | yes | skipped: a field on an existing kind (open question 1) |
| 3 | RDS role associations | none | adds yes, removes no (section 4.4) | built: `DBRoleAssociation` |
| 4 | EC2 Auto Scaling `ScalingPolicy` and `ScheduledAction`; Application Auto Scaling `ScheduledAction` | none: autoscaling-controller `v1.5.0` has only `AutoScalingGroup`; applicationautoscaling-controller `v1.9.0` has `ScalableTarget` and `ScalingPolicy` | yes | built: `ScalingPolicy`, EC2 Auto Scaling `ScheduledAction`, Application Auto Scaling `ScheduledAction` |
| 5 | KMS `ReplicaKey` | kms-controller PR #112: open, conflicts with base, not approved; an ACK maintainer's review finds its read, update and delete act on the primary key | `ReplicateKey` yes, `UpdatePrimaryRegion` no | built: `ReplicaKey` |
| 6 | Standalone security group rules | none; ec2-controller has rule-sync fixes open (#394, #385) | yes | built (2026-11-15, question 7): Cloud Control `SecurityGroupIngress`, `SecurityGroupEgress` |
| 7 | EC2 `VPNGateway` (attachment, route propagation), `CustomerGateway` | ignored in ec2-controller `v1.23.1`'s `generator.yaml` | yes, except `EnableVgwRoutePropagation` | built: `CustomerGateway`, `VPNGateway` (attachment); route propagation not built (moto has none of it) |
| 8 | EBS `Volume`, `VolumeAttachment` | ignored in ec2-controller's `generator.yaml`; `aws-controllers-k8s/ebs-controller` is an empty scaffold for the EBS direct API (no kinds, no release) | yes | built: `Volume`, `VolumeAttachment` |
| 9 | CloudWatch Logs `MetricFilter`; CloudWatch `CompositeAlarm` | metric filters: cloudwatchlogs-controller PR #61, as a field on ACK's `LogGroup`. `CompositeAlarm`: ignored in cloudwatch-controller `v1.11.0`. | metric filters yes; `PutCompositeAlarm` no | skipped. Metric filters wait on open question 1. `CompositeAlarm`: moto has none of it. |
| 10 | EventBridge Scheduler `Schedule` and `ScheduleGroup`; EventBridge `Connection` and `ApiDestination` | Scheduler: no controller (`community` issue #2784). `Connection` and `ApiDestination`: ignored in eventbridge-controller `v1.9.2`. | yes | `Connection` and `ApiDestination` built; Scheduler: `ScheduleGroup` and `Schedule` built, beside EventBridge's controller (open question 8, answered) |
| 11 | ECR `ReplicationConfiguration`; `RegistryPolicy`, `RegistryScanningConfiguration` | `ReplicationConfiguration`: ecr-controller PR #121, open, conflicts with base, no review, last updated 2026-10-18. The others: none. | yes (one replication rule at most) | built: `ReplicationConfiguration` (PR #121's API; rechecked 2026-11-09: still open, conflicting, no review, head `f6c7d57e`). `RegistryPolicy` and `RegistryScanningConfiguration`: **served** by Cloud Control (`ecr.cloudcontrol.aws.hfl.dev`, batch 10), proven on moto (#77, #78) |
| 12 | WAFv2 `WebACLAssociation` | none (wafv2-controller `v1.8.1`; no pull request or issue, rechecked 2026-11-09) | yes | built |
| 13 | ElastiCache `GlobalReplicationGroup` | elasticache-controller PR #237: mergeable, active 2026-11-06 | none | skipped: may be close to merging, and moto has none of it |
| 14 | Route 53 DNSSEC and `KeySigningKey`, VPC association authorization | ignored in route53-controller's `generator.yaml` | none | skipped: moto has none of it |
| 15 | IAM `GroupMembership`, `AccessKey`, `LoginProfile`, `SSHPublicKey`, account alias, password policy | none (iam-controller `v1.11.3`; PR #147 for `LoginProfile` closed; rechecked 2026-11-09) | yes | built: `UserGroupMembership`, `LoginProfile`, `SSHPublicKey`, `AccountAlias`, `AccountPasswordPolicy`; `AccessKey` (6.30; open question 10, answered) |
| 16 | EC2 `PlacementGroup` | ignored in ec2-controller's `generator.yaml` | none | skipped: moto has none of it |
| 17 | S3 `Object`, the account's public access block | none. Rechecked 2026-11-12 for the public access block: s3-controller `v1.16.0` (2026-11-10) has a bucket's `publicAccessBlock` only (a field of `Bucket`, `PutPublicAccessBlock` of S3, from its PR #56), and its two open pull requests (#252 bucket encryption defaults, #226 generated e2e tests) do not touch the account's; ACK's s3control-controller `v1.10.0` (2026-11-10; `v1.9.0` is the release on our runtime) has `AccessPoint` only, no open pull request, and no `community` issue asks for the account's block | yes (section 4.4: S3 Control's account-ID host) | the account's public access block built: `s3control.aws.hfl.dev` `PublicAccessBlock` (section 6.36). S3 `Object`: built 2026-11-23 (open question 27, answered; section 6.49) |
| 18 | EC2 `KeyPair` | ec2-controller PR #396: both reviews' changes made, main merged in 2026-11-04, mergeable | yes | skipped: close to merging; wait for the release |
| 19 | Secrets Manager resource policy (`PutResourcePolicy`) | no issue or PR | yes | **served** by Cloud Control: `secretsmanager.cloudcontrol.aws.hfl.dev` `ResourcePolicy` (batch 8, F17), proven on moto (`TestSecretResourcePolicy`) |
| 20 | RDS event subscriptions | ignored in rds-controller's `generator.yaml` | create and delete yes, modify no | **served** by Cloud Control: `rds.cloudcontrol.aws.hfl.dev` `EventSubscription` (batch 12), on the schema fake only |
| 21 | SSM `Association` | ssm-controller PR #85, conflicts with base | none | skipped: moto has none of it |
| 22 | ACM import from a Kubernetes TLS Secret | acm-controller PR #104 | | skipped: a field on an existing kind (open question 1) |
| 23 | `Role` additive policy mode | iam-controller PR #184, second commit | | skipped: changes ACK's own `Role` (open question 3) |

**The catalog's ranking, 2026-11-12.** The krm-packages repository now lists
every Terraform resource type its 40 tracked modules use
(`docs/coverage/resource-types.csv` at krm-packages `fd0be28c`, its AWS rows
all "unclassified" there, as AWS charts are not started). Each of the 321
AWS types is classified in [`docs/catalog-aws-types.csv`](catalog-aws-types.csv):
matched to a CloudFormation resource through the Terraform estimate
(`docs/coverage/inputs/terraform/terraform-resources.csv`) and then to
ACK's or our kinds (`docs/coverage/resources.csv`), and by hand where the
match is missing or wrong (sub-resources and Terraform-only types).
Counted in types (and in module uses, a type used by four modules
counting four):

| Class | Types | Module uses | Meaning |
| --- | ---: | ---: | --- |
| `ack` | 150 | 235 | an ACK kind |
| `ack-field` | 63 | 91 | a field of an ACK kind (Terraform's sub-resource, such as `aws_iam_role_policy_attachment`, `aws_route`, the `aws_s3_bucket_*` configurations, `aws_sqs_queue_policy`); a kind here would fight ACK's sync (question 1) |
| `ours` | 31 | 39 | an ACK-generated or hand-written kind of ours |
| `ours-cc` | 54 | 56 | a Cloud Control kind of ours |
| `neither` | 21 | 44 | no kind |
| `not-a-resource` | 2 | 2 | `aws_acm_certificate_validation`, `aws_kms_ciphertext` |

The table is the count of 2026-11-12. The CSV's rows are kept current;
on 2026-12-22 seven that had no kind were found served: the security group
rules, EC2 key pairs and VPN connection routes by our kinds, and EFS
replication and S3 Files synchronization by fields of ACK's `FileSystem`.

Built for it on 2026-11-12: `ec2.aws.hfl.dev` `ResourceTag`
(`aws_ec2_tag`, four modules; section 6.35, pull request #90) and Cloud
Control batch 14 (pull request #92: Glue `Registry` and `Schema`, MSK
Connect `CustomPlugin` and `WorkerConfiguration`, S3 Express
`DirectoryBucket`, S3 Tables `TablePolicy`, S3 Vectors
`VectorBucketPolicy`), and `s3control.aws.hfl.dev` `PublicAccessBlock`
(`aws_s3_account_public_access_block`; section 6.36).

The 21 left, by module uses:

| Terraform type | Modules | Why not yet |
| --- | ---: | --- |
| `aws_vpc_security_group_ingress_rule`, `aws_vpc_security_group_egress_rule` | 11 each | **built** 2026-11-15 (question 7): `ec2.cloudcontrol.aws.hfl.dev` `SecurityGroupIngress` and `SecurityGroupEgress`, proven on moto (`TestSecurityGroupRules`) |
| `aws_s3_object` | 3 | **built** 2026-11-23: `s3.aws.hfl.dev` `Object` (open question 27, answered; section 6.49) |
| `aws_security_group_rule` | 2 | served by the same two kinds (its `type` picks one) since 2026-11-15 |
| `aws_key_pair` | 1 | ec2-controller pull request #396 (upstream first) |
| `aws_elasticache_global_replication_group` | 1 | elasticache-controller pull request #237; moto has none |
| `aws_redshift_subnet_group` | 1 | ACK's redshift-controller has it merged, unreleased |
| `aws_vpn_connection_route` | 1 | beside `VPNConnection`; moto has no `CreateVpnConnectionRoute` |
| `aws_route53_vpc_association_authorization` | 1 | rank 14; moto has none |
| `aws_ram_resource_share_accepter`, `aws_opensearch_outbound_connection`, `aws_opensearch_package_association`, `aws_rds_cluster_activity_stream`, `aws_db_instance_automated_backups_replication`, `aws_spot_instance_request` | 1 each | no CloudFormation type; ACK-generated kinds, not started |
| `aws_lambda_function_recursion_config`, `aws_prometheus_workspace_configuration`, `aws_efs_replication_configuration` | 1 each | a property of a CloudFormation resource ACK's kind lacks; a field there or a kind here (question 1) |
| `aws_dsql_cluster_policy`, `aws_networkfirewall_resource_policy` | 1 each | a resource policy with no CloudFormation type; ACK-generated kinds, not started |
| `aws_s3files_synchronization_configuration` | 1 | not in the pinned CloudFormation schemas |

**The catalog's charts, 2026-11-12.** The catalog's first AWS charts
(`vpc`, `security-group`, `kms`, `s3-bucket`; catalog `docs/aws.md`
section 8) list what stops them rendering a module in one pass. Each, and
where it stands here:

| Gap | Where it belongs | Status |
| --- | --- | --- |
| `VPNGateway.spec.vpcRef`, `VPNGatewayRoutePropagation.spec.routeTableRef` | ours | **built** (2026-11-15; question 16 answered): ACK's ec2-controller `v1.23.1` is a Go module here and its `VPC`, `RouteTable`, `TransitGateway` and `Instance` are aliased in `services/ec2/apis/v1alpha1/ack_kinds.go`. `vpcRef` proven on moto; `routeTableRef` by unit tests (moto has no `EnableVgwRoutePropagation`). The charts' first `vpc` gap (`enable_vpn_gateway`, `propagate_*_route_tables_vgw`) |
| Adopting a VPC's default VPC, security group, network ACL and main route table by `vpcRef` (`aws_default_*`) | ours, four new kinds | **Built** (2026-11-15, proven on moto): `DefaultSecurityGroup` (section 6.37), `DefaultNetworkACL`, `DefaultRouteTable` and `DefaultVPC` (sections 6.39 to 6.41; ACKQ16-1). Shape: read the default object by the VPC (`DescribeSecurityGroups` with `group-name=default`, `DescribeNetworkAcls` with `default=true`, `DescribeRouteTables` with `association.main=true`, `DescribeVpcs` with `isDefault=true`), manage its rules, entries or routes, and never delete it |
| VPC Block Public Access options and exclusions; `SecurityGroupVpcAssociation` | ours | **served**, by Cloud Control kinds: `ec2.cloudcontrol.aws.hfl.dev` `VPCBlockPublicAccessOptions`, `VPCBlockPublicAccessExclusion` and `SecurityGroupVpcAssociation` (schema fake only: moto 5.2.5 has neither `CreateVpcBlockPublicAccessExclusion` nor `AssociateSecurityGroupVpc`, and AWS Emulator's Cloud Control does not reach EC2; references tested there by `TestReferences` and `TestReferencesBlockPublicAccessExclusion`). **With references** since 2026-11-12 (`docs/cloudcontrol.md` section 12, item 4): `VPCBlockPublicAccessExclusion.spec.vpcRef` and `subnetRef` (ACK's `VPC`, `Subnet`), `SecurityGroupVpcAssociation.spec.groupRef` and `vpcRef` (ACK's `SecurityGroup`, `VPC`), so a chart wires them in one render. The charts' `upstream/aws-kinds.yaml` can map them |
| An Elastic IP associated with an instance (`AssociateAddress`; the `ec2-instance` chart's `create_eip`) | ours | **served** by `ec2.cloudcontrol.aws.hfl.dev` `EIPAssociation`, **proven on moto** since 2026-11-12 (`TestEIPAssociation`: a moto backend over `AssociateAddress`, `DescribeAddresses`, `DisassociateAddress`; both references resolved from ACK stand-ins; on AWS Emulator 1.0.338 it fails as every moto-proven Cloud Control kind does, its Cloud Control keeping the type in its own store, `docs/aws-emulator.md`), with `allocationRef` (ACK's `ElasticIPAddress`), `instanceRef` (ACK's `Instance`) and `networkInterfaceRef` (our `NetworkInterface`) since 2026-11-12. ACK's ec2-controller has no association kind (checked at `v1.23.1` and `v1.24.0`); its `ElasticIPAddress` has no instance field |
| S3 directory buckets | ours | **served** by `s3express.cloudcontrol.aws.hfl.dev` `DirectoryBucket` (batch 14) |
| `aws_s3_account_public_access_block` | ours | **built**: `s3control.aws.hfl.dev` `PublicAccessBlock`, a new `s3control` service here, generated from `PutPublicAccessBlock`, `GetPublicAccessBlock` and `DeletePublicAccessBlock` (an account singleton, as `AccountPasswordPolicy`; section 6.36). The charts' `upstream/aws-kinds.yaml` can map it |
| KMS `ExternalKey`, `ReplicaExternalKey` (`ImportKeyMaterial`, the material from a Secret) | ours | **waits for the fake** (rechecked 2026-11-23): moto 5.2.5 has neither `GetParametersForImport` nor `ImportKeyMaterial`, so nothing of it could be proven. ACK's `Key` already makes a key with `origin: EXTERNAL`; under question 1's answer the import would be an annotation on it (`docs/extensions.md`), not a kind of ours |
| Redshift `ClusterSubnetGroup` | ACK | ACK's redshift-controller has it merged, unreleased (`cloudcontrol/excluded.yaml`) |
| `FlowLog` reference to the resource it logs; `egressOnlyInternetGatewayRef` on `RouteTable.routes`; a subnet's IPv6 block from its VPC's | ACK (fields of its kinds) | **upstream only.** ec2-controller `v1.25.0` has `FlowLog.resourceID` with no reference, and no `egressOnlyInternetGatewayRef` in a route; no open pull request or issue adds either (read-only, 2026-11-12). Not drafted: this repository opens nothing upstream (CLAUDE.md, "Never"), and has no policy that would allow it |
| `Key`: `pendingWindowInDays` on delete, `rotationPeriodInDays`, `enabled` | ACK (fields of `Key`) | **filled here** (question 1, answered; `docs/extensions.md`): `kms.aws.hfl.dev/rotation-period-in-days` and `kms.aws.hfl.dev/enabled` on ACK's own `Key`, acted on by our kms manager; the window is ACK's own annotation `kms.services.k8s.aws/pending-window-in-days`. Notes to upstream drafted (`docs/upstream-notes.md` 1 to 3) |
| `force_destroy` (emptying a bucket on delete) | ACK (a field and hook on `Bucket`) | **filled here**: `s3.aws.hfl.dev/force-destroy` on ACK's own `Bucket`, acted on by a new s3 manager beside ACK's s3-controller (`docs/extensions.md`). Note to upstream drafted (`docs/upstream-notes.md` 4) |

**Gaps on ACK's own kinds, each placed (2026-11-12).** The catalog's
`ec2-instance`, `rds`, `acm`, `kms` and `s3-bucket` charts (its
`docs/aws.md` section 8) need fields ACK's kinds lack. Nothing here
changed ACK's kinds when this was written: whether a field ACK lacks is
added by a copy of the kind in our group or by a patch was question 1.
Question 1 is answered (2026-11-13: extend here, with a note to
upstream); `docs/extensions.md` says how (an annotation in our group on
ACK's own object, acted on by our manager beside ACK's controller), which
gaps are filled (the three on `Key`, `force_destroy` on `Bucket`) and why
the others are not (most are create-time parameters of ACK's own create:
open question 23). Each gap's note to upstream is drafted in
`docs/upstream-notes.md`. Read
read-only with `gh` at the catalog's pins (ec2-controller `v1.23.1`,
rds-controller `v1.14.2`, s3-controller `v1.15.0`, kms-controller
`v1.7.0`, acm-controller `v1.11.0`, route53-controller `v1.8.0`), at each
controller's latest release (all 2026-11-10: ec2 `v1.24.0`, rds
`v1.15.0`, s3 `v1.16.0`, kms `v1.8.0`, acm `v1.12.0`, route53 `v1.9.0`;
the same fields as the pins except where said) and on `main`. None of
the CloudFormation types behind these kinds is served here as a Cloud
Control kind (`cloudcontrol/types.yaml`: a type ACK serves stays out, so
two controllers never manage one resource), so "usable today" means a
way that works without either.

| Kind | Gap | What ACK has | AWS API | Upstream | Recommended | Usable today |
| --- | --- | --- | --- | --- | --- | --- |
| ec2 `Instance` | `securityGroupRefs` | `securityGroupIDs` (IDs), `securityGroups` (names) | `RunInstances` `SecurityGroupIds` | **merged on `main`**: ec2-controller PR #406 (2026-11-11, closes community#3132); release PR #411 (`v1.25.0`) open | wait for `v1.25.0` (the upstream-first rule) and move the catalog's pin | no; with `v1.25.0` |
| ec2 `Instance` | `networkInterfaces[].groups`, `networkInterfaces[].primaryIPv6`, `enablePrimaryIPv6`, `placement.groupID`, `cpuOptions.amdSevSnp` | each in `generator.yaml`'s `ignore.field_paths` at both versions; `placement` has `groupName`; `cpuOptions` has `coreCount`, `threadsPerCore`, `nestedVirtualization` | `RunInstances` `NetworkInterfaces[].Groups`, `.PrimaryIpv6`, `EnablePrimaryIpv6`, `Placement.GroupId`, `CpuOptions.AmdSevSnp` | community#2765 (groups on network interfaces, open, 2026-09-21); nothing for the other four | one upstream change: take the four paths off `ignore`, with a `references` to `SecurityGroup` on `groups` as #406 did for the instance | `placement.groupName` for a placement group (our `ec2.cloudcontrol.aws.hfl.dev` `PlacementGroup` makes one); the rest no |
| ours: ec2 `VolumeAttachment`, `Volume` | `instanceRef`; a volume's Availability Zone from an instance | `instanceID` (required ID), `volumeID`/`volumeRef`; `Volume.availabilityZone` a plain string | `AttachVolume` `InstanceId`; `CreateVolume` `AvailabilityZone` | ours | the generator's `references` to ACK's `Instance` (`Status.InstanceID`; `Spec.Placement.AvailabilityZone`, which ACK's read fills from `DescribeInstances`), once question 16 adds ec2-controller as a module | **yes** (2026-11-15): `VolumeAttachment.spec.instanceRef` and `Volume.spec.availabilityZoneRef`, both proven on moto |
| rds `DBInstance` | Active Directory domain | `domain`, `domainIAMRoleName`; `DomainFqdn`, `DomainOu`, `DomainAuthSecretArn`, `DomainDnsIps` in `ignore.field_paths` (on create and both restores) | `CreateDBInstance` `Domain*` | none | upstream: take them off `ignore` (`domainAuthSecretARN` with a reference to ACK's `Secret`) | AWS-managed AD only (`domain`, `domainIAMRoleName`) |
| rds `DBInstance` | point-in-time restore | restores from a snapshot (`dbSnapshotIdentifier`, a custom create calling `RestoreDBInstanceFromDBSnapshot`); `sourceDBInstanceIdentifier` means a read replica (`CreateDBInstanceReadReplica`); `DBCluster` has point-in-time restore (`restoreToTime`, `useLatestRestorableTime`) | `RestoreDBInstanceToPointInTime` `SourceDBInstanceIdentifier`, `SourceDbiResourceId`, `RestoreTime`, `UseLatestRestorableTime` | none (community#1665 was the cluster's, closed when it shipped) | upstream: a branch of the custom create, as `DBCluster`'s, chosen by `restoreTime` or `useLatestRestorableTime` (not by `sourceDBInstanceIdentifier`, which already means a replica) | no |
| rds `DBInstance` | restore from S3 | none | `RestoreDBInstanceFromS3` `S3BucketName`, `S3Prefix`, `S3IngestionRoleArn`, `SourceEngine`, `SourceEngineVersion` | none | upstream: the same shape as the point-in-time branch | no |
| rds | blue/green deployments | `BlueGreenDeployment` in `ignore.resource_names` | `CreateBlueGreenDeployment`, `SwitchoverBlueGreenDeployment`, `DeleteBlueGreenDeployment` | community#1992 (open, 2026-05-14) | a kind of its own (upstream per #1992, or here after question 1's rule): an operation with a switchover, not a field of `DBInstance`; no CloudFormation type | no |
| acm `Certificate` | synced only once `ISSUED` | no `synced` block for `Certificate` (only `AcmeEndpoint`, `AcmeDomainValidation`): `ACK.ResourceSynced` is true while `status.status` is `PENDING_VALIDATION` | `DescribeCertificate` `Certificate.Status` | none | upstream: `synced: when: [{path: Status.Status, in: [ISSUED]}]`, opt-in so current users are not held; if declined, a small `CertificateValidation` kind here (`certificateRef`, ready when `ISSUED`; Terraform's `aws_acm_certificate_validation`) | no |
| acm `Certificate` | `validationMethod` (`EMAIL`) | `RequestCertificateInput.ValidationMethod` in `ignore.field_paths`; the create hook sets `DNS` ("We only support DNS-based validation") | `RequestCertificate` `ValidationMethod`, `DomainValidationOptions[].ValidationDomain` | none | upstream: off `ignore`, the hook defaulting to `DNS` | no |
| route53 `RecordSet` | overwrite on create (`UPSERT`; Terraform's `allow_overwrite`) | create sends `CREATE` (`sdk_create_post_build_request`), update `UPSERT` (`customUpdateRecordSet`); no field | `ChangeResourceRecordSets` `Changes[].Action` | none; adoption of an existing record by `adoption-fields` is broken until route53-controller PR #121 (open, 2026-10-14; community#2981) | upstream: a spec field (`allowOverwrite`) switching the create to `UPSERT`; meanwhile ACK's `adopt-or-create` annotation, once #121 lands, is the way to take over a record | no (`adopt-or-create` after #121) |
| kms `Key` | deletion window | the annotation `kms.services.k8s.aws/pending-window-in-days` (default 7; `status.pendingDeletionWindowInDays`) | `ScheduleKeyDeletion` `PendingWindowInDays` | community#1787 (immediate delete, open) | the annotation: the chart sets `deletion_window_in_days` on it; a spec field upstream is optional | **yes**, the annotation (proven with ACK's kms-controller on moto, `TestKeyExtension`) |
| kms `Key` | `rotationPeriodInDays` | `enableKeyRotation` (`EnableKeyRotation`/`DisableKeyRotation` in a hook), no period | `EnableKeyRotation` `RotationPeriodInDays` (90 to 2,560) | none | upstream: the field, passed in the existing call | **yes**, `kms.aws.hfl.dev/rotation-period-in-days` (2026-11-15, `docs/extensions.md`) |
| kms `Key` | `enabled` | `status.enabled` only | `EnableKey`, `DisableKey` | none | upstream: a spec field with a hook | **yes**, `kms.aws.hfl.dev/enabled` (2026-11-15) |
| s3 `Bucket` | empty the bucket on delete (`force_destroy`) | `DeleteBucket` only (no delete hook); a bucket with objects fails `BucketNotEmpty` and retries | `ListObjectVersions`, `ListMultipartUploads`, `DeleteObjects` (1,000 a call), `AbortMultipartUpload`, then `DeleteBucket`; Object Lock needs `BypassGovernanceRetention` | community#1393 (closed as stale, 2025-09-16, no pull request) | upstream: a field or annotation and an `sdk_delete_pre_build_request` hook that empties the bucket | **yes**, `s3.aws.hfl.dev/force-destroy` (2026-11-15) |

So of the 14, four are usable today (the KMS deletion window by ACK's
annotation; since 2026-11-15 the rotation period, `enabled` and
`force_destroy` by our annotations, `docs/extensions.md`) and one lands
with the next ec2-controller release (`securityGroupRefs`); one is ours
and is built (question 16); the other eight are create-time parameters,
a condition or a kind of ACK's that an annotation beside ACK cannot
fill (`docs/extensions.md`, "Not filled here"; open question 23). This
repository opens nothing upstream (CLAUDE.md), so each note is drafted in
`docs/upstream-notes.md` for a person to file.


**The foundation queue, rechecked 2026-11-23** (`docs/coverage/foundation.md`;
upstream read-only with `git ls-remote` and shallow clones of each
controller's `main`, as `gh` had no token that day; an open pull request
is one with a `refs/pull/<n>/merge` ref). Every platform-foundation
resource with no coverage is either built as a field of another kind,
excluded with its reason (`cloudcontrol/excluded.yaml`), or waits:

- **EC2 `TransitGateway`'s options** (F04; four of its 15 attributes):
  **built**, as annotations on ACK's own `TransitGateway`
  (`docs/extensions.md`): `securityGroupReferencingSupport`,
  `encryptionSupport` and the association and propagation default route
  tables, with `ModifyTransitGateway`. ec2-controller (`v1.25.1`, and
  `main` at `de423fc`, 2026-11-20) ignores the first on create and
  updates tags only. Proven on moto except encryption (section 4.4);
  `docs/upstream-notes.md` note 17.
- **EC2 `VPNConnectionRoute`** (F05): already ours, as
  `VPNConnection.spec.staticRoutes` (`CreateVpnConnectionRoute`,
  `DeleteVpnConnectionRoute`, synced exclusively, section 6.32). A kind
  for one route would fight that field, so none is built; the coverage
  research records it as inline (`hack/coverage/foundation.yaml`).
- **Route 53 `VPCAssociation`** (F08, a private hosted zone in a second
  VPC): **upstream has it.** route53-controller `v1.9.0` (2026-11-10)
  has `HostedZone.spec.vpcs`, a list synced with
  `AssociateVPCWithHostedZone` and `DisassociateVPCFromHostedZone`
  (`syncVPCAssociations`), so no kind is built here. The cross-account
  `VPCAssociationAuthorization` is still in its `ignore.resource_names`
  and moto 5.2.5 has none of it: it waits (rank 14).
- **KMS external key material**: waits for the fake (the table above).
- **EC2 `KeyPair`**: ec2-controller pull request #396 is still open
  (head `91d99b7a`), and `main` still ignores `KeyPair`: wait.
- **Network Manager** (F13): networkmanager-controller pull requests #3,
  #4 and #16 are still open and the controller has no release: wait.
- **Secrets Manager rotation** (F17): secretsmanager-controller pull
  request #69 is still open: wait.
- **Route 53 Resolver endpoint protocols, preferred instance type and
  IPv6 internet access** (F09): route53resolver-controller `v1.12.0` and
  `main` still ignore them on create. `UpdateResolverEndpoint` takes
  `Protocols` after the create, so an annotation could fill it, but
  moto 5.2.5's `UpdateResolverEndpoint` changes the name only, and the
  annotation needs a route53resolver manager here (a new service beside
  ACK's controller): it waits for a chart that needs it.
- **EKS `Nodegroup` and `Cluster`** (the largest uncovered shares after
  CloudTrail's `Trail`): wait on the SDK move (`docs/extensions.md`, the
  eks chart's table). **CloudTrail `Trail`**: open question 26, answered
  the same day and built (the `Trail` extension).

**Security-adjacent and application, rechecked 2026-11-23** (the same
way). Every provisionable gap type with an accepted CRD and no exclusion
is now a Cloud Control kind: batch 17 added the last three, MSK
`Replicator` and `Channel` and OpenSearch Service `Application`
(application; schema fake only). What is left with no kind is excluded
with its reason, not provisionable (WAF and WAF Regional Classic, the
EC2-Classic security groups of RDS, ElastiCache and Redshift, CloudFront
`StreamingDistribution`, CloudWatch `AnomalyDetector`, ELB
`ListenerCertificate` and Lake Formation `DataLakeSettings` (built
2026-12-23 without Cloud Control, sections 6.53 and 6.54), SNS `TopicPolicy`, SQS `QueuePolicy`), or waits:

- **Fields of ACK's kinds** (Secrets Manager `Secret`'s
  `GenerateSecretString`, WAFv2's newer rule statements, Network
  Firewall's newer `Firewall` fields, ACM's validation method, DynamoDB,
  ECS, Lambda and the rest of the application tier's partial rows): most
  are fields of a newer AWS model than ACK's controllers are generated
  from, or create-time parameters (open question 23), and many of the
  rest are the coverage matcher's shape differences, not gaps. Those an
  annotation could set after ACK's create need a manager here for a
  service there is none for, and the ones checked have no moto support:
  Lambda's `RecursiveLoop` (`PutFunctionRecursionConfig`, the catalog's
  `aws_lambda_function_recursion_config`), EFS replication
  (`CreateReplicationConfiguration`), Route 53 Resolver endpoint
  protocols. Each waits for a chart that needs it, and then for moto or a
  live run.
- **The catalog's Terraform types with no kind** (the table above):
  `aws_dsql_cluster_policy` is ACK's (dsql-controller `v1.5.0`'s
  `Cluster.spec.policy`); `aws_spot_instance_request` is served by ACK's
  `Instance.spec.instanceMarketOptions` (a spot instance by
  `RunInstances`, AWS's recommended way); the RAM resource share
  accepter, OpenSearch outbound connections and package associations,
  RDS activity streams and automated backup replication, and the Network
  Firewall resource policy have no moto support (moto 5.2.5 has none of
  their calls): they wait.

**The Upjet gap list, worked 2026-11-28** (HFL-699;
`docs/coverage/upjet-gaps.csv`, 112 rows at main `75fb6d6`: API
resources Upjet has a resource for and nothing here serves). Upstream
read-only the same day with `git ls-remote` and shallow clones, as `gh`
could not read ACK's repositories from the session. What each row
became, by the list's rank on that day:

- **Network Manager, ranks 4 to 7, 13 to 18 and 21 to 23: built**, as
  Cloud Control kinds (batch 18, `networkmanager.cloudcontrol.aws.hfl.dev`,
  16 types: the 13 ranked rows and `ConnectPeer`,
  `CoreNetworkPrefixListAssociation` and `DirectConnectGatewayAttachment`).
  networkmanager-controller has no release; its `main` (`0ecd0e6`,
  2026-11-10) has `GlobalNetwork` only, and pull requests #3 (head
  `890a055`), #4 (`d77ae50`) and #16 (`f8d4f6c`, 2026-11-27) are still open,
  so section 3's rule (2026-11-24: "Network Manager (F13: #3, #4, #16,
  through Cloud Control)") applies. The generator wired the Upjet slice's
  references (`globalNetworkIdRef` and the rest, two kinds more with a
  reference field); none of the `secrets:` candidates the batch tool
  printed (`RoutingPolicyLabel`, `CoreNetworkAddress`, `SubnetArn`) is a
  secret. On the schema fake only: `TestEveryKindOnSchemaFake`, and 11
  Upjet hand examples in `TestUpjetExamples` (6 more are listed in
  `cloudcontrol/zz_generated.upjet.md` as ones the kind cannot express).
  moto 5.2.5's `networkmanager` has 18 of 97 operations (create, get and
  delete for core networks, sites, links and devices; create and
  describe for global networks, with no delete; no updates), so a moto
  backend could prove sites, links, devices and core networks but not a
  global network's delete: not written. They retire when ACK releases
  the controller (section 3). The coverage tool's gap list now also drops
  a resource this run's `resources.csv` serves, since the slice's join is
  frozen at factory's fold.
- **EC2 `KeyPair`, rank 12:** ec2-controller pull request #396 is still
  open (head `91d99b7a`, 2026-11-13) and `main` (`de423fc`) still ignores
  `KeyPair`: built here from the pull request's code, ACK-generated in
  `services/ec2` (section 6.50).
- **Ranks 1 to 3, 8 to 11, 19 and 20** (EC2 `SpotFleet`, `CarrierGateway`
  and `EC2Fleet`, Direct Connect's private, public and transit virtual
  interfaces, EC2 `Host`, the two Outposts local gateway types): excluded
  as not foundation (`cloudcontrol/excluded.yaml`), though Upjet ranks
  them tier 1 and tests them. Open question 28.
- **Flagged as likely mapping slips** (ranks 24, 67, 79, 80, 105, 106, 107
  and 112): skipped; krm-packages pull request #270 fixes the catalog
  mapping they come from.
- **Fields of ACK's kinds** (ranks 25, 27, 29, 31, 39, 45, 46 and 108 to
  111): already excluded or marked inline, each with the kind and field.
- **Wait for a new ACK-generated service here, from upstream code**
  (section 3): Redshift (ranks 26, 28, 34 to 38, 43, 44 and 48;
  redshift-controller has no release, `main` `d0d8755` has
  `ClusterSubnetGroup`, pull request #6 is open), SSM `Association`
  (ssm-controller #85), Bedrock `KnowledgeBase` (bedrockagent-controller
  #31), Kinesis `StreamConsumer` (#93), FSx `DataRepositoryAssociation`
  (#8) and OpenSearch Serverless `SecurityConfig` (#48); ElastiCache
  `GlobalReplicationGroup` (elasticache-controller #237, head `25ab233`)
  can go in the existing `services/elasticache`. Each is a pull request
  of its own; none was started in this round. Read for size the same
  day: elasticache-controller #237 is 42 files and about 6,500 lines
  (a 725-line `hooks.go`, and changes to `ReplicationGroup`, which our
  fixed copy of section 6.47 would have to take too), and moto 5.2.5 has
  none of ElastiCache's global datastore calls, so it would be proven by
  unit tests and a live run only.
- **End of support or deprecated by AWS:** Inspector Classic (ranks 33, 41,
  42), `LaunchConfiguration` (40), WAF and WAF Regional Classic (49 to
  65), Redshift's EC2-Classic `ClusterSecurityGroup` (47), App Mesh,
  QLDB, MediaStore, Pinpoint and the Glue development endpoint (83, 84,
  86 to 91, 94 to 104): no kind.
- **Not provisionable through Cloud Control and not deprecated:** Lake
  Formation `Permissions` (81) and MediaLive `Channel` (82). `Permissions`
  is the older form of `PrincipalPermissions`, which is served and has every
  setting of it, so it is recorded as no kind of its own (2026-12-23).
  `Channel` is an ACK-generated candidate for a later round (no ACK
  controller for the service). Lake Formation `DataLakeSettings` (85) is
  built (section 6.54), and so are Pinpoint's app, push channels, event
  stream and push template, then its SMS, voice and email kinds (section
  6.55). Its `ApplicationSettings` stays an open gap.
- **A CRD that is not clean** (of ranks 68 to 93, still unserved:
  `CloudFormation::Stack`; `EMR::Cluster` and `Lex::Bot` are built, sections
  6.51f and 6.51g): preserve-unknown
  nodes or skipped CEL rules in `cloudcontrol/readiness.csv`, which the
  batch tool refuses; a gap of the generator, not of the type.

Built before this ranking:

- `RolePolicyAttachment`: iam-controller PR #184.
- `OptionGroup`: rds-controller PR #257.
- `DBProxyTarget`: new.

**`DBRoleAssociation` came next on 2026-11-08** for these reasons:

- the old ranks 3 to 5 waited on open question 1 or would have changed
  ACK's own `Role`;
- rank 6 was marked "not an application-stack need";
- rank 7 may be close to merging;
- table (b) marked RDS role associations "next".

The upstream recheck that day found:

- rds-controller `v1.14.2` with nothing after it on `main`;
- no code, issue or pull request covering `AddRoleToDB*`.

**Database users and roles have no AWS API.** On Google Cloud the Cloud
SQL Admin API manages them (gaps-gcp's `SQLUser.databaseRoles`). On AWS
they are SQL inside the database, so they are out of scope for a
controller of AWS APIs. Open question 2.

## 6. The kinds built

### 6.1 `iam.aws.hfl.dev` `RolePolicyAttachment`

Copied from PR #184's hand-written resource. The changes:

- our module path and API group;
- `roleRef` and `policyRef` resolve to ACK's own `Role` and `Policy`
  (`iam.services.k8s.aws`, from ACK's module) instead of kinds in the same
  module;
- RBAC markers to read them.

**Do not use it on a role managed by an ACK `Role` that lists
`spec.policies`.** ACK's `Role` treats `spec.policies` as the whole set,
read from `ListAttachedRolePolicies`. On its next update it detaches any
policy not listed, including ours, and ours re-attaches on the next
resync (ACK iam-controller `v1.11.3`, `pkg/resource/role/hooks.go`,
`syncManagedPolicies`). PR #184's second commit adds an additive mode to
ACK's `Role` for exactly this case. Until that ships, the kind is for
roles ACK does not manage. The `roleRef` test shows that references
resolve; ACK's iam-controller does not run in it. Open question 3.

**Refused** (2026-11-15, open question 3, item ACKQ7-1): a `roleRef` to
an ACK `Role` whose `spec.policies` is not empty goes `ACK.Terminal`
before IAM is asked anything, the message naming the Role and the field
("Role default/app lists spec.policies, which it syncs as a whole: this
RolePolicyAttachment would be undone at that object's next sync. Add the
entry to that list instead, or empty the list to keep this
RolePolicyAttachment"), whether or not the Role has synced. A plain
`roleName` is not checked, as for the Cloud Control rule kinds: the role's
owner may be in another namespace, cluster or tool, and the two
rule-beside-owner kinds behave alike. Every field is immutable and a
terminal object is not resynced, so once the Role's list is emptied the
object is made again (deleted and recreated); deleting a refused object
detaches nothing. Changes to the copied files: `references.go`
(`resolveReferenceForRole`), `resource.go` (the `conflict` field),
`manager.go` (`ReadOne` refuses). Proven on moto
(`TestRolePolicyAttachment`, "refused beside an ACK Role that lists
policies": ACK's `Role` as a stand-in, the refusal and its message,
nothing attached, then attached once the list is emptied and the object
recreated).

### 6.2 `rds.aws.hfl.dev` `OptionGroup`

Generated from PR #257's `generator.yaml` entry and hook templates, with
its `hooks.go`, `hooks_test.go` and tag helpers (`pkg/util/tags.go`)
copied; the import paths are the only change. The PR's hook tests pass
against our regenerated code. Behaviour, as upstream wrote it:

- **Create.** `CreateOptionGroup` takes no options, so the group is
  created, marked not synced, and the options added on the next pass
  through `ModifyOptionGroup` `OptionsToInclude`.
- **Update.** An option removed from the spec goes through
  `OptionsToRemove`.
- **Immutable fields.** Engine, major version and description are
  immutable (a CEL rule in the CRD).
- **Tags** are synced separately.

One change of ours (2026-11-11): the **read** names the group only.
The PR's generated `DescribeOptionGroups` request sets every input field
the spec has, so it sent `OptionGroupName` with `EngineName` and
`MajorEngineVersion`. AWS's API reference says `OptionGroupName` "can't
be supplied together with EngineName or MajorEngineVersion"; moto
accepts it, aws-emulator refuses it (`docs/aws-emulator.md`). A
`sdk_read_many_post_build_request` hook (`describeByNameOnly`,
`option_group/read.go`) clears the two engine filters when the name is
set; the engine is still read back from the reply.
`TestReadNamesTheGroupOnly` checks the request against an endpoint that
refuses the combination as AWS documents. Upstream's PR #257 (head
`32c3cb23`, still open) has the same bug.

### 6.3 `rds.aws.hfl.dev` `DBProxyTarget`

New. The spec names:

- one proxy (`dbProxyName` or `dbProxyRef`);
- the target group (`default`, the only one RDS Proxy has);
- exactly one instance or cluster (or a reference to ACK's `DBInstance`
  or `DBCluster`).

A CEL rule in the CRD enforces "exactly one", and every field is
immutable.

- **Create** is `RegisterDBProxyTargets`.
- **Read** is `DescribeDBProxyTargets`, filtered to this registration:
  - an instance's `RDS_INSTANCE` target;
  - a cluster's `TRACKED_CLUSTER` target and the member instances RDS
    reports with its `TrackedClusterId`.
- **Delete** is `DeregisterDBProxyTargets`. A proxy or target already
  gone counts as deleted.
- **Status** carries each target's endpoint, port, role, type and health.
- **Synced only when every target is AVAILABLE.** `IsSynced` decides,
  because the manager leaves `ACK.ResourceSynced` to the runtime, as
  ACK's generated kinds do. The runtime requeues until then.

RDS has no ARN for a target, so `status.ackResourceMetadata.arn` is the
target group's ARN form with the resource appended. It is an identifier,
never sent to AWS.

### 6.4 `rds.aws.hfl.dev` `DBRoleAssociation`

New: no ACK code, issue or pull request covers it (section 5). ACK's
`DBCluster` and `DBInstance` report `status.associatedRoles` but cannot
add one, so Aurora cannot read from or write to S3 or call Lambda, and
RDS for PostgreSQL, SQL Server and Oracle cannot use their S3
integrations, without a step outside Kubernetes. Hand-written, with the
skeleton copied from PR #184 as `DBProxyTarget`'s is.

One kind covers both databases, as `DBProxyTarget` does, because the two
APIs take the same three things. The spec names:

- exactly one cluster or instance (`dbClusterIdentifier`,
  `dbInstanceIdentifier`, or a reference to ACK's `DBCluster` or
  `DBInstance`);
- exactly one role (`roleARN`, or `roleRef` to ACK's
  `iam.services.k8s.aws` `Role`, read from its
  `status.ackResourceMetadata.arn`);
- the feature (`featureName`: `s3Import`, `s3Export`, `Lambda`,
  `S3_INTEGRATION`, ...), which RDS requires for an instance and Aurora
  MySQL leaves out for a cluster.

CEL rules in the CRD enforce both "exactly one" rules and the instance's
feature, and every field is immutable.

- **Create** is `AddRoleToDBCluster` or `AddRoleToDBInstance`.
- **Read** is `DescribeDBClusters` or `DescribeDBInstances`, keeping the
  entry of `AssociatedRoles` with this role and this feature: RDS
  identifies an association by both, since one role may serve two
  features of one database. A database that does not exist has no
  association.
- **Delete** is `RemoveRoleFromDBCluster` or `RemoveRoleFromDBInstance`.
  An association or database already gone counts as deleted.
- **Status** carries RDS's state, `PENDING`, `ACTIVE` or `INVALID`.
- **Synced only when `ACTIVE`.** `INVALID` (RDS cannot assume the role)
  is not terminal: fixing the role's trust policy can mend it, and the
  runtime requeues.
- **Terminal faults:** an association that already exists for this
  database with another role or feature, and the per-database role
  quota.

RDS has no ARN for an association, so `status.ackResourceMetadata.arn` is
the database's ARN form with the role and feature appended. It is an
identifier, never sent to AWS.

**It does not fight ACK.** ACK's `DBCluster` and `DBInstance` read
`AssociatedRoles` into status and never call `RemoveRoleFrom...`
(rds-controller `v1.14.2`), so unlike `RolePolicyAttachment` beside an
ACK `Role` (section 6.1), there is no tug of war. If ACK later adds
`associatedRoles` to `DBCluster`'s spec as the whole set, that changes,
and retiring this kind would mean moving each association into that
field rather than adopting a kind.

### 6.5 `lambda.aws.hfl.dev` `Permission`

New: no ACK kind or pull request adds it. `community` issues #3051 and
#2659 ask for it. ACK's lambda-controller `v1.19.0` has permissions only
inside an `Alias`, as `spec.permissions`, which ACK treats as the alias's
whole policy. A function's own policy, the one S3 notifications, an ALB
target group, EventBridge rules and SNS subscriptions need, has no kind.

The calls, and the reading of a policy statement back into the fields of
ACK's `AddPermissionInput`, are copied from ACK's `Alias`
(`pkg/resource/alias/hooks.go`). One change: the policy is parsed with
`encoding/json` instead of `github.com/micahhausler/aws-iam-policy`, so
there is no new dependency.

The spec names:
- the function (`functionName`, or `functionRef` to ACK's `Function`);
- optionally a version or alias (`qualifier`);
- the statement's `statementID`, `action` and `principal`;
- optionally `sourceARN` (or `targetGroupRef`, below), `sourceAccount`,
  `eventSourceToken`, `principalOrgID` and `functionURLAuthType`.

**`targetGroupRef`** (2026-11-16; the catalog's alb chart refused its
Lambda permissions for want of it, krm-packages PR #234): ACK's elbv2
`TargetGroup` (elbv2-controller `v1.9.0`, a Go module here for its API
types, `UPSTREAM.md`), whose `status.ackResourceMetadata.arn` fills
`sourceARN` once the target group is synced, the way ACK's generated
references resolve. Give it or `sourceARN`, never both (the CRD refuses
both, and so does the resolver); it cannot be added, removed or changed
once set. The manager's ClusterRole reads `targetgroups`. **Proven on
moto** (`TestPermission`, "targetGroupRef fills the source ARN"): nothing
is added while the target group is not synced; then the statement's
`AWS:SourceArn` is the target group's ARN, the stored spec keeps only the
reference, and the delete removes the statement. The `TargetGroup` is a
stand-in object with its status set by the test (elbv2-controller does
not run there), as for `functionRef`.

Lambda cannot change a statement, so every field is immutable.

- **Create** is `AddPermission`.
- **Read** is `GetPolicy`, keeping the statement with this ID:
  - no function, no policy or no such statement reads as not found;
  - a statement removed outside Kubernetes is added again;
  - a field the spec sets is kept as written, because AWS stores some in
    a normal form (an account ID as its root ARN);
  - an unset field is filled from the statement, as adoption needs.
- **Delete** is `RemovePermission`. A statement or function already gone
  counts as removed.
- **Status** carries the statement as Lambda stores it.
- **Terminal faults:** a statement Lambda refuses
  (`InvalidParameterValueException`) and a full policy
  (`PolicyLengthExceededException`). A function that does not exist yet,
  and a concurrent policy change (`ResourceConflictException`), are
  retried.

**Do not point it at an alias that an ACK `Alias` manages.** ACK's
`Alias` reads the alias's whole policy and removes every statement its
`spec.permissions` does not list, even when the list is empty
(`syncPermissions`, `comparePermissions`). Use `Alias.spec.permissions`
there. ACK's `Function` and `Version` manage no policy, so a statement
on a function or version stands alone. This is the same tug of war as
open questions 3 and 7, documented here as section 6.1 documents its own.

### 6.6 `autoscaling.aws.hfl.dev` `ScalingPolicy`

An EC2 Auto Scaling group's scaling policy: target tracking, step, simple
or predictive. ACK's autoscaling-controller `v1.5.0` has only
`AutoScalingGroup`, and a group without policies does not scale. No pull
request adds policies.

**Generated** by ACK's generator. `services/autoscaling/generator.yaml`
maps three operations to the resource, the way ACK's
applicationautoscaling-controller `v1.9.0` generates its own
`ScalingPolicy` from a Put operation:

- `PutScalingPolicy` creates and updates;
- `DescribePolicies` reads;
- `DeletePolicy` deletes.

Two hook templates are written here:

- one asks `DescribePolicies` for the one policy by name;
- one reads an empty predictive scaling configuration as none.

The policy name and group are immutable. Every other field is updated by
putting the policy again.

**Server defaults are no drift.** A field the spec leaves unset takes
the server's value before comparing. These fields are:

- policy type;
- enabled;
- metric aggregation type;
- cooldown;
- instance warmup;
- target tracking's `disableScaleIn`.

This is `custom_delta.go`, copied from ACK's applicationautoscaling-controller
(`scalable_target/custom_delta.go`), which handles its own defaults the
same way. ACK's late initialization cannot do this. The server reports
each of these fields for some policy types only, so the late
initialization would wait forever for the rest. The first end-to-end run
failed exactly so: "Late initialization did not complete", and never
synced. `status.alarms` lists the CloudWatch alarms a
target-tracking policy creates. Tags do not apply.

**Not built: a reference to ACK's `AutoScalingGroup`.** The generator
writes a reference to a kind of the same service with ACK's import path,
`github.com/aws-controllers-k8s/autoscaling-controller/`.
`hack/generate.sh` rewrites that path to ours, because ACK's templates
hard-code it for the generated packages. So a generated kind cannot
reference ACK's kind of its own service. The group is named by
`autoScalingGroupName`, and section 8 tracks the reference.

### 6.7 `autoscaling.aws.hfl.dev` `ScheduledAction`

A scheduled change of an EC2 Auto Scaling group's minimum, maximum or
desired capacity: once at a start time, or on a cron recurrence in a
time zone. ACK's autoscaling-controller `v1.5.0` has none, and no pull
request adds it.

**Generated** as `ScalingPolicy` is:

- `PutScheduledUpdateGroupAction` creates and updates;
- `DescribeScheduledActions` reads, asked for the one action by name;
- `DeleteScheduledAction` deletes.

The action name and group are immutable, and the deprecated `Time` field
is ignored.

**Server defaults are no drift.** For a recurring action, EC2 Auto
Scaling reports the next start time it computed, and it may report the
time zone it applies. `custom_delta.go`, copied from ACK's
applicationautoscaling-controller as for `ScalingPolicy`, keeps them
from reading as drift.

**A one-time action that ran is completed, not put again.** AWS deletes
a one-time action once it has run, and the object would otherwise read
as not found and be put again with a start time in the past, which AWS
refuses. A read hook (`hooks.go`) treats the action as completed when
all of these hold:

- it is one-time (a start time, no recurrence);
- its start time has passed;
- this object created it (it carries ACK's finalizer);
- EC2 Auto Scaling no longer reports it.

Completed reads as found, with the spec as written, so there is no
drift. The object is synced and Ready, with a `Completed` condition
saying when it ran, and deleting it calls nothing. An action this object
never created, a recurring one, or one not yet due is read as before: if
it is missing, it is put. Changing a completed object's start time to a
time to come puts it again.

### 6.8 `kms.aws.hfl.dev` `ReplicaKey`

A multi-Region primary KMS key's replica in another Region
(`ReplicateKey`). kms-controller pull request #112 adds the kind, but it
is not close to merging. An ACK maintainer's review found that its read,
update and delete act on the primary key.

The cause is the Region. `ReplicateKey` must be called in the primary
key's Region, so ACK's runtime gives the resource that Region's client.
The replica, though, lives in its own Region, and shares its key ID with
the primary key. The pull request sends `DescribeKey`, `PutKeyPolicy`,
the tag calls and `ScheduleKeyDeletion` to the primary key's Region by
key ID, so its delete would schedule the primary key for deletion.

**Written by hand here**, with the pull request's API, `KeyMetadata`
conversion and policy and tag calls copied, and every call on the
replica sent to a client for the replica's Region, naming the replica by
its ARN:

- **Create** is `ReplicateKey`, in the manager's Region, which is the
  primary key's.
- **Read** is `DescribeKey` of the primary key, to find the replica in
  its `MultiRegionConfiguration`. That finds a replica created before its
  status was saved. Then `DescribeKey`, `GetKeyPolicy` (only when the spec
  sets a policy) and `ListResourceTags` of the replica, in its Region. A
  replica pending deletion reads as gone.
- **Update** puts the policy and the tags (`PutKeyPolicy`, `TagResource`,
  `UntagResource`) in the replica's Region. The key, the replica Region,
  the description and `bypassPolicyLockoutSafetyCheck` are immutable. The
  policy is compared as JSON and the tags as a set.
- **Delete** is `ScheduleKeyDeletion` of the replica in its Region (its
  key ID, after checking its ARN is in that Region),
  with ACK's own `kms.services.k8s.aws/pending-window-in-days` annotation,
  as ACK's `Key` uses it.
- **Synced** once the replica is `Enabled`; a new replica is `Creating`
  until KMS has copied the key material.

**The primary key is never the target.** Two checks hold this:

- `TestDeleteNeverReachesThePrimaryRegion` runs against a stand-in that
  records the Region each call is signed for. It fails if
  `ScheduleKeyDeletion`, or any call but the primary key's `DescribeKey`,
  reaches the primary key's Region. With the pull request's behaviour
  restored, it fails.
- `TestReplicaKey` checks against moto that the primary key is `Enabled`
  and untagged after every step, delete included.

`keyRef` resolves to ACK's `Key` (`status.keyID`). The status's
`replicaKeyMetadata` and the `tags` use ACK kms-controller's own types, as
the pull request does.

### 6.9 `applicationautoscaling.aws.hfl.dev` `ScheduledAction`

A scheduled change of an Application Auto Scaling scalable target's
minimum and maximum capacity, on an `at()`, `rate()` or `cron()`
schedule in a time zone. The target can be an ECS service, a DynamoDB
table, Aurora replicas, a Lambda alias's provisioned concurrency and so
on. ACK's applicationautoscaling-controller `v1.9.0` has `ScalableTarget`
and `ScalingPolicy`, and its `generator.yaml` ignores `ScheduledAction`.
No pull request adds it.

**Generated** the way that controller generates its own Put-shaped
`ScalingPolicy`:

- `PutScheduledAction` creates and updates;
- `DescribeScheduledActions` reads (the generated request already names
  the action, resource and dimension);
- `DeleteScheduledAction` deletes.

The service namespace, resource, scalable dimension and name are
immutable. A time zone the spec leaves unset is no drift:
`custom_delta.go` is copied from the same controller, as for the EC2 Auto
Scaling kinds.

**Not built: a reference to ACK's `ScalableTarget`.** As with
`ScalingPolicy` and its group (section 6.6), a generated kind cannot
reference ACK's kind of the same service yet (section 8). The target is
named by `serviceNamespace`, `resourceID` and `scalableDimension`.

### 6.10 `ec2.aws.hfl.dev` `CustomerGateway`

The on-premises end of a site-to-site VPN: its public address, BGP ASN
and type (`ipsec.1`), or a certificate. ACK's ec2-controller `v1.23.1`
ignores it in its `generator.yaml`, and no pull request adds it.

**Generated** from `CreateCustomerGateway`, `DescribeCustomerGateways` and
`DeleteCustomerGateway`, with ACK ec2-controller's own patterns for an EC2
resource, copied from its `InternetGateway`:

- tags passed as `TagSpecifications` on create (`hooks.go`);
- tags synced with `CreateTags` and `DeleteTags` afterwards (its
  `pkg/tags`, copied with our types);
- synced when the state is `available`.

A gateway in state `deleted` reads as gone: EC2 keeps it listed for a
while. Every field but the tags is immutable, because EC2 has no call
that changes a customer gateway. `BgpAsn` is a number on create but a
string on output, so the spec keeps the value written
(`set: ignore: "from"`). The generator also names the type field
`type_`, which is kept as it is.

`services/ec2/generator.yaml` ignores the other 80 resources the
generator finds in the EC2 model.

### 6.11 `ec2.aws.hfl.dev` `VPNGateway`

The AWS end of a site-to-site VPN (a virtual private gateway), attached
to one VPC. ACK's ec2-controller `v1.23.1` ignores it, and no pull
request adds it.

**Generated** from `CreateVpnGateway`, `DescribeVpnGateways` and
`DeleteVpnGateway`. Its VPC attachment is modelled as ACK's ec2-controller
models its `InternetGateway`'s, with that controller's hooks copied:

- `spec.vpc` (from `AttachVpnGateway`'s `VpcId`) is attached after the
  create;
- a changed VPC is moved with `DetachVpnGateway` and `AttachVpnGateway`;
- the VPC is read back from the gateway's `VpcAttachments`;
- the gateway is detached before the delete, because EC2 refuses to
  delete an attached one.

Tags and readiness work as for `CustomerGateway`. The type, Amazon-side
ASN and Availability Zone are immutable.

**`vpcRef`** (2026-11-15, open question 16): `spec.vpcRef` names ACK's
`VPC` (`ec2.services.k8s.aws`, `Status.VPCID`), through a type alias of
ACK's kind (`services/ec2/apis/v1alpha1/ack_kinds.go`) with ACK's
ec2-controller `v1.23.1` as a Go module; proven on moto
(`TestVpnGateway`, "vpcRef attaches it to ACK's VPC": ACK's `VPC`
stands in for the moto VPC, the gateway is attached to it, the ID is
not written into the stored spec). Route propagation is its own kind,
`VPNGatewayRoutePropagation` (section 6.34).

**Not proven: detaching takes time on AWS.** A delete right after the
detach can be refused while the gateway is `detaching`. The runtime
retries it as a recoverable error, but moto detaches at once, so this
path is not exercised.

### 6.12 `eventbridge.aws.hfl.dev` `Connection`

An EventBridge connection: the credentials an API destination calls an
HTTP endpoint with (basic, API key or OAuth client credentials), and the
parameters added to every call. ACK's eventbridge-controller `v1.9.2`
ignores `Connection` and `ApiDestination` in its `generator.yaml`, and no
pull request adds them.

**Generated** from `CreateConnection`, `DescribeConnection`,
`UpdateConnection` and `DeleteConnection`, and synced when the
connection is `AUTHORIZED`.

**Secrets come from Kubernetes Secrets.** The password, API key and
OAuth client secret are ACK `SecretKeyReference`s (`is_secret`), read
when the connection is created or updated. EventBridge never returns
them, nor the value of an HTTP parameter marked secret. A read hook
(`hooks.go`) keeps the spec's values; without it every resync saw drift
and updated the connection. A non-secret field read back, such as a
username, an endpoint or a parameter, is still compared.

**Not proven: a changed Secret.** Changing the Kubernetes Secret's value
does not change the spec or anything the read compares. So nothing here
pushes the new value until something else in the spec changes. This was
not tested.

### 6.13 `ec2.aws.hfl.dev` `Volume`

An EBS volume. ACK's ec2-controller `v1.23.1` ignores it, and no pull
request adds it. `aws-controllers-k8s/ebs-controller` is an empty
scaffold for the EBS direct API (snapshot blocks), not for volumes.

**Generated** from `CreateVolume`, `DescribeVolumes` and `DeleteVolume`.
It needed a change to the generator: `CreateVolume` was on the
generator's list of operations whose output keeps the v1 SDK's shape
name, so the generated code called for `*ec2.Volume`, which SDK v2 does
not have. That change was our patch 0002 and is upstream
(code-generator#763).

- **Update:** `ModifyVolume` changes the size, type, IOPS, throughput and
  multi-attach; the tags are synced as for the gateways. Tags go on
  create as `TagSpecifications`. Both are copied from ec2-controller's
  `InternetGateway`.
- **Immutable:** the Availability Zone, snapshot, encryption, KMS key and
  Outpost.
- **`availabilityZoneRef`** (2026-11-15, open question 16): the
  Availability Zone read from ACK's `Instance`
  (`Spec.Placement.AvailabilityZone`, which ACK's read fills from
  `DescribeInstances`), so a volume is made beside the instance it is
  for (the catalog's `ec2-instance` chart's `ebs_volumes`). The name is
  the generator's (`<field>Ref`); it names an `Instance`, not a zone.
  Proven on moto in `TestVolumeAttachment` (the volume it attaches is
  made by this reference).
- **Server defaults are no drift.** EC2 fills in the type, IOPS,
  throughput, multi-attach and encryption, each for some volume types
  only. `custom_delta.go` keeps them from reading as drift, as for the
  Auto Scaling kinds.
- **Read:** `InvalidVolume.NotFound` is not found, and a volume
  `deleting` or `deleted` reads as gone.
- **Synced** when `available` or `in-use`.
- **No attachments in status.** `Volume.Attachments` and
  `CreateVolumeOutput.Attachments` are ignored. The attachment belongs to
  the `VolumeAttachment` kind that follows. The generator also cannot
  rename a shape, so leaving the field in would have emitted a
  `VolumeAttachment` type that clashes with that kind's name, which
  matches Terraform's `aws_volume_attachment`. `status.state` still says
  `in-use`.

**Not proven:** a modification's `modifying` and `optimizing` states,
and EBS's limit of one modification per six hours. moto applies a
change at once, and a second change within six hours is refused on AWS.

### 6.14 `ec2.aws.hfl.dev` `VolumeAttachment`

An EBS volume attached to an instance as a device: Terraform's
`aws_volume_attachment`, whose name the kind keeps. ACK's ec2-controller
`v1.23.1` has no attachment, and no pull request adds one (checked
2026-11-09).

**Hand-written** on ACK's runtime, on PR #184's skeleton, as for
`DBRoleAssociation`: `AttachVolume` and `DetachVolume` are not a create
and delete the generator reads, and there is no read of an attachment
but the volume's own (`DescribeVolumes`).

- **Spec:** `volumeID` or `volumeRef` (our `Volume`, its
  `status.volumeID`), `instanceID` and `deviceName`, all immutable. A
  volume attaches to an instance once, so the volume and instance find
  the attachment; the device is read back, and a different one is drift
  that `sdkUpdate` refuses (terminal).
- **Status:** `state`, `attachTime`, `deleteOnTermination`. Synced when
  `attached`. EC2 has no ARN for an attachment; the volume's ARN form
  with the instance appended stands in, for ACK's metadata only.
- **Read:** a missing volume, or no attachment to the instance (or a
  `detached` one), is not found, so a detach outside Kubernetes is
  attached again.
- **Delete** detaches; a volume or attachment already gone is detached.
- **Errors:** a bad parameter is terminal; a volume or instance not there
  yet, or a volume still attached elsewhere (`VolumeInUse`), is retried.
- **`instanceRef`** (2026-11-15, open question 16): ACK's `Instance`
  (`Status.InstanceID`), resolved by the hand-written `references.go`
  as ACK's generated code resolves one; exactly one of `instanceID` and
  `instanceRef` (a CEL rule on the CRD). Proven on moto in
  `TestVolumeAttachment`: ACK's `Instance` stands in for the moto
  instance, the volume is attached to it, and both or neither of the
  two fields is refused by the CRD.

**Not proven:** the `attaching` and `detaching` states lasting (moto
does both at once), `VolumeInUse` (moto does not refuse a second
attachment), and detaching from a running instance whose file system is
mounted (AWS may leave it `busy`; Terraform's `force_detach` and
`stop_instance_before_detaching` are not built).

### 6.15 `eventbridge.aws.hfl.dev` `APIDestination`

An EventBridge API destination: the HTTP endpoint, method and rate limit
a rule sends events to, through a `Connection`'s credentials. ACK's
eventbridge-controller `v1.9.2` ignores it, and no pull request adds it
(checked 2026-11-09). The generator names the kind `APIDestination`, as
ACK's own initialisms do; the AWS name is `ApiDestination`.

**Generated** from `CreateApiDestination`, `DescribeApiDestination`,
`UpdateApiDestination` and `DeleteApiDestination`, in
`services/eventbridge` beside `Connection`.

- **Reference:** `connectionRef` names our own `Connection`, and resolves
  to its ARN. The same service, so the import path is not a problem
  (§8 item 10 is about ACK's kinds).
- **Immutable:** the name.
- **Server default is no drift:** a rate limit the spec leaves out reads
  back as AWS's 300 per second (`custom_delta.go`, as for the Auto
  Scaling kinds).
- **Synced** when `ACTIVE`. **Not found:** `ResourceNotFoundException`.
- No tags: API destinations have none.

**Not proven:** AWS's default rate limit coming back from a real read
(moto returns none; the unit test feeds 300 in), and a destination whose
connection is not yet authorized (moto authorizes at once).

### 6.16 `ecr.aws.hfl.dev` `ReplicationConfiguration`

An ECR registry's replication rules: which repositories (by prefix) are
copied to which Regions and accounts. ACK's ecr-controller `v1.11.1` has
no replication. ecr-controller pull request #121 adds this kind; it is
open, conflicts with its base and has no review (rechecked 2026-11-09,
head `f6c7d57e`, last updated 2026-10-18).

**Hand-written** on ACK's runtime: the API has no create, describe or
delete of its own, only `PutReplicationConfiguration` (the whole set) and
`DescribeRegistry`.

- **From PR #121:** the API type, the behaviour and the conversions. Its
  files are marked generated, but were written by hand; here they carry a
  modified-by note instead. Its debug logging is dropped.
- **The skeleton** is PR #184's, as for our other hand-written kinds.
- **Read:** a registry with no rules reads as not found, so the runtime
  creates the configuration, and owns it.
- **Update** puts the whole set again, also when it was changed outside
  Kubernetes.
- **Delete** puts no rules.
- **The registry:** `PutReplicationConfiguration` takes no registry, so it
  acts on the manager's own. `spec.registryID`, if set, must be that
  registry, and anything else is refused (a terminal condition) before
  anything is put.
- **One per registry.** Two objects for the same registry would put their
  rules in turn; nothing stops that yet, as with ACK's other
  account-wide settings.

**Not proven:** more than one rule (moto allows one), a destination
account's registry policy (moto does not check it), and replication
itself.

### 6.17 `wafv2.aws.hfl.dev` `WebACLAssociation`

A regional web ACL associated with a resource it protects: an
Application Load Balancer, an API Gateway REST API stage, an AppSync API,
a Cognito user pool, an App Runner service or a Verified Access instance.
It is Terraform's `aws_wafv2_web_acl_association`. ACK's wafv2-controller
`v1.8.1` has `WebACL`, `RuleGroup` and `IPSet`, and no association; no
pull request or issue adds one (rechecked 2026-11-09). A CloudFront
distribution names its web ACL in its own configuration instead.

**Generated** since 2026-11-12 (it was hand-written on PR #184's
skeleton before): `AssociateWebACL` mapped as the create and the update,
`GetWebACLForResource` as the read and `DisassociateWebACL` as the
delete, in `services/wafv2/generator.yaml`, as `AccountPlacement`'s
`MoveAccount` is. The response's `WebACL` is left out of the model
(its rule statements nest without end, which the generator cannot walk);
two hooks (`hooks.go`, about 40 lines, and three one-line templates) read
its ARN and name, treat no web ACL as not found, and keep the delete off
a resource since given another web ACL. About 97% of the kind's Go
(about 1,500 lines) is now generated.

- **Spec:** `resourceARN` (immutable), and `webACLARN` or `webACLRef`
  (ACK's own `WebACL`, its `status.ackResourceMetadata.arn`, through a
  type alias, `apis/v1alpha1/ack_kinds.go`; wafv2-controller `v1.8.1` is
  a Go module here for its API types). `webACLARN` is no longer
  immutable: changing it associates the new web ACL, which replaces the
  old one. Both set is refused at reconcile (ACK's generated references
  code) rather than by the CRD.
- **Read:** `GetWebACLForResource`. No web ACL, or no resource, is not
  found, so a disassociation outside Kubernetes is associated again.
  Another web ACL put on the resource outside Kubernetes is drift, and
  the update associates the spec's again (`AssociateWebACL` replaces).
- **Delete** disassociates only if the resource still has the spec's
  web ACL; one since given another web ACL is left alone.
- **Synced** once read: an association has no pending state.
  `status.webACLName` names the web ACL. WAFv2 has no ARN for an
  association, and the generated kind sets none.
- **Errors:** a resource or web ACL not there yet is retried; a bad
  parameter or operation (a `CLOUDFRONT` web ACL, a resource WAFv2 cannot
  protect) is terminal.
- **`resourceRef`** (2026-11-16; the catalog's alb chart refused its WAF
  association for want of it, krm-packages PR #234): ACK's elbv2
  `LoadBalancer`, its `status.ackResourceMetadata.arn`, generated from
  `references` with `service_name: elbv2` in `generator.yaml` (as s3's
  `Replication.Role` names iam's `Role`; elbv2-controller `v1.9.0` is a
  Go module here, `UPSTREAM.md`). Give it or `resourceARN`. The other
  resources WAFv2 protects (an API Gateway stage, an AppSync API, a
  Cognito user pool, an App Runner service) live in other controllers
  and still take `resourceARN`. **Proven on moto** (`TestWebACLAssociation`,
  "a load balancer named by resourceRef"): nothing is associated while
  the load balancer is not synced; then the web ACL is associated with
  its ARN, the stored spec keeps only the reference, and the delete
  disassociates. **Not guarded:** ACK's generator gives `resourceRef` no
  immutability rule (the CRD has one for `resourceARN`); point a new
  object at another load balancer rather than editing `resourceRef`.

**Not proven:** another web ACL put on the resource outside Kubernetes
being replaced (moto keeps both), the delete leaving such a resource
alone, that the resource exists (moto does not check), and the
terminal errors.
### 6.18 `iam.aws.hfl.dev` `UserGroupMembership`

An IAM user's membership of a list of groups: Terraform's
`aws_iam_user_group_membership`. ACK's iam-controller `v1.11.3` has
`User` and `Group` but no membership; no pull request adds one
(rechecked 2026-11-09).

**Not exclusive (assumed; open question 9).** Only the listed groups are
added or removed. Groups the user is in for any other reason (another
object, the console, Terraform) are left alone. `status.groups`
remembers what this object put, so a group taken off the list is
removed and nothing else is.

**Hand-written** on ACK's runtime, on PR #184's skeleton: IAM has
`AddUserToGroup`, `RemoveUserFromGroup` and `ListGroupsForUser`, no
create, describe and delete of a membership.

- **Spec:** `userName` or `userRef` (ACK's `User`, its `spec.name`),
  immutable; `groups` or `groupRefs` (ACK's `Group`s), which may change.
- **Read:** the user's groups, kept to those listed or put before. The
  groups compare as a set. A user that does not exist has no membership;
  so has one never made whose groups the user is in none of. Once made,
  a membership with all its groups gone outside Kubernetes is put back.
- **Delete** takes the user out of the listed and put groups; a user,
  group or membership already gone is removed.
- **Errors:** a user or group not there yet is retried; IAM's limit of
  groups per user (`LimitExceeded`) is terminal.
- **Synced** once read. IAM has no ARN for a membership; the IAM ARN form
  with the user appended stands in, for ACK's metadata only.

**Not proven:** IAM's limit of ten groups per user (not tested), and
real AWS.
### 6.19 `iam.aws.hfl.dev` `LoginProfile`

An IAM user's console password: Terraform's `aws_iam_user_login_profile`,
with the password from a Kubernetes Secret instead of a generated one.
ACK's iam-controller `v1.11.3` has none; its pull request #147 was closed
(rechecked 2026-11-09).

**Generated** from `CreateLoginProfile`, `GetLoginProfile`,
`UpdateLoginProfile` and `DeleteLoginProfile`.

- **Spec:** `userName` (required, immutable), `password` (a
  `SecretKeyReference`, required) and `passwordResetRequired`.
- **The password is never read back** (IAM returns none), so it is no
  drift; the spec's stays. A changed Secret is not pushed until the spec
  changes, as for `Connection`.
- **Server default is no drift:** IAM reports `passwordResetRequired`
  false when the spec leaves it out (`custom_delta.go`).
- **Not found:** `NoSuchEntity`. No tags: a login profile has none.
- **No `userRef`.** ACK's `User` is in the same service, and a generated
  reference to it is the case of section 8, item 10.

**Not proven:** that the password reached IAM (no API returns it), the
account's password policy refusing a password, and a changed Secret.
### 6.20 `iam.aws.hfl.dev` `SSHPublicKey`

An IAM user's SSH public key, for AWS CodeCommit: Terraform's
`aws_iam_user_ssh_key`. ACK's iam-controller `v1.11.3` has none, and no
pull request adds one (rechecked 2026-11-09).

**Hand-written** on ACK's runtime, on PR #184's skeleton: the key is made
with `UploadSSHPublicKey`, which the generator does not read as a
create, and it is known by an ID IAM gives it.

- **Spec:** `userName` or `userRef` (ACK's `User`), and
  `sshPublicKeyBody`, both immutable; `status`, `Active` (the default) or
  `Inactive`.
- **Status:** `sshPublicKeyID` (the key's name in CodeCommit and SSH
  configuration), `fingerprint`, `uploadDate`.
- **Read:** `GetSSHPublicKey` by the ID. The body is not compared: it is
  immutable, and IAM may return it in another form. The status is, so a
  key reactivated outside Kubernetes is set back.
- **Update** sets the status (`UpdateSSHPublicKey`). **Delete** deletes
  the key; a key or user already gone is deleted.
- **Errors:** a user not there yet is retried; a malformed or duplicate
  key, or a user at IAM's limit of keys, is terminal.
- **Synced** once read. IAM has no ARN for a key; the IAM ARN form with
  the user and key ID stands in, for ACK's metadata only.

**Not proven:** IAM parsing the key (moto does not), a duplicate key
being refused, and real AWS.
### 6.21 `iam.aws.hfl.dev` `AccountAlias`

The AWS account's alias, the name in its sign-in URL: Terraform's
`aws_iam_account_alias`. ACK's iam-controller `v1.11.3` has none, and no
pull request adds one (rechecked 2026-11-09).

**Hand-written** on ACK's runtime, on PR #184's skeleton: an
account-wide setting (`CreateAccountAlias`, `ListAccountAliases`,
`DeleteAccountAlias`), not a resource the generator reads.

- **Spec:** `accountAlias`, immutable, with IAM's pattern (except the
  rule against two hyphens in a row, which a CRD pattern cannot say).
- **Read:** the account's alias. Another alias, or none, is not this
  object's: the create that follows sets it back, since a new alias
  replaces the old. A new object sets the alias even when the account
  already has it, instead of ACK's "already exists".
- **Create** of the alias the account already has (set by hand, or left
  by an object deleted with deletion-policy retain) takes it over when
  `CreateAccountAlias` answers `EntityAlreadyExists`: the create reads
  the account's alias and succeeds when it is this one (2026-11-12). The
  AWS Emulator answers so for the account's own alias; moto accepts the
  call. Before, the object went terminal (`TestAccountAlias` on the
  emulator, `docs/aws-emulator.md`). Unit tests: `create_test.go`.
- **Delete** deletes the alias only while it is still this object's.
- **One per account.** Two objects would set their aliases in turn, as
  for `ReplicationConfiguration`.
- **Errors:** an alias another account has (`EntityAlreadyExists`, and
  the account's alias is another) is terminal.

**Not proven:** an alias another account already has (moto does not
check; the unit test fakes it), what real AWS answers for the account's
own alias, and real AWS.
### 6.22 `iam.aws.hfl.dev` `AccountPasswordPolicy`

The AWS account's password policy for IAM users: Terraform's
`aws_iam_account_password_policy`. ACK's iam-controller `v1.11.3` has
none, and no pull request adds one (rechecked 2026-11-09).

**Hand-written** on ACK's runtime, on PR #184's skeleton: an
account-wide setting (`UpdateAccountPasswordPolicy`,
`GetAccountPasswordPolicy`, `DeleteAccountPasswordPolicy`), not a
resource the generator reads.

- **Spec:** the nine settings, each optional, with IAM's limits in the
  CRD. A field left out keeps IAM's default and is no drift; IAM reports
  every field.
- **Update** puts the whole policy (`UpdateAccountPasswordPolicy`
  replaces it), also when changed outside Kubernetes.
- **Delete** deletes the policy, so IAM's defaults apply.
- **One per account.** An account's existing policy is taken over by a
  new object (its first read finds nothing, so the create puts the
  policy, instead of ACK's "already exists"), and two objects would put theirs in turn, as for
  `AccountAlias`.
- **Synced** once read; `status.expirePasswords` as IAM reports it.

**Not proven:** real AWS.

### 6.23 `scheduler.aws.hfl.dev` `ScheduleGroup`

An EventBridge Scheduler schedule group. ACK has no Scheduler controller
(`community` issue #2784). The manager runs beside ACK's EventBridge
controller with its identity (open question 8, answered;
section 8, item 12).

**Generated** from `CreateScheduleGroup`, `GetScheduleGroup` and
`DeleteScheduleGroup`, in a new service, `services/scheduler`.

- **Tags:** a group has no update of its own; its tags are synced with
  `TagResource` and `UntagResource` (`customUpdate` and the tag
  comparison, copied from eventbridge-controller's `EventBus`).
  ACK's runtime adds its `services.k8s.aws/` tags, as for ACK's own
  kinds.
- **Immutable:** the name. **Not found:** `ResourceNotFoundException`.
- **The SDK client** is `service/scheduler` `v1.12.13`, the version in
  the aws-sdk-go-v2 release whose models the generator reads
  (`v1.34.0`), since no ACK controller pins one.

**Not proven:** the `DELETING` state, and that deleting a group deletes
its schedules (moto does both at once).

### 6.24 `scheduler.aws.hfl.dev` `Schedule`

An EventBridge Scheduler schedule: a cron, rate or one-time expression
that invokes a target (an SQS queue, a Lambda function, an ECS task, or
any AWS API through the universal target) as a role. ACK has no
Scheduler controller; the manager runs beside ACK's EventBridge
controller (section 6.23).

**Generated** from `CreateSchedule`, `GetSchedule`, `UpdateSchedule` and
`DeleteSchedule`.

- **Reference:** `groupRef` names our `ScheduleGroup`; without a group,
  the schedule is in `default`. A `groupRef` that does not resolve is never
  sent to AWS, which would take the request to mean `default`.
- **Immutable:** the name and the group. A `groupRef` that comes to mean
  another group is refused (`ACK.Terminal`) while the schedule is still in the
  old one, or when the new one has a schedule of that name.
- **Delete** removes the schedule in the recorded ARN, whatever `groupRef`
  means by then (`own`, `hooks.go`). With a `groupRef` and no ARN it is an
  error and nothing is deleted. So is an ARN in `default` when the spec
  names another group: before HFL-1835 a read could record that of someone
  else's schedule, and it looks the same as a group given to the spec later.
- **Update** puts the whole schedule (`UpdateSchedule` replaces it).
- **Server defaults are no drift:** the group, the time zone (UTC), the
  state (`ENABLED`), the action after completion and the target's retry
  policy (`custom_delta.go`).
- **Not found:** `ResourceNotFoundException`. No tags: a schedule has
  none.
- **The role** the schedule invokes its target as must trust
  `scheduler.amazonaws.com`, and the EventBridge controller's role needs
  `iam:PassRole` on it (section 8, item 12).

**Not proven:** that the target and role exist and the role is trusted
(moto checks none of it), a schedule running, and real AWS.

### 6.25 `organizations.aws.hfl.dev` `Policy`

An AWS Organizations policy: a service control policy, resource control
policy, tag policy, backup policy or AI services opt-out policy. This is
the first item of `docs/coverage/foundation.md` (F01), the first
priority: declare an SCP. ACK's organizations-controller `v1.7.0` has `Account`
and `OrganizationalUnit` and ignores `Policy`, `Organization` and
`GovCloudAccount`. Rechecked read-only on 2026-11-09: no release after
`v1.7.0` (2026-10-23), no open pull request (the two OU-reference pull
requests, #71 and #76, are closed), community #2884 (`Policy`,
`PolicyAttachment`, `DelegatedAdministrator`, opened 2026-05-11) has no
pull request, and #2369 (`MoveAccount`) is open. So the kinds are built
here; recheck #2884 before each of the next ones.

**Generated** from `CreatePolicy`, `DescribePolicy`, `UpdatePolicy` and
`DeletePolicy`, in a new service, `services/organizations`; every
resource ACK has is ignored in its `generator.yaml`. The SDK client is
`service/organizations` `v1.37.4`, the version in the organizations-controller
`v1.7.0` `go.mod`.

- **The response wraps the policy** in a `PolicySummary` (id, ARN, name,
  description, type) beside the `content`, so the generator cannot read
  the identifier or the spec's name, description and type back. The
  identifier is a field made `from` `Policy.PolicySummary.Id`, and
  the hooks (`hooks.go`) set the id, the ARN and the spec fields from the
  summary on create and read. `status.policySummary` keeps the whole
  summary, including `awsManaged`.
- **The document** is compared as JSON (`custom_delta.go`), so key order
  and white space are no drift. Statement order, and a string against a
  one-element list, are drift: AWS keeps the text as given, and the
  comparison does not normalise IAM's two spellings.
- **Tags** are read with `ListTagsForResource` and synced with
  `TagResource` and `UntagResource` (copied from eventbridge-controller's
  `EventBus`); a change of tags alone does not call `UpdatePolicy`.
- **Immutable:** the type. The name, description and document update with
  `UpdatePolicy`. **Not found:** `PolicyNotFoundException`. **Terminal:**
  `InvalidInputException`, `MalformedPolicyDocumentException`,
  `DuplicatePolicyException`.
- **Which account.** Organizations calls are made in the management
  account, or a delegated administrator's, by the identity the manager
  shares with ACK's organizations-controller (section 7). Nothing in the
  kind names an account. See open question 11.
- **An AWS-managed policy** (`FullAWSAccess`) cannot be updated or
  deleted; adopting one is read-only, and deleting the object with
  `deletion-policy: retain` leaves it. Not tried (moto has none).
- **Deleting a policy that is attached** fails with `PolicyInUseException`
  until `PolicyAttachment` (next) or the console detaches it.

**Not proven on moto:** that AWS refuses a malformed document or one that
breaks the type's rules (moto stores any text); that AWS keeps the text as
given (moto re-serialises the JSON with its own white space; the tests
compare documents, and the JSON comparison is what keeps the object
settled); `DECLARATIVE_POLICY_EC2` and `CHATBOT_POLICY` (moto answers
`InvalidInputException`); `BACKUP_POLICY` (moto answers a server error to
an empty document); that a policy type must be enabled on the root before
a policy of that type can be attached; real AWS.

### 6.26 `organizations.aws.hfl.dev` `PolicyAttachment`

One Organizations policy attached to one target: the root, an OU or an
account. F01's second kind. Upstream rechecked 2026-11-09: as in section
6.25 (no release, no pull request; community #2884 still only proposes it).

**Generated**, from operations the generator does not find by itself,
mapped in `generator.yaml` as ACK maps its own Put-shaped kinds:
`AttachPolicy` is the create, `DetachPolicy` the delete, and
`ListTargetsForPolicy` the read, matched on `targetID` (`list_operation:
match_fields`). Roughly 90% of the new Go is generated; written here are
two hook templates (paging and an idempotent detach, `hooks.go`, about 60
lines), the alias that lets the generated references read ACK's kind, and
the scheme registration.

- **References:** `policyRef` names our `Policy` (its `status.id`);
  `targetRef` names ACK's `OrganizationalUnit` (`organizations.services.k8s.aws`,
  its `status.id`). ACK's generator writes a reference to a kind of the
  same service as a type of this package, so
  `apis/v1alpha1/ack_kinds.go` aliases ACK's type (the problem section 8,
  item 10 describes, solved by an alias rather than a rewrite). An account
  or the root is given by `targetID`; one field can reference one kind,
  and ACK's `Account` is not referenced yet.
- **Non-exclusive:** it attaches its policy and detaches only that one.
  The target's other policies (`FullAWSAccess` on the root, policies from
  other objects, the console) are left alone. CloudFormation's
  `Policy.TargetIds` is the exclusive form and is not built.
- **Delete detaches what this object attached** (`own`, `hooks.go`):
  `status.attachedPolicyID` and `status.attachedTargetID`, recorded by the
  create and by each read of an attachment it manages or adopts, whatever its
  references mean by then. ACK's runtime ignores a reference that does not
  resolve when it deletes, and the generated read takes the first target
  listed when it has none to match. With nothing recorded (made by an earlier
  version and not synced since, or never synced), only IDs given in the spec
  are used, and a `targetRef` that means the target in the status' ARN;
  otherwise it is an error and nothing is detached. A read
  without both IDs is always an error. (HFL-1835)
- **A reference that comes to mean another policy or target** is refused
  (`ACK.Terminal`) while the old attachment is there, or when the new one
  already is: its delete would later remove an attachment it never made. When
  neither is there (an OU made again), the policy is attached to the new one.
- **Immutable:** the policy and the target. **Read:** `ListTargetsForPolicy`,
  every page (Organizations returns at most 20). **Not found:**
  `PolicyNotFoundException`. **Delete** treats `PolicyNotAttachedException`
  and a gone policy, account, OU or target as done. **Terminal:**
  `InvalidInputException`, `PolicyTypeNotEnabledException` (enable the
  type on the root first: `Organization`, next).
- **`status.ackResourceMetadata.arn`** is the target's ARN (the generator
  sets it from the listed target).
- **Two objects for one attachment** fight: deleting one detaches it and
  the other attaches it again on its next resync (the test shows this).

**Not proven on moto:** that AWS refuses a second attach
(`DuplicatePolicyAttachmentException`; moto accepts it) and a second detach
(`PolicyNotAttachedException`; moto accepts it), so the idempotent detach
is unit-tested; that a policy type must be enabled on the root before a
policy of that type is attached (moto does not check); that the last SCP
cannot be detached from a target (AWS refuses, `ConstraintViolationException`);
real AWS.

### 6.27 `organizations.aws.hfl.dev` `DelegatedAdministrator`

A member account registered as the delegated administrator of an AWS
service for the organization: the account a security team runs GuardDuty,
Security Hub, Config or Identity Center from. F01's third kind. Upstream
rechecked 2026-11-09: no release after organizations-controller `v1.7.0`,
no pull request; community #2884 still only proposes it.

**Generated**, from operations mapped in `generator.yaml`:
`RegisterDelegatedAdministrator` is the create,
`DeregisterDelegatedAdministrator` the delete, and
`ListDelegatedAdministrators` the read, filtered by `servicePrincipal` and
matched on `accountID` (the list's `Id`, renamed). About 90% of the new
Go is generated; written here are two hook templates (paging, and an
idempotent deregister, `hooks.go`), the alias of ACK's `Account`
(`apis/v1alpha1/ack_kinds.go`) and the scheme registration.

- **Reference:** `accountRef` names ACK's `Account`
  (`organizations.services.k8s.aws`, its `status.accountID`), through a
  type alias, as `PolicyAttachment`'s `targetRef` does for ACK's OU. The
  SDK's own `Account` shape is ignored so the alias does not clash.
- **Delete deregisters the account this object registered**
  (`status.registeredAccountID`), and an `accountRef` that comes to mean
  another account is refused, both as for `PolicyAttachment` (6.26).
- **Immutable:** the account and the service principal. **Delete** treats
  `AccountNotRegisteredException` and a gone account as done.
  **Terminal:** `InvalidInputException` (an unknown principal),
  `AccountAlreadyRegisteredException`, `ConstraintViolationException` (the
  management account, or a service's limit of one administrator).
- **`status.ackResourceMetadata.arn`** is the account's ARN.
- **Trusted access first:** AWS requires the service's trusted access
  (`EnableAWSServiceAccess`) before most services accept a delegated
  administrator; that is `Organization.awsServiceAccessPrincipals`
  (6.28). moto does not require it.

**Not proven on moto:** that trusted access must be enabled first; each
service's own limit on administrators (moto takes several for GuardDuty;
AWS takes one); the principals moto does not know (it refuses
`sso.amazonaws.com`, which AWS accepts); real AWS.

### 6.28 `organizations.aws.hfl.dev` `Organization`

The account's organization: its feature set, the policy types enabled on
its root, and the AWS services given trusted access. F01's fourth kind.
Upstream rechecked 2026-11-09: organizations-controller `v1.7.0` ignores
`Organization` in its `generator.yaml`; no pull request or issue proposes
it (community #2884 covers policies and delegated administrators only).

**Generated**, from `CreateOrganization` (the create) and
`DescribeOrganization` (the read). About 83% of the new Go is generated;
written here are `hooks.go` (the adoption, the two lists' read and sync,
the update, the set comparison: about 280 lines), four short hook
templates, and the admission policy.

- **Adopted, or made.** `DescribeOrganization` takes no input: it finds
  the account's organization. As for the other account-wide singletons
  (`docs/handoff.md`), an object's read finds nothing until it has an ARN
  in its status, so the runtime calls the create, and the create adopts
  the existing organization (its lists synced to the spec) and calls
  `CreateOrganization` only when the account has none. Two objects adopt
  the same organization and fight over the lists; make one.
- **Never deleted** (question 12, answered): `DeleteOrganization` is
  ignored in `generator.yaml`, so the controller has no code that calls it
  and deleting the object, whatever its deletion policy, only stops
  managing the organization. The policy types and trusted access stay as
  they are. As well, `config/admission/retain-only.yaml`, a
  ValidatingAdmissionPolicy (CEL in the API server, Kubernetes 1.30 or
  later, no webhook server) installed with `config/default`, refuses an
  Organization without ACK's annotation
  `services.k8s.aws/deletion-policy: retain` (the key and value the
  runtime reads, `apis/core/v1alpha1/annotations.go` at `v0.67.0`) and any
  update that changes or removes it, so the object says what deleting it
  does. Objects being deleted are not checked, so one made before the
  policy can still be deleted. A MutatingAdmissionPolicy could set the
  annotation itself, but it is not GA on Kubernetes 1.35 (envtest's here)
  or the older versions EKS supports, so it is required, and the message
  says how. The policy lists retain-only kinds by resource: a later kind
  that cannot be deleted (an account's closure, root-level settings) joins
  by adding its resource there.
- **`featureSet`** (`ALL` or `CONSOLIDATED_BILLING`) is immutable (CEL
  `self == oldSelf`). Unset, it takes the organization's (late
  initialization); set to something else on adoption, the object is
  terminal (`EnableAllFeatures` is a handshake every member account
  accepts; not done from Kubernetes).
- **`enabledPolicyTypes`** (the root's: `EnablePolicyType`,
  `DisablePolicyType`, read with `ListRoots`; `PENDING_ENABLE` counts as
  enabled) and **`awsServiceAccessPrincipals`** (`EnableAWSServiceAccess`,
  `DisableAWSServiceAccess`, read with
  `ListAWSServiceAccessForOrganization`) are **additive** (decision
  A3, 2026-11-10; this reverses the exclusive lists first built): compared
  as sets, what is listed and missing is enabled, and an entry enabled
  outside Kubernetes is kept, never disabled, and reported for import.
  An out-of-band action is treated as additive and flagged for import
  when taking an asset inventory and giving adoption recommendations. A listed entry disabled
  outside Kubernetes is still put back.
  - **Ownership.** The object disables only what it owns:
    `status.ownedEnabledPolicyTypes` and
    `status.ownedAWSServiceAccessPrincipals`, the entries it enabled or
    found enabled while they were listed. Listing an entry that is
    already enabled takes it on (importing it), so taking it off the list
    later disables it. An owned entry no longer listed is disabled; once
    gone (or disabled outside Kubernetes) it is let go.
  - **Reported.** `status.unmanagedEnabledPolicyTypes` and
    `status.unmanagedAWSServiceAccessPrincipals` list what is enabled and
    neither listed nor owned: the import candidates Bundt offers. The
    shape is the same for any list made additive here: beside spec list
    `X`, `status.owned<X>` and `status.unmanaged<X>`, sorted, left out
    when empty.
  - **How.** `planList` (`hooks.go`) is the whole rule. The read puts in
    the spec's list only the enabled entries that are listed or owned, so
    the comparison sees what to enable and what to disable and never an
    unmanaged entry, and the runtime never writes one into the spec.
  - An unset or empty list manages nothing (an empty list cannot be told
    from an unset one once it has been through the API types): nothing is
    enabled or disabled, the object owns nothing, and everything enabled
    is reported unmanaged. So the last entry cannot be disabled from here.
    Ownership lives in the status: an object restored without its status
    owns nothing until the next sync, so it disables nothing it should
    not (the safe direction).
  - **Disabling is destructive:** disabling a policy type detaches every
    policy of that type in the organization, and disabling trusted access
    stops that service's organization features. Only owned entries are
    ever disabled.
- **Status:** `id`, `rootID` (for a `PolicyAttachment` to the root), the
  management account's ID, ARN and email; the owned and unmanaged lists
  above; `ackResourceMetadata.arn` is
  the organization's ARN. **Terminal:** `InvalidInputException` (an
  unknown principal or type), `ConstraintViolationException`,
  `AccessDeniedForDependencyException`,
  `PolicyTypeNotAvailableForOrganizationException` (a policy type on a
  consolidated-billing organization).

**Proven on moto** (`TestOrganizationsOrganization`): with no
organization one is made, with SCPs and GuardDuty's trusted access; an
object with `deletion-policy: delete`, made before the admission policy,
is deleted and the organization stays (moto deletes an empty organization,
so a `DeleteOrganization` would have shown); with the policy installed,
an object without the annotation, or with `delete`, is refused; an
existing organization is adopted, its feature set late-initialized, and
it settles; a changed or removed annotation and a changed feature set are
refused; the adopted entries are owned; a listed policy type disabled
outside Kubernetes is put back; a policy type and a principal enabled
outside Kubernetes are kept across resyncs and reported in the unmanaged
status lists; listing the unmanaged principal takes it on; owned entries
taken off the lists are disabled while the unmanaged policy type stays;
delete leaves the organization and its settings. `planList` is
unit-tested case by case (`hooks_test.go`). The admission policy is also
checked on kind (`tests/operator/run.sh`).

**Not proven on moto:** that AWS refuses SCPs and trusted access on a
consolidated-billing organization (moto allows both);
`PENDING_ENABLE`/`PENDING_DISABLE` (unit-tested); that disabling a
policy type detaches its policies; a delegated administrator's account
(its rights differ); real AWS.

### 6.29 `organizations.aws.hfl.dev` `AccountPlacement`

The OU (or the root) a member account is in. F01's fifth and last kind.
Upstream rechecked 2026-11-09: no release after organizations-controller
`v1.7.0`; ACK's `Account` has no parent field (`CreateAccount` takes
none) and nothing calls `MoveAccount`; community #2369 (open since 2025,
"How to support MoveAccount in organizations") asks for a field on
`Account` or a separate resource, with no pull request. CloudFormation
has it as `AWS::Organizations::Account`'s `ParentIds`. A field on ACK's
`Account` is ACK's to add; a sidecar here is the other option #2369
names, and moves to ACK if ACK adds either.

**Generated**, from operations mapped in `generator.yaml`: `MoveAccount`
is both the create and the update (`operation_type: [Create, Update]`),
`ListParents` the read (its one parent is `spec.parentID`). About 95% of
the new Go is generated (about 1,770 lines); written here are four
one-to-five-line hook templates and `hooks.go` (87 lines): the parent to
move from, the skip when the account is already there, and the account's
ARN.

- **Spec:** `accountID` or `accountRef` (ACK's `Account`, its
  `status.accountID`), immutable; `parentID` (a root `r-...` or an OU
  `ou-...`) or `parentRef` (ACK's `OrganizationalUnit`, its `status.id`).
  `Organization.status.rootID` (6.28) is the root's ID.
- **Placed, then kept there.** Until the object has placed the account
  (no ARN in its status), its read finds nothing, as for the other
  account-wide settings (`docs/handoff.md`); the create reads the parent
  the account is in now and calls `MoveAccount` from it, or, when the
  account is already there, nothing (AWS would refuse the move,
  `DuplicateAccountException`). It then reads the account's ARN
  (`DescribeAccount`) into `status.ackResourceMetadata.arn`. From then
  on the read is `ListParents`: a changed `parentID` moves the account
  (`SourceParentId` is the parent read), and a move outside Kubernetes is
  moved back.
- **Delete leaves the account where it is.** There is no delete call
  (none is mapped, so `sdkDelete` is a no-op): an account always has a
  parent, and moving it back to the root on delete would take it out
  from under its OU's policies, which is the opposite of what deleting a
  placement is for. **Assumed, for the builder to confirm:** the
  answer to question 12 (an organization is not deletable, so
  it is not treated as such) applied to a placement; likely and cheap.
  Following it, the kind joins the retain-only admission policy (6.28,
  `config/admission/retain-only.yaml`), so every object carries
  `services.k8s.aws/deletion-policy: retain`. Were the builder to want a
  delete to move the account back to the root, the kind would map
  `MoveAccount` as the delete too and leave the policy.
  **Confirmed** (2026-11-15, item ACKQ, the builder: "ACKQ: as recommended (Q19 tags stay as ACK has them (exclusive) and listing takes an entry over, as built; AccountPlacement retain-only, delete leaves the account; IAM database auth, no Data API kind; contribute the two moto operations upstream and leave it until then.)"):
  retain-only, as built.
- **One object per account.** Two placements of one account move it
  back and forth (#2369 names this); make one.
- **Terminal:** `InvalidInputException`, `ConstraintViolationException`.
  An unknown account or parent is retried (it may be being made: ACK's
  `Account` and `OrganizationalUnit` are referenced once they have IDs).

**Proven on moto** (`TestOrganizationsAccountPlacement`): ACK's
`Account` moved into ACK's `OrganizationalUnit` by reference, the status
ARN the account's, and no create or update across resyncs; moved to the
root outside Kubernetes, it is moved back; a new `parentID` moves it; an
account already in its parent is placed (synced, ARN set); `accountID`
cannot change; delete leaves both accounts in their parents. With the
retain-only policy installed: an object without the annotation, or with
`delete`, is refused; one with `retain` places the account, its
annotation cannot be changed or removed, and deleting it leaves the
account in its OU. `tests/operator/run.sh` checks the refusal on kind.

**Not proven on moto:** that the create makes no `MoveAccount` call when
the account is already in place (moto accepts the call, so the test
shows only the outcome); AWS's `SourceParentNotFoundException` when the
account moved between the read and the move (retried, then read again);
the management account (AWS lets it move between OUs); real AWS.

### 6.30 `iam.aws.hfl.dev` `AccessKey`

An IAM user's access key (F03; rank 15). Built on the answer to
open question 10. Upstream rechecked 2026-11-09: iam-controller `v1.11.3`
ignores `AccessKey` in its `generator.yaml`; no pull request adds it;
community #1879 asks for a way to get a key's secret. Cloud Control cannot
serve it either (`AWS::IAM::AccessKey` is not provisionable,
`docs/cloudcontrol.md` section 8, PR #36), so it is built here on ACK's
generator.

**Generated** from `CreateAccessKey` (create), `ListAccessKeys` (read,
matched on the key's ID, `list_operation.match_fields`) and
`DeleteAccessKey`. About 85% of the new Go is generated (about 1,590
lines); written here are four hook templates and `hooks.go` (about 220
lines: the Secret). `UpdateAccessKey` is ignored and a custom update
refuses every change.

- **Spec:** `userName` or `userRef` (ACK's `User`, its `spec.name`,
  through a type alias in `apis/v1alpha1/ack_kinds.go`), and
  `secretName`, both immutable. The create writes the default Secret
  name into `spec.secretName`: the CRD's rule (`self == oldSelf`) does not
  stop a field being set from unset, which would lose track of the
  Secret (the first `task check` run showed it). **Status:** `accessKeyID`, `createDate`,
  `status` (`Active`; the key's status is not managed).
- **The secret, once, into a Secret.** `CreateAccessKeyOutput`'s
  `SecretAccessKey` is ignored by the generator, so no generated code
  copies it anywhere. A hook right after the create writes it, with the
  key's ID, into a new Secret in the object's namespace, named
  `spec.secretName` or else the object's name, keys `AWS_ACCESS_KEY_ID`
  and `AWS_SECRET_ACCESS_KEY` (the names the AWS SDKs read, so a pod can
  take both with `envFrom`), `immutable: true`, owned by the object
  (controller reference, no `blockOwnerDeletion`), and clears the
  secret from the response. The manager makes the Secret with its own
  client (ACK's runtime gives a resource manager none that can create:
  `WriteToSecret` patches an existing Secret, as acm-controller's
  `AcmeExternalAccountBinding` uses it). The manager's role gains
  `secrets` `create` and `delete` (section 7.3).
- **Never written over.** A create whose Secret already exists is refused
  (terminal) before any key is made: if the object does not own it, name
  another; if it does, its key was deleted outside Kubernetes, and only a
  new object (or deleting the Secret) makes a new key. If the Secret
  cannot be made after the key was, the key is deleted (nobody could read
  its secret again) and the create is tried later; if that delete fails,
  the error is terminal and names the key, so that no more keys are made
  up to IAM's limit of two a user.
- **The Secret is the record.** The read, while the status has no key ID,
  takes it from the Secret the object owns, so a status write that failed
  after the create does not lead to a second key.
- **Never logged.** The secret is in no error, event or status; the
  manager's debug log in the tests does not contain it.
- **Delete** deletes the key, then the Secret if the object owns it (the
  owner reference does the same where garbage collection runs). A Secret
  deleted by hand is not made again; the key's secret is gone, so rotate.
- **Assumed, likely and cheap** (the answer named a spec field with a
  default, not the default): the default Secret name is the object's
  name, and the Secret's keys are `AWS_ACCESS_KEY_ID` and
  `AWS_SECRET_ACCESS_KEY`.

**Proven on moto** (`TestIAMAccessKey`): a key made for ACK's `User` by
reference, its Secret holding the ID in status and a 40-character
secret, owned by the object and immutable; no second create and the
Secret not written again across resyncs; a status cleared of the ID takes
it back from the Secret with no second key; the default written into
`spec.secretName`, which then cannot change; a
Secret not the object's is left untouched and no key is made; a key
deleted outside Kubernetes is not made again over its Secret; delete
removes the key and the Secret; the secret is in no manager log line, in
nothing of the object's and in no event.

**Not proven on moto:** a Secret that cannot be made after the key was
(the key deleted, then made again: the path needs the API server to
refuse a create that it accepted a moment before, and is unit-tested only
in its parts); IAM's eventual consistency for a new key; the owner
reference's garbage collection (envtest runs no garbage collector; the
explicit delete is what the test shows); real AWS.

### 6.31 `iam.aws.hfl.dev` `VirtualMFADevice`

A virtual MFA device (F03). Built on the decision of 2026-11-09,
closing PR #44: Cloud Control never returns a device's seed or QR code,
so a device made through it cannot be enrolled; this kind writes the seed
into a Kubernetes Secret, on `AccessKey`'s pattern (section 6.30).
Upstream rechecked 2026-11-09: iam-controller `v1.11.3` ignores
`VirtualMFADevice` in its `generator.yaml`, on master too; no pull request
or issue adds it.

**Generated** from `CreateVirtualMFADevice` (create),
`ListVirtualMFADevices` (read, matched on the serial number,
`list_operation.match_fields`) and `DeleteVirtualMFADevice`. About 82% of
the new Go is generated (about 1,460 lines); written here are six hook
templates and `hooks.go` (about 310 lines together: the Secret and the
list's pages). The create's `VirtualMFADeviceName` is renamed `name`, as
ACK's `User` and `Role` do. There is no update call, and a custom update
refuses every change.

- **Spec:** `name`, `path` and `secretName`, all immutable; the create
  writes the default Secret name into `spec.secretName`, as `AccessKey`
  does. **Status:** `serialNumber` (the device's ARN) and `enableDate`
  (set once a user enables it). The SDK's `User` shape is ignored, so the
  user a device is enabled for is not shown.
- **The seed, once, into a Secret.** `CreateVirtualMFADeviceOutput`'s
  `Base32StringSeed` and `QRCodePNG` are ignored by the generator, so no
  generated code copies them anywhere. A hook right after the create
  writes them, with the serial number, into a new Secret in the object's
  namespace, named `spec.secretName` or else the object's name, keys
  `serialNumber`, `base32StringSeed` and `qrCodePNG` (the QR code is
  part of the same response, so it costs nothing to keep),
  `immutable: true`, owned by the object, and clears both from the
  response. The manager makes the Secret with its own client, as
  `AccessKey` does.
- **Never written over**, **the Secret is the record**, **never logged**
  and **delete** as for `AccessKey`: a create whose Secret exists is
  refused (terminal) before any device is made; a Secret that cannot be
  made after the device was deletes the device; the read, while the
  status has no serial number, takes it from the Secret the object owns;
  delete deletes the device, then the Secret if the object owns it.
- **The list's pages.** `ListVirtualMFADevices` lists every device in the
  account, 100 a page. The generated read takes one page, so a hook reads
  on with the marker until a page holds the device.
- **Not this kind's:** enabling the device for a user. `EnableMFADevice`
  takes two consecutive codes computed from the seed, so it is a person's
  step, or a later kind's that reads the Secret. A device enabled for a
  user cannot be deleted (`DeleteConflict`): the delete fails and is
  retried, and the error says why, until the device is deactivated.
  Tags are not managed (the list does not return them, and moto has no
  MFA device tag calls).
- **Assumed, likely and cheap** (the decision named the seed and the QR
  code, not the names): the default Secret name is the object's name, and
  the Secret's keys are `serialNumber`, `base32StringSeed` and `qrCodePNG`.

**Proven on moto** (`TestIAMVirtualMFADevice`): a device made after 105
others, found on the list's second page; its Secret holding the serial
number, the seed (Base32 text) and the QR code, owned by the object and
immutable; no
second create and the Secret not written again across resyncs; a status
cleared of the serial number takes it back from the Secret with no second
device; the default written into `spec.secretName`, which then cannot
change; a Secret not the object's is left untouched and no device is made;
a device deleted outside Kubernetes is not made again over its Secret;
delete removes the device and the Secret; the seed is in no manager log
line, in nothing of the object's and in no event.

**Not proven on moto:** a delete refused for a device enabled for a user
(moto deletes it); a Secret that cannot be made after the device was (as
for `AccessKey`); the QR code (moto's is 64 random bytes, not a PNG);
the owner reference's garbage
collection; real AWS.

### 6.32 `ec2.aws.hfl.dev` `VPNConnection`

A site-to-site VPN connection (F05), handed over by the Cloud Control
route: it fits ACK's generator better, with references to our
`CustomerGateway` and `VPNGateway` and the tunnels' pre-shared keys from
Secrets. Upstream rechecked 2026-11-09: ec2-controller `v1.23.1` ignores
`VpnConnection` and `VpnConnectionRoute` in its `generator.yaml`, on master
too; community #1868 ("VPN resources", open since 2023) has no pull
request.

**Generated** from `CreateVpnConnection` (create), `DescribeVpnConnections`
(read) and `DeleteVpnConnection`, with ACK ec2-controller's tag hooks
(`InternetGateway`'s, through `VPNGateway`'s). About 82% of the new Go is
generated (about 2,240 lines); written here are four hook templates and
`hooks.go` (about 500 lines together: the update, the options' read and
the static routes).

- **Spec:** `type`, `customerGatewayID` or `customerGatewayRef` (our
  `CustomerGateway`), `vpnGatewayID` or `vpnGatewayRef` (our
  `VPNGateway`), `transitGatewayID`, all immutable; `options` (the
  connection's CIDRs, static-routes-only, acceleration, and per tunnel the
  inside CIDR, IKE and phase settings, logging and
  `preSharedKey`, a `SecretKeyReference`); `staticRoutes` (CIDRs, for a
  static-routes-only connection); `tags`. **Status:** `vpnConnectionID`,
  `state` (synced when `available`), `routes`, `vgwTelemetry` (each
  tunnel's outside IP address and status), `category`,
  `gatewayAssociationState`.
- **The pre-shared keys.** The generated create reads each tunnel's key
  from its Secret, as ACK's kinds read secrets. EC2 returns the keys in
  two places, every tunnel's options and the device configuration (an
  XML document for the customer's router); the read clears both from the
  response before anything else reads it, and the configuration is never
  a field. So a key is never in the object, a log or an event. EC2's keys
  are not compared with the Secrets: a changed Secret is pushed when its
  reference changes (a new name or key), not on its own.
- **The options' read.** EC2 returns the options in another shape and
  fills a default for every tunnel setting left out, so the read takes
  from EC2 only the fields the spec sets (tunnels by position), and the
  spec's key references. A setting changed outside Kubernetes is then
  drift and is put back. With no options from EC2 (moto), the read keeps
  the spec's.
- **Updates:** tags (`CreateTags`/`DeleteTags`); static routes
  (`CreateVpnConnectionRoute`/`DeleteVpnConnectionRoute`, read from the
  connection's routes of source `Static`); the connection's four CIDRs
  (`ModifyVpnConnectionOptions`); each changed tunnel
  (`ModifyVpnTunnelOptions`, by the tunnel's outside IP address read from
  EC2, its key read from its Secret). Acceleration, static-routes-only,
  the inside IP version, the outside IP address type, the transport
  attachment and the number of tunnels are refused (terminal): EC2 cannot
  change them. Changing the gateways (`ModifyVpnConnection`) is not
  offered: the fields are immutable, and a new connection is the way.
- **`transitGatewayRef`** (2026-11-15, open question 16): ACK's
  `TransitGateway` (`Status.TransitGatewayID`), through the type alias
  in `services/ec2/apis/v1alpha1/ack_kinds.go`. Proven on moto
  (`TestVPNConnection`, "transitGatewayRef connects to ACK's
  TransitGateway": a moto transit gateway, ACK's `TransitGateway`
  standing in for it, the connection made to it and deleted). The newer
  `PreSharedKeyStorage` (keys in Secrets Manager) and
  `VpnConcentratorId` are not in the code generator's pinned EC2 model.

**Proven on moto** (`TestVPNConnection`): a connection made from our
`CustomerGateway` and `VPNGateway` by reference, its keys from a Secret,
with its type, gateways and tags in the cloud, `available`; no second
create and no update across resyncs; the keys in no manager log line, in
nothing of the object's and in no event; tags changed; the type refused
by the CRD; delete leaves the connection `deleted` in the cloud.

**Not proven on moto** (unit-tested in their parts, `hooks_test.go`):
the options' read against what EC2 returns (moto returns none), tunnel
option and CIDR changes, static routes, that the keys reach EC2 (moto
returns nothing to check them by), `pending` before `available`, and real
AWS. The foundation queue's "done when" asked for a tunnel option change
end to end; moto cannot show it.

### 6.33 `ec2.aws.hfl.dev` `NetworkInterfacePermission`

Another account's, or an AWS service's, permission on one of this
account's network interfaces (F04/F05's networking gaps; one of the two
foundation types Cloud Control cannot provision, `docs/cloudcontrol.md`
section 8, handed to this route). Upstream rechecked 2026-11-09:
ec2-controller `v1.23.1` ignores `NetworkInterfacePermission` in its
`generator.yaml`; no pull request or issue adds it.

**Generated**, all of it but one read hook: `CreateNetworkInterfacePermission`
(its output wrapped in `InterfacePermission`, `output_wrapper_field_path`),
`DescribeNetworkInterfacePermissions` (read by ID) and
`DeleteNetworkInterfacePermission`. About 99% of the new Go is generated
(about 1,480 lines); written here is a five-line template that reads a
permission `revoking` or `revoked` as gone. There is no update call: every
field is immutable, and the generated update refuses.

- **Spec:** `networkInterfaceID`, `permission` (`INSTANCE-ATTACH` or
  `EIP-ASSOCIATE`), `awsAccountID` or `awsService`, all immutable; no
  tags (the API has none). **Status:** `networkInterfacePermissionID`,
  `permissionState` (`state`, `statusMessage`); synced when `granted`.
- **Not built:** a reference to the network interface. ACK's
  ec2-controller has no `NetworkInterface` kind (F06 proposes ours), so
  the interface is named by ID.
- **Assumed, unproven:** the error code for an unknown permission ID,
  `InvalidPermissionID.NotFound`, is not documented for these calls; an
  empty answer is also read as gone, so either way works.

**Unproven on the fake:** moto has none of the API. A stand-in unit test
(`sdk_test.go`, on `pkg/fakeaws`'s guarded client, as `DBRoleAssociation`'s
is) answers as the EC2 API reference documents and checks what the
generated create, read and delete send and how they read the answers: the
ID and state from the create, `granted` and `pending` kept, `revoking`,
`revoked`, an empty list and the not-found code read as gone, another
error passed on, no call before the create. No end-to-end test. The
coverage data's "unproven on fake" note exists only for Cloud Control
kinds (`hack/coverage`, from a CRD annotation); it is said here and in the
README instead.

### 6.34 `ec2.aws.hfl.dev` `VPNGatewayRoutePropagation`

A VPN gateway's routes propagated into a route table (F05; one of the two
foundation types Cloud Control cannot provision, `docs/cloudcontrol.md`
section 8, handed to this route). Upstream rechecked 2026-11-09:
ec2-controller `v1.23.1` reports a table's propagating gateways in
`RouteTable`'s status (`propagatingVGWs`, read-only) and has no way to
set one, on master too; no pull request adds one.

**Generated** from the attach pair, mapped in `generator.yaml`
`operations` as `PolicyAttachment`'s are: `EnableVgwRoutePropagation`
(create), `DisableVgwRoutePropagation` (delete), `DescribeRouteTables`
(read, matched on the table's ID). About 98% of the new Go is generated
(about 1,490 lines); written here are two read templates and `hooks.go`
(about 35 lines): the read asks for the one table, and finds the
propagation only when the table lists the gateway among its propagating
gateways. There is no update call: both fields are immutable, and the
generated update refuses.

- **Spec:** `gatewayID` or `gatewayRef` (our `VPNGateway`), and
  `routeTableID`, all immutable. **Status:** only the runtime's.
- **`routeTableRef`** (2026-11-15, open question 16): ACK's `RouteTable`
  (`Status.RouteTableID`), generated. moto has no
  `EnableVgwRoutePropagation`, so it is proven by unit tests only
  (`references_test.go`: resolved from ACK's synced `RouteTable` and our
  `VPNGateway`, cleared from the stored spec, waiting on a table not
  synced, refusing an ID with a reference).
- **A propagation that exists already** (made outside Kubernetes) is
  found by the first read, so the object adopts it, and its delete stops
  it. Two objects for one gateway and table would share it; the first
  deleted stops it for both.

**Unproven on the fake:** moto has neither call. A stand-in unit test
(`sdk_test.go`, on `pkg/fakeaws`'s guarded client) answers as the EC2 API
reference documents and checks that the read asks for the one table and
finds the propagation only when the gateway is listed (another gateway,
none, and a table gone read as absent; another error passed on), and that
the create and delete send the gateway and the table. No end-to-end test.
As for `NetworkInterfacePermission`, the coverage data's "unproven on
fake" note is for Cloud Control kinds only, so it is said here and in the
README.

### 6.35 `ec2.aws.hfl.dev` `ResourceTag`

One tag on one EC2 resource made elsewhere: Terraform's `aws_ec2_tag`,
which four of the catalog's tracked modules use (2026-11-12 ranking,
section 5): an EKS cluster's subnets tagged for its load balancers, an
Auto Scaling group's instances, a transit gateway attachment shared from
another account. Upstream rechecked 2026-11-12 (read-only): ec2-controller
`v1.25.0` has tags only as a field of its own kinds; no open pull request
or `community` issue adds a tag kind. CloudFormation has no type for it,
so Cloud Control cannot serve it either.

**Hand-written** on PR #184's skeleton (by way of `VolumeAttachment`):
`CreateTags` and `DeleteTags` take a list of resources and a list of tags,
which the generator would turn into a kind of both lists, not one tag.

- **Spec:** `resourceID` and `key` (immutable), `value` (may be empty,
  changed in place with `CreateTags`). **Status:** `resourceType`, as
  `DescribeTags` gives it.
- **Read:** `DescribeTags` filtered on the resource and the key; the
  value read is the spec's, so a value changed outside Kubernetes is put
  back, and a tag removed outside it is put again.
- **Delete:** `DeleteTags` with the key and no value, which removes the
  tag whatever its value; the resource's other tags stay.
- **Errors:** a resource not made yet (`*.NotFound`) is retried; a
  malformed ID, an invalid key (`aws:` is AWS's own prefix) or value and
  `TagLimitExceeded` are terminal.
- **Not for a resource an ACK kind manages:** ACK syncs that kind's whole
  tag set and removes a tag its spec does not list, so the two would undo
  each other every resync; list the tag in that kind's `spec.tags`
  instead. Said in the CRD's description. Refusing such a `resourceID` is
  not built: it would need every ACK ec2 kind's status read by ID.
- **IAM:** `ec2:CreateTags`, `ec2:DeleteTags`, `ec2:DescribeTags`
  (`task ack:iam LIST=1`).

**Proven on moto** (`TestResourceTag`): a VPC made with the SDK and a tag
of its own; the object's tag put and the other kept, `status.resourceType`
`vpc`; a changed value put; a value changed and a tag removed outside
Kubernetes put back; an empty value; the delete removes the tag only;
`deletion-policy: retain` leaves it. Unit tests: the value compared,
which errors are terminal. **Not proven:** real AWS (a live run), and
the tag limit.

### 6.36 `s3control.aws.hfl.dev` `PublicAccessBlock`

The AWS account's S3 Block Public Access settings: Terraform's
`aws_s3_account_public_access_block` (one of the catalog's tracked
modules uses it; its `s3-bucket` chart lists it as a gap, section 5).
CloudFormation has no type for it, so Cloud Control cannot serve it.

**Upstream** (read-only, 2026-11-12): ACK's s3-controller `v1.16.0` has a
bucket's own block (`Bucket.publicAccessBlock`, S3's
`PutPublicAccessBlock`), not the account's; its open pull requests (#252,
#226) do not touch it. ACK *has* an S3 Control controller,
`aws-controllers-k8s/s3control-controller` (`v1.10.0`, 2026-11-10; `v1.9.0`
is the release on runtime `v0.67.0`, ours), with `AccessPoint` only; its
`generator.yaml` ignores every other S3 Control resource, the account's
block is not one the generator finds (no `Create`), and no pull request
or `community` issue asks for it. So it is built here, in a new service,
`services/s3control`, with S3 Control's SDK client at the
s3control-controller `v1.9.0` pin (`service/s3control` `v1.68.4`, on the
same SDK core).

**Generated** from `PutPublicAccessBlock` (mapped as the create and the
update: a put replaces the four settings), `GetPublicAccessBlock` (the
read) and `DeletePublicAccessBlock` (the delete), in
`services/s3control/generator.yaml`, as `WebACLAssociation`'s
`AssociateWebACL` is. Hooks: three one-line templates, `hooks.go` (about
60 lines), `custom_delta.go` (copied from applicationautoscaling-controller)
and `pkg/endpoint` (below).

- **Spec:** `publicAccessBlockConfiguration` with the four settings,
  `blockPublicACLs`, `ignorePublicACLs`, `blockPublicPolicy` and
  `restrictPublicBuckets`, as S3 Control's request and ACK's own
  `Bucket.publicAccessBlock` name them. A setting left out is false, as
  `PutPublicAccessBlock` takes it, and no drift when S3 reports false;
  one set to true outside Kubernetes is drift and put back
  (`custom_delta.go`).
- **The account** is the manager's own (`rm.awsAccountID`: its role's, or
  the one CARM maps the namespace to), set on every request in hooks; the
  spec names none. One object per account: two would put theirs in
  turn, as for `AccountPasswordPolicy`.
- **One per account, taken over.** Until an object has put the settings
  once (no ARN in its status) its read finds nothing, so a new object
  takes over the account's existing settings, instead of ACK's "already
  exists" (`docs/handoff.md`, account-wide singletons). S3 has no ARN for
  the settings; the kind's identifier (`is_arn_primary_key`) is
  `arn:<partition>:s3control:<region>:<account>:public-access-block`,
  set by the create and the read, never sent to AWS.
- **Read:** the response's configuration is its HTTP payload, which the
  generator does not map; a hook sets the spec from it.
- **Not found:** `NoSuchPublicAccessBlockConfiguration`.
- **Update** puts all four (`PutPublicAccessBlock` replaces them), also
  when changed outside Kubernetes.
- **Delete** deletes the configuration (`DeletePublicAccessBlock`), so
  the account has no account-level block; `deletion-policy: retain`
  leaves it.
- **Synced** once read: the settings have no pending state. S3 documents
  that a change can take a few minutes to apply everywhere; the read
  reports the put at once.
- **IAM:** `s3:GetAccountPublicAccessBlock` and
  `s3:PutAccountPublicAccessBlock`; S3 authorizes the delete as the put
  (`pkg/ackiam` maps S3 Control's operations to these names; `task
  ack:iam LIST=1`).
- **Where it runs:** beside ACK's s3control-controller, as any service's
  manager runs beside its own ACK controller, or per environment through
  an `ACKContext` (section 8, item 16; open question 22).
- **A fake's endpoint** (`services/s3control/pkg/endpoint`): S3 Control
  puts the account ID in front of the host of every account-level call,
  and its endpoint rules do so to a custom endpoint too, so
  `--aws-endpoint-url=http://127.0.0.1:5000` becomes
  `http://123456789012.127.0.0.1:5000`, which nothing resolves. With a
  plain-HTTP endpoint and `--allow-unsafe-aws-endpoint-urls` (a fake;
  AWS's endpoints, VPC endpoints included, are HTTPS) the manager's client
  sends to the endpoint's own host, the account still in the
  `x-amz-account-id` header; otherwise nothing changes
  (`new_resource_manager_client_options` hook, unit-tested). The tests'
  client does the same.

**Proven on moto and on AWS Emulator** (`TestPublicAccessBlock`, the
same test unchanged, 2026-11-12): the account has none before; the create
puts two settings, the two left out read back false and are no drift
across resyncs; an update is put; a change outside Kubernetes (another
setting turned on) is put back; `deletion-policy: retain` leaves the
settings; a new object takes over the settings left behind; the delete
removes them (`NoSuchPublicAccessBlockConfiguration` after). Moto 5.2.5:
offload run `off-ack-extensions-1112233804-10864` (39 s); AWS Emulator
1.0.322 (`ACK_TEST_BACKEND=aws-emulator`, `docs/aws-emulator.md`):
`off-ack-extensions-1112234526-327` (37 s). Unit tests: the delta (a
setting left out against false and true), the read, the client option
against the SDK's own rules. **Not proven:** real AWS (a live run): the
IAM actions, the minutes a change takes to apply, and what AWS answers a
delete with no configuration.

### 6.37 `ec2.aws.hfl.dev` `DefaultSecurityGroup`

A VPC's default security group, taken over: Terraform's
`aws_default_security_group`, the first of the four `aws_default_*` kinds
the catalog's `vpc` chart needs (`manage_default_security_group`; open
question 16, answered 2026-11-13). ACK's ec2-controller `v1.23.1` has no
default-object kind, and no pull request adds one (its `SecurityGroup`
makes groups; it can adopt one only by ID).

**Hand-written** on PR #184's skeleton (by way of `ResourceTag`'s copy):
there is no create or delete. ACK `SecurityGroup`'s rule code is copied
(`rules.go`: the canonicalisation behind its delta, `syncSGRules`, the
Authorize/Revoke calls, the rule conversions), and the rules are ACK's
own `IPPermission` type, so a rule reads as on ACK's `SecurityGroup`.

- **Spec:** `vpcID` or `vpcRef` (ACK's `VPC`; exactly one, a CEL rule;
  immutable), `ingressRules`, `egressRules`, `tags`. A rule's
  `userIDGroupPairs[].groupRef` is refused (terminal): give `groupID`.
  **Status:** `id`, `groupName`.
- **Take-over:** until `status.id` is set the read finds nothing (the
  singleton pattern, `docs/handoff.md`), so the create path finds the
  group (`DescribeSecurityGroups`, `vpc-id` and `group-name=default`)
  and makes its rules and tags the spec's. No group yet (the VPC not
  made) is retried.
- **Exclusive**, as Terraform's: every rule not in the spec is revoked,
  EC2's default egress rule (all traffic to `0.0.0.0/0`) included; an
  empty spec leaves no rule (the CIS benchmark's recommendation). Tags
  likewise, except AWS's own (`aws:`).
- **Delete** leaves the group and its rules: EC2 deletes a default group
  only with its VPC.

**Proven on moto** (`TestDefaultSecurityGroup`): taken over by `vpcRef`
(ACK's `VPC` standing in), the default egress rule revoked, the spec's
ingress rule and tag put; no update across resyncs; a rule added
outside Kubernetes revoked; rules and tags changed; the CRD's refusal of
both or neither VPC field; the delete leaving the rules. moto's default
group has no self-referencing ingress rule (AWS's has one, which the
take-over revokes unless the spec lists it): **not proven** against
AWS's own default rules, nor `RulesPerSecurityGroupLimitExceeded`.

### 6.38 `s3.aws.hfl.dev` `Bucket` (ACK's `Bucket`, fixed)

ACK s3-controller `v1.15.0`'s `Bucket` (the pin, `UPSTREAM.md`), the
same kind in our group with one fix: the first **fixed copy of an ACK
kind** (section 3, "Fixed copies of ACK's kinds"; item ACKQ1-1's rule
and item UPBUG's answer, both 2026-11-15). Why it overlaps ACK's
`Bucket`, which of the two to use, never pointing both at one bucket,
and when it retires: section 8, item 15 (the upstream issue's link is
`TODO(builder): link once filed`; until then community#2990).

- **Identical:** generated by `task generate` from s3-controller's own
  `generator.yaml` (copied whole into `services/s3/generator.yaml`),
  its four hook templates and its hand-written `hook.go`,
  `acl_custom.go` and `sdk_file_end.go` (with their unit tests), read
  against the Smithy models it was generated from (aws-sdk-go-v2
  `v1.41.5`, a per-service model version in `hack/generate.sh`). The
  generated API types, CRD (but for the group), `sdk.go`, `delta.go`,
  `manager.go`, `references.go` and `tags.go` were compared with
  s3-controller's own at the tag: the same, line for line, once the
  group and the module path are swapped. Its `replication.roleRef`
  names ACK's `iam.services.k8s.aws` `Role`, as ACK's does.
- **The fix:** `customFindBucket`'s read (by way of
  `addPutFieldsToSpec`) checks `GetBucketEncryption`'s output for nil
  before reading its rules, so a bucket S3 answers
  `ServerSideEncryptionConfigurationNotFoundError` for is read as having
  no default encryption (section 8, item 15, has the panic and the
  reproduction). One more change, for `go vet` only: the create hook's
  requeue is returned inside an `if` (it always fires), so the
  generated `return` after it is not unreachable code.
- **Extended:** `s3.aws.hfl.dev/force-destroy` (`docs/extensions.md`)
  acts on our `Bucket` as on ACK's: the extension runs one controller
  per kind, waiting for our runtime's finalizer
  (`finalizers.s3.aws.hfl.dev/Bucket`) as it waits for ACK's.
- **Runs** in the s3 manager, the one that already extends ACK's
  `Bucket`, beside ACK's s3-controller (or per environment,
  `ACKContext`); its CRD is in `config/crds`. **IAM:** `task ack:iam`
  scans its calls as `Bucket.s3` (one kind with the extension's), under
  S3's own action names (`s3:GetEncryptionConfiguration` for
  `GetBucketEncryption`, and so on; `pkg/ackiam`), with `iam:PassRole`
  for a replication role and the `s3express` actions of directory
  buckets curated. ACK's own recommended policy for it is `s3:*`,
  `s3express:*` and `iam:PassRole` to S3.

**Proven on moto** (`TestBucket`): a bucket made with tags (moto 5.2.5
answers `GetBucketEncryption` with
`ServerSideEncryptionConfigurationNotFoundError` for it, which the test
checks), synced and read again across four resyncs of five seconds with
no panic in the manager's log and no encryption in the spec; its tags
changed; with `s3.aws.hfl.dev/force-destroy`, an object put in it and
the object deleted, the bucket and the object gone. By unit test
(`Test_addPutFieldsToSpec_EncryptionNotFound`, beside s3-controller's
own tests, which pass here unchanged): the read without the panic, and
any other `GetBucketEncryption` error still returned. **Not proven:**
on AWS (no live run; AWS gives every bucket SSE-S3, so the not-found
read is rare there), directory buckets (moto has no S3 Express), and
the rest of ACK's `Bucket` beyond what s3-controller's own tests cover.

### 6.39 `ec2.aws.hfl.dev` `DefaultNetworkACL`

A VPC's default network ACL, taken over: Terraform's
`aws_default_network_acl` (the catalog's `vpc` chart,
`manage_default_network_acl`; open question 16, ACKQ16-1 answered
2026-11-15). ACK's ec2-controller `v1.23.1` has no default-object kind
(its `NetworkACL` makes ACLs), and no pull request adds one.

**Hand-written** on `DefaultSecurityGroup`'s skeleton (section 6.37). The
entry calls are copied from ACK `NetworkACL`'s hooks (`entries.go`), and
an entry is ACK's own `NetworkACLEntry`, so it reads as on ACK's
`NetworkACL` (`entries`, `egress: true` for outbound).

- **Spec:** `vpcID` or `vpcRef` (ACK's `VPC`; exactly one; immutable),
  `entries`, `subnetIDs` or `subnetRefs` (ACK's `Subnet`), `tags`.
  **Status:** `id`, `unlistedSubnetIDs`.
- **Found by the VPC** (`DescribeNetworkAcls`, `vpc-id` and
  `default=true`), not by the ACL's ID as Terraform's
  `default_network_acl_id` is (assumed, ACKQ16-1-A1: a chart has the VPC
  in hand through `vpcRef`, not the default ACL's ID, which only ACK's
  VPC read could give; an `id` field can be added beside it if a chart
  needs it). No ACL yet (the VPC not made) is retried.
- **Exclusive**, as Terraform's: an entry not in the spec is deleted, EC2's
  default allow-all entries (rule 100 in and out) included; one the spec
  changes at the same rule number and direction is replaced in place
  (`ReplaceNetworkAclEntry`). EC2's deny-all entries (32767) are neither
  listed nor touched. Entries compare canonically (protocol `tcp` and `6`
  alike, the action's case, ports only for TCP and UDP). Tags likewise,
  except AWS's own (`aws:`).
- **Subnets:** a listed subnet is moved onto the default ACL from
  whatever ACL it is on (`ReplaceNetworkAclAssociation`), and moved back
  if moved off outside Kubernetes. A subnet on the default ACL that the
  spec does not list cannot be taken off it from here (EC2 moves a subnet
  only onto another ACL; Terraform's kind has the same limit), so it is
  left there and reported in `status.unlistedSubnetIDs`. A subnet listed
  here and also by an ACK `NetworkACL`'s `associations` is a tug of war,
  as with question 7's rules.
- **Delete** leaves the ACL, its entries and its subnets.

**Proven on moto** (`TestDefaultNetworkACL`): taken over by `vpcRef`, EC2's
allow-all entries deleted and the spec's put; a subnet moved onto it by
`subnetRefs` from another ACL; an unlisted subnet reported; no update
across resyncs; an entry added outside Kubernetes deleted and a subnet
moved off moved back; an entry replaced in place and one added; the
CRD's refusal of both VPC fields; the delete leaving the entries.
**Not proven:** IPv6 entries (AWS adds rule 101 for IPv6 to a VPC with an
IPv6 block), `NetworkAclEntryLimitExceeded`, ICMP entries. On AWS
Emulator 1.0.338 it fails (an expected failure): the emulator's
`CreateTags` does not know network ACLs (`docs/aws-emulator.md`).

### 6.40 `ec2.aws.hfl.dev` `DefaultRouteTable`

A VPC's main route table, taken over: Terraform's
`aws_default_route_table` (`manage_default_route_table`; ACKQ16-1). ACK's
`RouteTable` makes tables; nothing in ACK takes over the main one.

**Hand-written** on the same skeleton. The route code is copied from ACK
`RouteTable` (`routes.go`: the comparison, the create and delete inputs,
the reading of a route, the set difference), and a route is ACK's own
`CreateRouteInput`, references included: `gatewayRef` (ACK's
`InternetGateway`), `natGatewayRef`, `transitGatewayRef`,
`vpcEndpointRef`, `vpcPeeringConnectionRef`, resolved as ACK's
`RouteTable` resolves them.

- **Spec:** `vpcID` or `vpcRef` (exactly one; immutable), `routes`,
  `propagatingVGWs`, `tags`. **Status:** `id`.
- **Found by the VPC** (`DescribeRouteTables`, `vpc-id` and
  `association.main=true`), not by `default_route_table_id`
  (ACKQ16-1-A1, as above).
- **Exclusive**, as Terraform's: every route made with `CreateRoute` that
  the spec does not list is deleted, and the spec's are created; a route
  whose target changes is deleted and made again. The local route
  (origin `CreateRouteTable`), routes a VPN gateway propagates (origin
  `EnableVgwRoutePropagation`) and VPC gateway endpoint routes (`vpce-` to
  a prefix list, which Terraform's kind ignores too) are EC2's and left
  alone. `propagatingVGWs` is exclusive too: a gateway not listed has its
  propagation disabled, so a `VPNGatewayRoutePropagation` (section 6.34)
  on the main table fights this kind (use one or the other). Tags
  likewise, except AWS's own.
- **Delete** leaves the table, its routes and its propagations.

**Proven on moto** (`TestDefaultRouteTable`): taken over by `vpcID`, a
route made outside Kubernetes before the take-over deleted and the
spec's route put by `gatewayRef` (ACK's `InternetGateway` standing in),
the local route kept, the reference kept in the spec; no update across
resyncs; a route added outside Kubernetes deleted; the routes changed;
the delete leaving the route. **Not proven:** `propagatingVGWs` (moto
answers `EnableVgwRoutePropagation` with a server error, section 4.4, as
for `VPNGatewayRoutePropagation`); routes to an instance (AWS reads them
back with the instance's network interface too, which the comparison
would see as drift), IPv6 and prefix-list destinations, `RouteLimitExceeded`.

### 6.41 `ec2.aws.hfl.dev` `DefaultVPC`

The region's default VPC, taken over: Terraform's `aws_default_vpc`
(`manage_default_vpc`; ACKQ16-1: "DefaultVPC adopts the region's default
VPC (isDefault=true) and manages its DNS settings and tags, with no
vpcRef"). ACK's `VPC` makes VPCs and adopts one only by ID.

- **Spec:** `enableDNSSupport` and `enableDNSHostnames` (default `true`,
  as Terraform's and EC2's for a default VPC),
  `enableNetworkAddressUsageMetrics` (managed only when set), `tags`. No
  VPC ID and no reference: the region (the object's
  `services.k8s.aws/region` annotation or the manager's) names the VPC.
  **Status:** `vpcID`, `cidrBlock`, `dhcpOptionsID`, `ownerID`.
- **Found** with `DescribeVpcs` (`is-default=true`). A region with no
  default VPC is retried (`ACK.Recoverable`, "region ... has no default
  VPC"), not terminal, and taken over once one is made
  (`CreateDefaultVpc`, outside Kubernetes). Not made here: Terraform's
  `aws_default_vpc` does not make one either, and making one is an
  account decision.
- **Exclusive:** the settings put back when changed outside Kubernetes
  (`ModifyVpcAttribute`, one attribute per call); tags, except AWS's own.
  Not offered: `assign_generated_ipv6_cidr_block`, IPAM pools and
  Terraform's `force_destroy` (assumed, ACKQ16-1-A2: the answer names the
  DNS settings and tags; the IPv6 block is a create-time association
  rather than a setting).
- **One per region:** two `DefaultVPC` objects for one region (in two
  namespaces of one account) would both manage it; nothing refuses that.
- **Delete** leaves the VPC.

**Proven on moto** (`TestDefaultVPC`): moto's default VPC deleted, the
object retried with a recoverable condition naming it; a default VPC
made, then taken over with no reference, the DNS hostnames setting
turned off and the tag put, `enableDNSSupport` defaulted by the CRD; no
update across resyncs; the setting changed outside Kubernetes put back;
the delete leaving the VPC. **Not proven:** the Network Address Usage
metrics setting (not exercised; moto's support for it is not checked),
and AWS's own default VPC (moto's has no `aws:` tags).

### 6.42 `iam.aws.hfl.dev` `OpenIDConnectProvider` (ACK's, with `urlRef`)

ACK's iam-controller `OpenIDConnectProvider` with the one attribute it
lacks: `urlRef`, the URL read from ACK's eks `Cluster`
(`status.identity.oidc.issuer`). An EKS cluster's IRSA provider takes the
cluster's issuer, which exists only in the `Cluster`'s status once EKS has
made it; without a reference a chart cannot render the provider with the
cluster, and the catalog's eks chart refused `enable_irsa` (the module's
default) for that (krm-packages PR #237). Built under the builder's rule for
kinds missing attributes (section 3, "Fixed copies of ACK's kinds", item
ACKQ1-1). Upstream rechecked 2026-11-16 (read-only): iam-controller
`v1.11.3`'s `OpenIDConnectProvider` has `url` only; ACK has no reference
across to eks-controller's kinds from iam's.

**Generated** from iam-controller `v1.11.3`'s own `generator.yaml` entry,
hook template and hand-written code (`hooks.go` and `tags.go`, copied with
the import path changed; its tag-sync unit test is not, as it sets the SDK
client's HTTP client by hand, which `task noaws` refuses; `UPSTREAM.md`), with `references` on
`URL` added. It is generated from the aws-sdk-go-v2 `v1.34.0` models like
the rest of `services/iam` (iam-controller was generated from `v1.32.6`);
IAM's OpenID Connect provider calls are the same in both.

- **`urlRef`:** ACK's eks `Cluster`; the URL is its issuer
  (`https://oidc.eks.<region>.amazonaws.com/id/<id>`) once the cluster is
  synced, resolved by ACK's generated references code. Give it or `url`.
  eks-controller is **not a Go module here**: every release needs
  aws-sdk-go-v2 `v1.45.1` or later, past the `v1.41.5` this repository
  keeps (section 3). The generated code reads `svcapitypes.Cluster`, an
  alias of `services/iam/pkg/ekscluster.Cluster`, a mirror of the fields
  it needs (conditions, `status.identity.oidc.issuer`), registered in the
  manager's scheme under `eks.services.k8s.aws/v1alpha1` `Cluster`; the
  manager's ClusterRole reads `clusters`. eks-controller `v1.26.0`'s
  `Cluster` CRD is in `hack/ack-crds` for the tests.
- **Everything else is ACK's:** client IDs added and removed in place,
  thumbprints updated (optional: IAM fetches them for a public issuer),
  tags synced, the URL immutable and compared without `https://`.
- **An intentional overlap** with ACK's `OpenIDConnectProvider`: use ours
  where the URL is a cluster's issuer, and never point it and ACK's at one
  provider (IAM keeps one per URL in an account). Retired (section 3,
  "Retiring a kind") when ACK ships a reference; the note upstream is
  `docs/upstream-notes.md`'s.

**Proven on moto** (`TestOpenIDConnectProvider`): nothing is made while
the `Cluster` has no issuer and is not synced; then the provider is made
for the cluster's issuer with its client ID, the stored spec keeping
only the reference; the thumbprint list changed in place; the delete
removes it. Two moto differences (section 4.4): moto's
`CreateOpenIDConnectProvider` answer has no `Tags`, so ACK's create (ours
the same) writes the spec's tags away on moto, where real IAM returns
them; and moto answers `AddClientIDToOpenIDConnectProvider` with a 500, so
a client ID change is not shown. **Not proven:** real AWS (a live run, which needs
the live-test role's `iam:*OpenIDConnectProvider*` actions; the role
policy is generated from the kind's calls).

### 6.43 `ec2.aws.hfl.dev` `LaunchTemplate` (ACK's, with references under `spec.data`)

ACK's ec2-controller `LaunchTemplate` with the references it lacks under
`spec.data`: `securityGroupRefs` (ACK's `SecurityGroup`, `status.id`),
`networkInterfaces[].subnetRef` (ACK's `Subnet`, `status.subnetID`) and
`blockDeviceMappings[].ebs.kmsKeyRef` (ACK's KMS `Key`, its ARN). The
catalog's eks chart refused a node group's custom launch template (the
module's default) because the template could not name the node security
group the chart makes (krm-packages PR #237). Built under the builder's rule
for kinds missing attributes (section 3, "Fixed copies of ACK's kinds",
item ACKQ1-1). Upstream rechecked 2026-11-16 (read-only): ec2-controller
pull request #364 added exactly these three references and was closed
unmerged on 2026-08-12; `v1.25.0` has none; the not-found and adoption
issues (community #3169, #3172, #2932; PR #347, open) are not addressed
here.

**Generated** from ec2-controller `v1.23.1`'s own `generator.yaml` entry
(its operations and the `CreateLaunchTemplateInput` ignores with it),
hook templates and `hooks.go`, with PR #364's changes copied: the
`references` under `Data`, `Data` not written back from
`CreateLaunchTemplateVersion`'s response, and `preserveDataReferenceFields`,
which keeps the `*Ref` fields on the data the read rebuilds (without it the
first read would replace each reference in the stored spec with the
resolved ID). The rest of `services/ec2` is generated from the aws-sdk-go-v2
`v1.34.0` models; ec2-controller was from `v1.41.2`. Two differences
follow, both recorded in `UPSTREAM.md`: `status.operator` is not set (the
older `LaunchTemplate` shape has no `Operator`), and
`CreateLaunchTemplateVersionOutput.LaunchTemplateVersion.DefaultVersion` is
ignored, as ACK does. `networkInterfaces[].groups` stays without a
reference (PR #364: a list reference inside a list element does not
generate); use `securityGroupRefs`.

- **An intentional overlap** with ACK's `LaunchTemplate`: use ours where
  `spec.data` names objects the chart makes, and never point it and ACK's
  at one template. Retired (section 3, "Retiring a kind") when ACK ships
  the references.
- **Everything else is ACK's:** a change to `spec.data` makes a new
  version, `defaultVersion` set with `ModifyLaunchTemplate`, tags synced.

**Proven on moto** (`TestLaunchTemplate`): nothing is made while the
`SecurityGroup` is not synced; then the template's latest version carries
the group's ID, the stored spec keeps `securityGroupRefs` and not the ID;
no growth in versions and no lost reference across resyncs; the delete
removes the template. A moto difference (section 4.4): moto copies
`CreateLaunchTemplate`'s `TagSpecifications` (the template's own tags,
ACK's default tags among them) into the first version's data, which EC2
does not, so ACK's read makes one second version on moto; ACK's own
`LaunchTemplate` does the same there. **Not proven:** `subnetRef` and `kmsKeyRef` (generated as
`securityGroupRefs` is, not exercised), a change to `spec.data` with
references (a second version), and real AWS (a live run).

### 6.44 `autoscaling.aws.hfl.dev` `AutoScalingGroup` (ACK's, with `launchTemplateRef`, `context`, and per-tag `propagateAtLaunch`)

ACK's autoscaling-controller `v1.5.0` `AutoScalingGroup` with the three
gaps filled: `launchTemplateRef` on all three
`LaunchTemplateSpecification` positions (`spec.launchTemplate`,
`spec.mixedInstancesPolicy.launchTemplate.launchTemplateSpecification`,
`spec.mixedInstancesPolicy.launchTemplate.overrides[].launchTemplateSpecification`)
targeting `ec2.aws.hfl.dev` `LaunchTemplate` (`spec.name`), `spec.context`,
and per-tag `spec.tags[].propagateAtLaunch`. Built under the builder's rule
for kinds missing attributes (section 3, "Fixed copies of ACK's kinds",
item ACKQ1-1): without `launchTemplateRef`, a chart applying an
`AutoScalingGroup` beside a `LaunchTemplate` (and its instance profile)
cannot order creation until the template is synced. Upstream rechecked
2026-11-16 (read-only): autoscaling-controller `v1.5.0` documents the
`launchTemplateRef` TODO in `generator.yaml` and has `Context` and
`PropagateAtLaunch` ignored; only `v1.5.1` release PR #34 is open.

**Generated** from autoscaling-controller `v1.5.0`'s `generator.yaml`
entry, hook templates, `hooks.go`, and `pkg/tags/tags.go` (using the
`v1.41.5` SDK models `v1.5.0` was built from), with
`preserveLaunchTemplateReferenceFields` in `sdk_read_many_post_set_output`
and `normalizeAutoScalingGroupForCompare` in `delta_pre_compare` so
`launchTemplateRef` is preserved across reads and `overrides` / omitted
`propagateAtLaunch` do not churn. Proven by unit tests and
`TestAutoScalingGroup` against moto (ordering before `LaunchTemplate` syncs,
resolve, `context`, per-tag `propagateAtLaunch`, update, delete).

- **An intentional overlap** with ACK's `AutoScalingGroup`: use ours where
  `launchTemplateRef`, `spec.context`, `propagateAtLaunch`, `enabledMetrics`,
  or `suspendedProcesses` is needed, and never point it and ACK's at one
  group. Retired (section 3, "Retiring a kind") when ACK ships these fields.

Batch 2 additions (2026-11-16):
- `AutoScalingGroup`: `spec.enabledMetrics` (`EnableMetricsCollection` /
  `DisableMetricsCollection`) and `spec.suspendedProcesses` (`SuspendProcesses` /
  `ResumeProcesses`) moved from read-only status to managed spec fields with
  order/default normalization in `delta_pre_compare`.
- `LifecycleHook` (`autoscaling.aws.hfl.dev/v1alpha1`): generated from
  `PutLifecycleHook` / `DescribeLifecycleHooks` / `DeleteLifecycleHook` with
  `autoScalingGroupRef` and `roleRef`, plus server-default normalization
  (`DefaultResult=ABANDON`, `HeartbeatTimeout=3600`). Proven on moto in
  `TestAutoScalingGroup`.
- `TrafficSourceAttachment` (`autoscaling.aws.hfl.dev/v1alpha1`): hand-written
  kind wrapping `AttachTrafficSources` / `DescribeTrafficSources` /
  `DetachTrafficSources` with `autoScalingGroupRef` (moto does not implement
  `*TrafficSources`; proven by unit tests in
  `services/autoscaling/pkg/resource/traffic_source_attachment/sdk_test.go`).
- `LaunchTemplate`: `services/ec2` generated from `v1.41.5` models so
  `blockDeviceMappings[].ebs.volumeInitializationRate` is exposed alongside
  `networkPerformanceOptions`, `connectionTrackingSpecification`,
  `enaSrdSpecification`, and `defaultVersion`.

### 6.45 `cloudwatchlogs.aws.hfl.dev` `LogGroup` (ACK's, with `logGroupClass`)

Upstream rechecked 2026-11-16 (read-only): `cloudwatchlogs-controller`
`v1.11.0` ignores `CreateLogGroupInput.LogGroupClass`; open PRs (#95, #61) do
not add `logGroupClass`.

- Generated from `v1.41.5` models with `LogGroupClass` un-ignored and marked
  immutable (`is_immutable: true`), alongside `kms.services.k8s.aws` `Key`
  reference, `retentionDays`, `subscriptionFilters`, and `tags`.
- Proven on moto in `TestCloudWatchLogsLogGroup` (create with
  `logGroupClass`, update retention/tags, retain deletion policy, delete).

### 6.46 `efs.aws.hfl.dev` `FileSystem` and `MountTarget` (ACK's, with missing fields)

Upstream rechecked 2026-11-16 (read-only): `efs-controller` `v1.9.0` ignores
`CreationToken` (unconditionally generating an idempotency token), comments
out `BypassPolicyLockoutSafetyCheck` in `syncPolicy`, and lacks
`ipAddressType` / `ipv6Address` on `MountTarget`. Open PRs (#91, #88, #83)
do not expose these fields. (`FileSystemPolicy` waited on open question
`EFSPOL`, answered 2026-11-17: see section 9, question 25.)

- `FileSystem` (`efs.aws.hfl.dev/v1alpha1`): generated from `v1.41.5` models
  with immutable `spec.creationToken` (falling back to `getIdempotencyToken()`
  when nil/empty) and `spec.bypassPolicyLockoutSafetyCheck` wired into
  `PutFileSystemPolicy`. `setReplicationConfiguration` ignores `NotImplemented`
  / 501 when `spec.replicationConfiguration` is nil (moto 5.2.5 lacks
  `DescribeReplicationConfigurations`).
- `MountTarget` (`efs.aws.hfl.dev/v1alpha1`): generated with immutable
  `spec.ipAddressType` (`compare: is_ignored: true`, not returned by
  `DescribeMountTargets`) and immutable `spec.ipv6Address`.
- Proven in unit tests (`TestSyncPolicyBypassLockoutSafetyCheck`) and on moto
  in `TestEFSFileSystemAndMountTarget`.

### 6.47 `elasticache.aws.hfl.dev` `ReplicationGroup` and `CacheCluster` (ACK's, with missing fields, Secret change detection, and final snapshots)

Upstream rechecked 2026-11-16 (read-only): `elasticache-controller` `v1.13.0`
ignores `GlobalReplicationGroupId`, `NumCacheClusters`, `ClusterMode`, and
`TransitEncryptionMode`, does not wire `AuthTokenUpdateStrategy` or detect
Kubernetes `Secret` value changes for `AuthToken`, and does not expose
`FinalSnapshotIdentifier` on delete. (`GlobalReplicationGroup` waits on
upstream PR #237; open PRs #244, #209 do not cover these.)

- `ReplicationGroup` (`elasticache.aws.hfl.dev/v1alpha1`): generated from
  `v1.41.5` models with `globalReplicationGroupID`, `numCacheClusters`,
  `clusterMode`, `transitEncryptionMode`, `authTokenUpdateStrategy`, and
  `finalSnapshotIdentifier` on delete; `syncAuthTokenForCompare` and
  `AnnotationLastAuthTokenSHA256` detect Secret data changes even when the
  `SecretKeyReference` is unchanged; `provideEvents` treats `NotImplemented`
  / 501 from `DescribeEvents` on moto 5.2.5 as empty events. The Secret is
  not read for an object being deleted, so one that is already gone does not
  keep the replication group (HFL-1823, `TestDeleteWithoutTheAuthTokenSecret`).
- `CacheCluster` (`elasticache.aws.hfl.dev/v1alpha1`): generated with
  `finalSnapshotIdentifier` wired into `DeleteCacheCluster`.
- Proven in unit tests (`TestSyncAuthTokenForCompare`,
  `TestApplyAuthTokenUpdatePayload`, `TestDeleteFinalSnapshotIdentifier`) and
  on moto in `TestElastiCacheReplicationGroupAndCacheCluster`.

### 6.48 `efs.aws.hfl.dev` `FileSystemPolicy`

Upstream rechecked 2026-11-18 (read-only): `efs-controller` `v1.9.0` has
the policy only as `FileSystem.spec.policy`, a string written before the
file system exists; no kind, and no open pull request adds one.

- Generated from `v1.41.5` models: `PutFileSystemPolicy` mapped as both
  create and update (the `LaunchTemplate` pattern), `DescribeFileSystemPolicy`
  and `DeleteFileSystemPolicy` as read and delete. `spec.fileSystemRef`
  (or `fileSystemID`) names the file system, immutable; `spec.policy` is
  required and compared as an IAM document;
  `spec.bypassPolicyLockoutSafetyCheck` is passed on every put and not
  compared. Tags are not a thing for this kind.
- **The file system's own ARN:** the document may write `${fileSystemARN}`
  (in `Resource`, or a condition value). `hooks.go` fills it before every
  put with `arn:<partition>:elasticfilesystem:<region>:<account>:file-system/<id>`,
  built from the controller's own account and Region and the resolved ID,
  so no status read is needed. The spec keeps the template: a read keeps
  it while the document EFS holds is the template's rendering (compared as
  an IAM document), and shows EFS's document when it is not, so a change or
  a drift is a delta and a template is never a drift by itself.
- A file system with no policy answers `PolicyNotFound` (read: not made
  yet; delete: already gone). `FileSystemNotFound` likewise.
- **One writer:** use `FileSystem.spec.policy` or a `FileSystemPolicy`,
  never both for one file system: they put the same document.
- Proven on moto in `TestEFSFileSystemPolicy` (put with the ARN filled in,
  the template kept and the object synced, a changed template put again)
  and in unit tests (`hooks_test.go`: ARN, rendering, template keeping,
  not-found handling, and `sdkDelete` against a stand-in server).
- **Fake gaps, stated plainly:** moto 5.2.5 has no `DeleteFileSystemPolicy`
  (it answers 500), so the delete is proven only by the stand-in unit test,
  not end to end. The same gap means a `FileSystem` object with no policy
  cannot sync on moto (the `FileSystem` kind sends that delete), so the e2e
  test names the file system by `fileSystemID`; `fileSystemRef` is ACK's
  generated resolution and is for the live run to show. Not yet run live.
- Charts that can adopt it (catalog, allow_alpha): `efs`.

### 6.49 `s3.aws.hfl.dev` `Object`

One object in an S3 bucket: Terraform's `aws_s3_object`, in three of the
catalog's tracked modules (section 5, rank 17). S3 objects have no
CloudFormation type, so Cloud Control cannot serve them, and ACK's
s3-controller (`v1.16.0`, and `main` read-only 2026-11-23) has no kind for
them; its generator ignores `Object`. Built to open question 27's answer
(2026-11-23).

**Hand-written** on ACK's runtime (`PutObject`'s body is a stream the
generator does not map), on the `RolePolicyAttachment` skeleton by way of
`ResourceTag`'s, in our s3 manager beside the fixed `Bucket`
(`services/s3/pkg/resource/object`). S3's own `Object` shape, which no
`Bucket` field uses, is ignored in `generator.yaml` so the kind can take
the name.

- **Content:** exactly one of `content` (text), `contentBase64` (bytes)
  and `contentFrom` (a key of a ConfigMap, from `data` or `binaryData`, or
  of a Secret), checked by the CRD. `contentFrom` is resolved on every
  reconcile, as a reference is, and never written into the stored spec.
  The SHA-256 of what was put is kept in the annotation
  `s3.aws.hfl.dev/last-content-sha256`. A ConfigMap or Secret whose
  value changed is compared with S3 on the next reconcile.
- **Drift:** `HeadObject` reads the headers, ETag and version. When the
  ETag matches the last-put receipt, the controller compares the stored
  SHA-256 with the desired content. Otherwise, when the length matches,
  an ETag-conditional `GetObject`
  compares the content by SHA-256, reading at most the desired length
  plus one byte. A matching object can be adopted without creating a
  new S3 version. A read to prepare deletion uses `HeadObject` alone.
  The headers the spec gives (`contentType`,
  `cacheControl`, `contentDisposition`, `contentEncoding`,
  `contentLanguage`, `serverSideEncryption`, a KMS key given as an ARN,
  `storageClass`) and the user `metadata` are compared with
  `HeadObject`'s; a header the spec leaves out takes S3's default, which
  is no drift. Any change but the tags is a new `PutObject` (S3 changes an
  object's headers only by a put); the tags alone go through
  `PutObjectTagging` or `DeleteObjectTagging`. ACK's default tags are not
  added (an object takes ten tags at most).
- **Bucket:** `bucketName`, or `bucketRef` to ACK's `Bucket`
  (`s3.services.k8s.aws`), read as unstructured once synced (s3-controller
  is not a module here); its `spec.name`. Our fixed `Bucket`
  (`s3.aws.hfl.dev`) is reached by `bucketName`. The bucket and the key
  are immutable: once the status has the object's ARN, a `bucketRef` that
  comes to name another bucket is refused with `ACK.Terminal`.
  The recommendation's `kmsKeyRef` is not built: the key
  is `kmsKeyID` (an ID, alias or ARN); a reference to ACK's KMS `Key`
  from the s3 manager is a later addition.
- **Delete:** `DeleteObject`, the current version only (in a bucket with
  versioning S3 keeps a delete marker and the older versions, as
  Terraform's default); `retain` keeps the object. The bucket comes from
  the ARN in the status, so the delete does not need ACK's `Bucket`. When
  that ARN cannot be read, the delete stops with an error. The ARN is
  recorded only for an object this one manages or adopts, never for one
  it only reads (`read-only`) or was refused.

**Proven on moto** (`TestS3Object`): inline content with headers,
metadata and tags in ACK's `Bucket` by `bucketRef` (the reference not
written back); nothing put again on a resync (the object's
`LastModified` unchanged across two resyncs); a content change put, a tag
change alone not (the ETag unchanged); an object put outside Kubernetes
put back; `contentFrom` a ConfigMap put again when only the ConfigMap's
value changes; binary content from a Secret; the CRD refusing two
contents and a changed key; delete, `retain`, and delete once ACK's
`Bucket` is gone. Unit tests: the body,
the tags header, the comparisons, and the resolution of `bucketRef` and
`contentFrom` (`sdk_test.go`). **Not proven:** real S3 (live run
pending): SSE-KMS (S3 then returns an ETag that is not the content's MD5,
which the drift check does not need), a bucket with Object Lock, and an
object over the API server's object size.

### 6.50 `ec2.aws.hfl.dev` `KeyPair`

The Upjet gap list's rank 12 (`aws_key_pair`, tier 1, tested by Upjet's
maintainers; foundation F06 named pull request #396). ACK's ec2-controller has it
only in pull request #396 (open, head `91d99b7a`, 2026-11-13; `main`
`de423fc` and `v1.25.1` still ignore `KeyPair`), so it is built here from
that pull request's code (section 3, 2026-11-24) and retires when ACK
releases it. `cloudcontrol/excluded.yaml` keeps `AWS::EC2::KeyPair` off
the Cloud Control route, so it is not built both ways.

- **Copied** (`UPSTREAM.md`): the pull request's `generator.yaml` entry
  (`ImportKeyPair` as the create, `CreateKeyPair` ignored so the private
  key never leaves its owner; `DescribeKeyPairs` read by name until the
  status has the ID; tags from `CreateTags`; `keyName` and
  `publicKeyMaterial` immutable, the key never written back, since
  `DescribeKeyPairs` does not return it), its two hook templates and its
  `hooks.go` (`customUpdateKeyPair`: tags only) and `hooks_test.go`, with
  our import paths. Generated by our generator at its pin (`v0.67.0`; the
  pull request regenerated with `v0.68.0`): `sdk.go`, `delta.go`,
  `resource.go`, `references.go` and `tags.go` are the pull request's
  files but for the import paths, and `manager.go` but for the API
  group. Adding the resource also brings timestamp fields into a hundred
  of the EC2 model's unused shapes in `types.go` (the generator's output;
  no CRD changes but the new one).
- **Proven on moto** (`TestKeyPair`): an ed25519 public key imported with
  tags, the status's ID (`key-...`) and fingerprint, tags changed in
  place, `keyName` and `publicKeyMaterial` refused by the CRD once set,
  the key pair deleted. The pull request's unit tests pass on our
  generated code (`services/ec2/pkg/resource/key_pair`).
- **What moto does differently** (section 4.4): it answers a malformed
  key with `InvalidKeyPair.Format`, where AWS's code is
  `InvalidKey.Format` (the terminal code the pull request lists), so on
  moto a bad key is retried rather than terminal; and after a delete it
  answers `DescribeKeyPairs` by ID with an empty list, where AWS answers
  `InvalidKeyPair.NotFound` (both read as not found).
- **Not proven:** adoption (the pull request's e2e has a case; an adopted
  key pair has no `publicKeyMaterial`, so it cannot be re-imported) and
  any live run (`docs/live-runs.md`; the live-test role's policies gain
  `ec2:ImportKeyPair`, `ec2:DescribeKeyPairs` and `ec2:DeleteKeyPair`).

### 6.51b `AWS::Budgets::Budget` (HFL-1558)

Added by hand to `cloudcontrol/types.yaml` (2026-12-22); three recursive
`FilterExpression` operators accept any shape, and the expression is
replaced whole on update. Schema fake only; a live run is owed.

### 6.51c `AWS::SecretsManager::RotationSchedule` (HFL-1578)

Served as a Cloud Control kind (2026-12-22) rather than as fields on a copy
of ACK's `Secret` from secretsmanager-controller pull request #69 (open):
the kind leaves ACK's `Secret` alone, and retires if ACK ships rotation.
`rotationRules` is replaced whole and `rotateImmediatelyOnUpdate` goes with
every update. Schema fake only; a live run is owed. `hostedRotationLambda`
needs a CloudFormation transform, which Cloud Control does not apply (not
tried): name an existing function in `rotationLambdaARN`. Give `secretId` as
the ARN: if the handler reads a name back as an ARN, the create-only
difference is terminal (not checked).

### 6.51d Five types with free-form nodes (HFL-1580)

IoT `Policy`, API Gateway `Model`, Redshift Serverless `Snapshot`, EMR
`InstanceFleetConfig` and Bedrock AgentCore `GatewayRule`, added by hand to
`cloudcontrol/types.yaml` (2026-12-22): the batch tool refuses their
preserve-unknown nodes or skipped rules, which Cloud Control itself checks.
Schema fake only; live runs are owed. `CloudFormation::Stack` stays out: a
kind that runs any template is a security call for the builder.

### 6.51e The rest of the types the batch tool skips (HFL-1659)

Twenty-eight types added by hand to `cloudcontrol/types.yaml` (2026-12-23) for the
same reason as 6.51d: a free-form JSON node, or a rule CEL cannot state.
Schema fake only; live runs are owed, and several need a paid service
(FSx, EMR). A resource policy's document is an open JSON object, as in
ACK's own kinds. Two more stay out, with the reason in
`cloudcontrol/excluded.yaml`: Amplify UI Builder `Component` and IoT
TwinMaker `Entity`. OpenSearch Serverless `Index`:
a change to only `refreshInterval` or `knnAlgoParamEfSearch` is not sent,
as AWS never returns either (docs/cloudcontrol.md, write-only values inside
a property AWS returns); change another setting with it.

### 6.51f `AWS::EMR::Cluster` and `AWS::Backup::BackupAccessPoint` (HFL-1582)

Added by hand to `cloudcontrol/types.yaml` (2026-12-23), after the changes
to the reconciler they needed first (docs/cloudcontrol.md, section 3):

- **A cluster that ended is not started again** (`endsItself`). A cluster
  stops after its last step, or when idle. Making again what is gone, as for
  every other kind, would start and bill a new one each time.
- **An edit to a create-only value AWS never returns is refused**
  (`additionalInfo`, `accessPointPolicy`). It would have been ignored with
  the object still synced: an account taken off an access policy would have
  kept its access.
- **A secret inside a create-only object is not compared or named.** The
  first review found that any edit to a cluster with Kerberos attributes was
  refused, with the passwords in the condition's message.
- **A size an autoscaler sets is not drift.** Each resync would have resized
  a running cluster.

Known limits:

- `steps` and `bootstrapActions` are read when the cluster is made; `Step`
  and `InstanceFleetConfig` or `InstanceGroupConfig` are kinds of their own
  for later ones.
- The three Kerberos passwords are Secret references, read when the cluster
  is made; a Secret changed later changes nothing.
- AWS refuses to delete a cluster with `instances.terminationProtected`; the
  object waits until it is turned off.
- An `instanceCount` edited while an autoscaler sizes the group is not sent.
- Declare task groups in one place: the cluster's `taskInstanceGroups`, or
  `InstanceGroupConfig` objects with that field left out. With both, the
  cluster sees the other's group as drift.
- Under managed scaling, declare them on the cluster: an
  `InstanceGroupConfig` cannot see the cluster's policy, and would set its
  own size back. Under its own automatic scaling policy it does not.

**IAM:** the cluster's create passes roles (`iam:PassRole`) and may make
EMR's service-linked role; the generated policy lists both as sensitive.
**Not proven:** AWS itself. Schema fake only; a live run needs a paid cluster
and is owed. What Cloud Control returns for a resized group is from the
schema, not seen.

### 6.51g Types our fake could not make, and `AWS::Lex::Bot` (HFL-1582)

Five types added to `cloudcontrol/types.yaml` (2026-12-23). Schema fake only;
live runs are owed.

- **DataZone `UserProfile`, MediaConnect `SourceEndpoint` and
  `DestinationEndpoint`.** The kinds were right and the fake was wrong: it
  filled a status object that is one of several shapes with a string.
- **QuickSight `RefreshSchedule`.** Its identifier has a part inside an
  object (`schedule.scheduleId`), which the schema does not mark required
  and the fake's example left out. Give it: AWS needs it. The reconciler now
  reads such a part from the spec and from `adoption-fields`
  (`TestNestedIdentifier`), which S3 `StorageLens` gains too.
- **Lex `Bot`.** All its 57 free-form nodes are one leaf: a slot value's
  nested values, which are the same shape again. Everything else is checked.
  Its CRD is 242 KB as stored, the largest here, against the API server's
  1.5 MB limit. AWS never returns `botLocales` (the intents and slots), so a
  change made to them outside is not seen; an edit is sent. Its write-only
  properties go with every update: the update handler may delete locales,
  so one without them could empty the bot. For the same reason an adopted
  bot is not updated until its object declares `botLocales` or
  `botFileS3Location` (`TestAdoptedBotNeedsItsLocales`). Not seen on AWS.

SageMaker `Device` had the same gap as `RefreshSchedule`, but AWS ended
SageMaker Edge Manager on 2024-04-26 and its API no longer works: no kind
(`noKind`). `DeviceFleet`, served since batch 15, is of the same service.

### 6.51h Values AWS rewrites, and three types (HFL-1582)

A schema's `propertyTransform` says how AWS rewrites a value it is given.
The comparison did not read it (2026-12-23), so a Neptune cluster declared
as `MyCluster`, which AWS keeps as `mycluster`, was refused as a create-only
change once made, and a rewritten value that can change was sent again on
every resync. Of 118 such values on the kinds served, 86 are now read
(`cloudcontrol/pkg/cfn/transform.go`): 42 kinds served before gain it, on a
create-only value for 30 of them. The other 32 are in forms not read, such
as a subnet's CIDR block; the generation report lists them by type. Each
only widens what counts as the declared value, and the declared one is what
is sent.

It unblocked two types, and Secret references inside a write-only object a
third. Schema fake only; live runs are owed:

- **Keyspaces `Type`** (`AWS::Cassandra::Type`): AWS lower-cases its field
  types, which are create-only.
- **ODB `CloudVmCluster`**: AWS cuts two create-only ARNs to IDs.
- **SES `MailManagerIngressPoint`**: `ingressPointConfiguration.smtpPassword`
  is a Secret reference. The object around it is write-only, so it is sent
  whole when it or the Secret changes.

### 6.51a Types that waited on ACK pull requests, through Cloud Control (HFL-1556)

SSM `Association`, APS `Scraper`, Bedrock `KnowledgeBase`, ElastiCache
`GlobalReplicationGroup`, Kinesis `StreamConsumer` and OpenSearch
Serverless `SecurityConfig` are served as Cloud Control kinds (2026-12-22),
in place of the ACK-generated route the ranking above names. Each retires
when ACK ships its kind. Schema fake only. Cassandra `Type`, left out here, is
built in section 6.51h.

**Redshift stopped waiting on upstream, 2026-12-22** (HFL-1548; section
3). redshift-controller has no release; its `main` (`7b7f62e`) has
`Cluster`, `ClusterParameterGroup` and `ClusterSubnetGroup` and ignores
every other resource. The eleven types it ignores that Cloud Control can
provision are served as Cloud Control kinds
(`redshift.cloudcontrol.aws.hfl.dev`: `EndpointAccess`,
`EndpointAuthorization`, `EventSubscription`, `Integration`,
`QEV2IdcApplication`, `RedshiftIdcApplication`, `ScheduledAction`,
`Snapshot`, `SnapshotCopyGrant`, `SnapshotSchedule`, `UsageLimit`), on the
schema fake only; each retires when ACK ships it. The three on upstream's
`main` are to be ACK-generated here from that code.

### 6.51 `redshift.aws.hfl.dev` `Cluster`, `ClusterSubnetGroup`, `ClusterParameterGroup`

redshift-controller has no release. Read 2026-12-22: `main` (`7b7f62e`)
has these three and ignores every other resource, so by section 3 they are
served here from that code (HFL-1548), and retire when ACK releases it.

- **Copied** (`UPSTREAM.md`): `generator.yaml`, `metadata.yaml`, the hook
  templates and the hand-written `hooks*.go`, import paths only. Generated
  by our generator at its pin (`v0.67.0`; upstream's is `v0.69.0`) from the
  same models (`v1.47.3`): the generated `sdk`, `delta`, `manager`,
  `references`, `resource` and `tags` files equal upstream's but for import
  paths and API group.
- **Proven on moto** (`TestRedshift`): the groups and a single-node cluster
  made with references between them, then deleted. Upstream's unit tests
  pass on our generated code.
- **Not proven:** every modify (moto has no `ModifyClusterSubnetGroup`,
  `ModifyClusterParameterGroup` or `ModifyClusterIamRoles`), the managed
  master password, final snapshots and any live run.
- **Where the manager runs:** an `ACKContext` naming `redshift` runs it.
  Beside ACK it runs next to an ACK redshift-controller, which has no
  release to install yet.

Two behaviours to know (both as upstream): a `Cluster` is not deleted
until it carries `redshift.services.k8s.aws/skip-final-snapshot` or
`final-snapshot-identifier`, and a changed `masterUserPassword` Secret or
reference is not sent to AWS.

### 6.52 `cloudwatchlogs.aws.hfl.dev` `LogGroup` `spec.metricFilters`

The metric filter gap (section 5, rank 9; open question 1), filled on our
copy of `LogGroup` from cloudwatchlogs-controller pull request #61 (open,
head `19597c9`, read 2026-12-22), by section 3's rule.

- **Differs from the pull request:** there, an omitted list deletes every
  filter the group has. Here it leaves them alone, so an existing object
  does not delete filters made elsewhere when the field arrives.
- **Proven on moto** (`TestLogGroupMetricFilters`): filters put and
  deleted; a group with no list keeps an outside filter. A change in place
  is unit-tested only: moto 5.2.5's `PutMetricFilter` adds a second filter
  of the same name, where AWS replaces it.
- **Not proven:** a live run; dimensions and default values against AWS.

### 6.53 `elbv2.aws.hfl.dev` `ListenerCertificate`

Built 2026-12-23 (HFL-1582). One extra (SNI) certificate on an ELBv2
listener. ACK's elbv2-controller (`v1.9.0`, and `main` `846e2f5`) has
`LoadBalancer`, `Listener`, `Rule` and `TargetGroup`, no
`ListenerCertificate`, and no open pull request for one. ACK's `Listener`
manages only the default certificate, so the two do not fight. A new
service, `services/elbv2`.

- **Generated** from `AddListenerCertificates` (create) and
  `RemoveListenerCertificates` (delete), mapped in `generator.yaml`. Small
  hooks put the one certificate in each call's list, and take
  `ListenerNotFound` on delete as done. The read is hand-written
  (`hooks.go`), about one file; the rest is the generator's.
- **Read:** every page of `DescribeListenerCertificates`. Present only
  when the certificate is listed with `IsDefault` false. A listener that
  is gone reads as not found.
- **The default certificate** is a terminal error, also when AWS lists it
  as an extra one too. An object naming it is never made or removed; being
  deleted, it is released with no call.
- **References:** `listenerRef` (ACK's `Listener`) and `certificateRef`
  (ACK's ACM `Certificate`), both by `status.ackResourceMetadata.arn`.
  acm-controller is not a Go module here: `pkg/ackmirrors` has the fields a
  reference reads, as ElastiCache's does for SNS. ACK's `Certificate` is synced before
  it is issued (section 5); the add is then retried until ELB takes it.
- **Immutable:** all four fields (CRD rules). There is no update. The
  generator's rule covers the ARNs only; `hack/generate.sh` adds the rules
  for the references, because a changed one would add the new certificate
  and leave the old one served. To move to a new certificate, make a second
  object, then delete the first.
- **What was attached:** `status.attachedListenerARN` and
  `status.attachedCertificateARN`. A delete removes that pair, whatever the
  references mean by then. ACK's runtime deletes also when a reference does
  not resolve, as when the `Certificate` is deleted first (ACM refuses that
  while a listener uses it, so it stops being synced); without the record,
  the object went and the certificate stayed. When a referenced object is
  replaced under the same name, the object is in a terminal error while the
  attached certificate is still there, and follows the reference once it is
  gone.
- **Adoption:** `adoption-fields` `listenerARN` and `certificateARN`.
- **Where the manager runs:** beside ACK's elbv2-controller, or through an
  `ACKContext` naming `elbv2`. ACK's own elbv2-controller is not run per
  environment (section 7.7).
- **IAM:** `elasticloadbalancing:AddListenerCertificates`,
  `DescribeListenerCertificates` and `RemoveListenerCertificates`.
  **RBAC:** `get`, `list` on ACK's `Listener` and `Certificate`.
- **Proven on moto** (`TestListenerCertificate`): add by ARN and by
  references, put back after an outside removal, changed references
  refused, the default refused and left in place, retain, adoption, delete,
  and delete after the listener or the referenced `Certificate` is gone.
  Unit tests cover the pages, the default, create, delete and a replaced
  reference. The certificates are IAM server certificates, which a listener
  takes as it does ACM's.
- **moto 5.2.5 differs:** `DescribeListenerCertificates` ignores
  `PageSize` and never pages; adding a certificate twice lists it twice;
  `RemoveListenerCertificates` removes the default certificate, which AWS
  refuses.
- **Not proven:** a live run; paging against AWS; AWS Emulator. The test
  skips a live run, and its file (`_fakeonly_test.go`) is left out of the
  live-test role, until its network and load balancer carry the run's mark
  and the sweeper knows them.

### 6.54 `lakeformation.aws.hfl.dev` `DataLakeSettings`

Built 2026-12-23 (HFL-1582). An account's Lake Formation settings in one
Region (`aws_lakeformation_data_lake_settings`). ACK has no Lake Formation
controller to extend, and Cloud Control does not provision the type. A new
service, `services/lakeformation`.

- **Generated** from `PutDataLakeSettings` (create and update) and
  `GetDataLakeSettings` (read). The settings are custom fields and their
  handling is hand-written (`hooks.go`). The SDK client is
  `service/lakeformation` `v1.58.0`, the one on this repository's core
  version.
- **Read, change, write.** `PutDataLakeSettings` replaces every setting, and
  empties one left out of the call: an object naming one administrator would
  drop the others and take new databases and tables away from IAM. So each
  write starts from the settings as they are, and what the object leaves out
  keeps its value. Nothing is written when nothing differs. The generated
  create, which would send the object's fields alone, never runs.
- **Five additive lists** (decision A3, 2026-11-10, as `Organization`'s,
  section 6.28): `dataLakeAdmins`, `readOnlyAdmins`,
  `externalDataFilteringAllowList`, `trustedResourceOwners` and
  `authorizedSessionTagValueList`. `status.owned...` is what the object put
  there or took on, all it ever removes; `status.unmanaged...` is the rest,
  reported for import. **Unlike `Organization`'s, an emptied list removes
  what the object owns:** an administrator taken off the list must not stay
  one because they were the last. An object owns only what it lists while
  ACK manages it and may write: one that observes, or is read-only, takes on
  nothing, and a take-over starts with nothing owned. Otherwise an observer
  that listed another's administrator, and later managed, could remove them.
  Under `observe`, an emptied list shows as drift.
- **Each write is logged** with the old and new value of what it changes;
  nothing else keeps the old one.
- **Two booleans for two lists.** AWS takes two values for each default
  permission, none and `ALL` to `IAM_ALLOWED_PRINCIPALS`, and an empty list
  is the same as an unset one in ACK's types. `useOnlyIAMForNewDatabases`
  and `useOnlyIAMForNewTables` say it, after the console's settings.
- **`parameters`** changes the keys it lists. A key, or a boolean, taken out
  of the spec keeps its last value.
- **Never deleted.** Lake Formation has no call for it. The object needs
  ACK's `deletion-policy: retain` (`config/admission/retain-only.yaml`), and
  deleting it leaves the settings, its administrators with them: empty the
  lists first to remove those.
- **An unknown principal** is an error the controller tries again, not a
  terminal one: a role made beside the settings takes a moment to be known.
- **Where the manager runs:** only for an environment whose `ACKContext`
  names `lakeformation`, as that environment's role. ACK has no controller
  to run it beside, and beside another service's it would give that
  controller's role the data lake (`Beside`, `pkg/operator`).
- **IAM:** `lakeformation:GetDataLakeSettings` and `PutDataLakeSettings`.
  The put can make anyone an administrator of the data lake, so
  `pkg/ackiam` lists it as sensitive. **RBAC:** the kind's own.
- **Proven on moto** (`TestDataLakeSettings`), on an account with every
  setting in use: added to and the rest kept, put back after an outside
  change, removed when taken off the list, the last one too, kept on delete,
  refused without the annotation, untouched under `observe`, and another's
  administrator kept when an observer that listed them starts to manage. Unit tests
  also check that the comparison differs exactly when a write would change
  something.
- **Not covered:** `IdpSettings`, newer than this SDK version; AWS keeps it
  when a call leaves it out. Another account's catalog. References to ACK's
  `Role`: administrators are ARNs.
- **Known limit:** Lake Formation has no version to write against, so a
  change someone else makes between the read and the write, two calls apart,
  is lost.
- **Not proven:** AWS itself, and never by a live run (`docs/live-runs.md`);
  AWS Emulator.

### 6.55 `pinpoint.aws.hfl.dev`: an app, its channels, event stream and templates

Built 2026-12-23 (HFL-1582), ten kinds: `App`, `GCMChannel`, `ADMChannel`,
`BaiduChannel`, `APNSChannel`, `APNSSandboxChannel`, `APNSVoipChannel`,
`APNSVoipSandboxChannel`, `EventStream` and `PushTemplate`. ACK has no
Pinpoint controller, and Cloud Control does not provision the types. A new
service, `services/pinpoint`; the SDK client is `service/pinpoint`
`v1.48.12`, the one on this repository's core version.

Pinpoint's campaigns, segments and journeys ended on 2026-10-30. Its apps,
push channels and push templates go on, as AWS End User Messaging Push,
through the same API.

- **A channel's write replaces it**, so every edit sends the whole channel,
  credentials included. One that is there already is refused unless adopted:
  the read needs only the app.
- **Credentials are Secret references.** AWS returns GCM's and Baidu's API
  key in plain text as `Credential`; the generator is told to leave it out,
  so it is not in the CRD. A new value in the same Secret key is not seen:
  point the object at another key, or change another field. AWS does not
  return `teamID`, `bundleID` or `tokenKeyID` either, so a change made to
  them outside is not seen.
- **Tags are read with their own call.** The app's read has a field for
  them, but left empty (as moto leaves it) it would clear the tags the
  object declares.
- **SMS, voice and email** came next, the same day: `SMSChannel`,
  `VoiceChannel`, `EmailChannel`, `SMSTemplate` and `EmailTemplate`. AWS
  sends through these channels only for accounts that used them before
  2025-05-20; for a new account the kinds to use are End User Messaging's
  (`smsvoice.cloudcontrol.aws.hfl.dev`) and SES's.
- **Not covered:** `ApplicationSettings` (limits and quiet times of
  campaigns, which have ended), and `VoiceTemplate`, which CloudFormation has
  no type for, so the coverage does not count it.
- **Proof:** `TestPinpoint`: the app and the event stream on moto, the
  channels and the templates on a fake in the test, as moto has none. No live
  run: the push channels need real credentials from Google, Apple, Amazon and
  Baidu, and SMS, voice and email an account that used them before 2025-05-20.

## 7. The operator: ACK's identity, beside ACK's controller

### 7.1 How ACK's controllers get their identity (read at the pins)

- **IRSA.** ACK's chart creates the ServiceAccount `ack-<service>-controller`
  with `serviceAccount.annotations`, normally `eks.amazonaws.com/role-arn`.
  EKS's pod identity webhook then injects a projected token and
  `AWS_ROLE_ARN`. The role's trust policy names the ServiceAccount by
  namespace and name (`sub: system:serviceaccount:<ns>:<name>`).
- **EKS Pod Identity.** An association, per cluster, namespace and
  ServiceAccount, to a role. The pod identity agent serves the
  credentials.
- **A credentials Secret.** `aws.credentials.secretName` mounts a shared
  credentials file and sets `AWS_SHARED_CREDENTIALS_FILE` and
  `AWS_PROFILE`.
- **On top of that base identity, per resource**, the runtime
  (`pkg/runtime/reconciler.go`) can assume another role:
  - CARM: a namespace annotated `services.k8s.aws/owner-account-id`
    looks up a role ARN in the `ack-role-account-map` ConfigMap, in the
    controller's own namespace;
  - team CARM: `services.k8s.aws/team-id` and `ack-role-team-map`, behind
    a feature gate;
  - `IAMRoleSelector` objects, behind a feature gate.

  These target roles trust the base role, not a ServiceAccount.

So "the same AWS identity" means three things:

- the same base IAM role;
- the same CARM ConfigMaps, which means the same namespace;
- the same flags and feature gates.

Beside-ACK resource calls require a target role. The base role is used to
assume it. A missing tenant role holds reconciliation with
`TenantRoleRequired`; retain and abandon can still release the object.
An installation dedicated to one tenant can explicitly select the base
identity by annotating the source ACK Deployment
`aws.hfl.dev/allow-base-identity: "true"`. This switch works with both
`own` and `ack` service accounts. Annotation-driven extensions cannot
resolve per-object roles. In beside-ACK mode they hold AWS calls unless
the source permits its base identity. In an `ACKContext` they use the
environment role.

```mermaid
flowchart LR
    Deployment["Source ACK deployment"] --> Manager["Beside-ACK manager"]
    Resource["Kubernetes AWS resource"] --> Manager
    Manager --> Selection{"CARM or IAMRoleSelector selects a tenant role"}
    Manager -->|Annotation-driven extension| Base
    Selection -->|Yes| Tenant["Assume tenant role and call AWS"]
    Selection -->|No| Base{"Source explicitly allows base identity"}
    Base -->|Yes| AWS["Call AWS as the base role"]
    Base -->|No| Held["TenantRoleRequired"]
```

### 7.2 What ours does

`pkg/operator`, deployed by `config/operator`:

1. **Finds ACK controllers** by the chart's label
   `app.kubernetes.io/name: <service>-chart`, or by the annotation
   `aws.hfl.dev/ack-service`, for each service we extend. A service ACK
   has no controller for runs beside the controller `Beside` names, with
   its identity: `scheduler` beside `eventbridge` (open question 8).
2. **Runs our manager in the same namespace.** The manager is
   `ack-extensions-<service>-manager`, and gets:
   - the controller container's **arguments**, minus the three flags that
     name ACK's kinds, which our runtime would reject;
   - its **environment**, so region, endpoints, watch namespace and
     selectors, CARM, feature gates, deletion policy and the credentials
     file stay the same;
   - the **volumes it mounts**, and its pod placement and security
     context.

   It reads the same CARM ConfigMaps, because `ACK_SYSTEM_NAMESPACE` is
   the same namespace.
3. **Identity `own` (the default).** Our ServiceAccount
   `ack-extensions-<service>-manager` carries ACK's ServiceAccount's
   `eks.amazonaws.com/*` annotations. AWS needs one more grant per base
   role (README, "AWS identity"). After that, CARM and selector roles work
   unchanged, because they trust the base role.
4. **Identity `ack`** (`--identity=ack` or `aws.hfl.dev/identity: ack` on
   ACK's Deployment): our manager runs as ACK's ServiceAccount, and
   ACK's ServiceAccount is bound to our manager's role. No AWS change.
5. **Binds the manager's ClusterRole** (`config/rbac`, generated from the
   markers) and a leader-election Role in the namespace.
6. **Cleans up.** Everything it makes carries
   `app.kubernetes.io/managed-by: ack-extensions-operator` and is deleted
   when ACK's controller goes. Namespaced objects also carry an owner
   reference to ACK's Deployment.
7. **An organization-scoped controller runs alone** (section 7.5).
   Beside ACK's organizations-controller, the operator runs our manager
   only while no other ACK controller (one we extend or not) shares its
   namespace; otherwise it runs none, removes one it ran, and records a
   Warning event, `SharedNamespace`, on that controller's Deployment.
   The account-level managers in that namespace are not affected.
8. **The operator holds no AWS credentials.** It may bind only our two
   manager ClusterRoles (RBAC `bind` by name). It does create
   ServiceAccounts carrying a role ARN, copied only from ACK's
   ServiceAccount in the same namespace. Kubernetes RBAC cannot narrow
   that further. Anyone who may create ServiceAccounts there could do
   the same, but it is a reason to run the operator only where ACK's
   namespace is trusted.

A static bundle was the alternative. It is cheaper, but it would have to
repeat each ACK installation's region, endpoint, watch scope, CARM
setting, feature gates and credentials by hand, and fall out of step
when ACK's chart values change. The operator reads them from ACK's
Deployment. It is about 400 lines.

### 7.3 Kubernetes rights compared (ACK rds-controller `v1.14.2`'s chart)

| | ACK's controller (`ack-rds-controller`) | our manager, identity `own` |
| --- | --- | --- |
| ACK's rds kinds (DB instances, clusters, proxies, snapshots, ...) | full control | read only (`dbproxies`, `dbinstances`, `dbclusters`, for references) |
| our kinds | none | full control (`*.rds.aws.hfl.dev`) |
| ConfigMaps and Secrets, cluster-wide | get, list, watch, patch | get, list, watch, patch (the runtime's own rule: Secret references and field exports) |
| namespaces; `fieldexports`, `iamroleselectors` | yes | yes (the runtime) |
| other services' kinds | read of `ec2`, `iam`, `kms` kinds it references | none |

With identity `ack`, our manager gets the left column plus our kinds:
full control of every ACK rds object, so it could delete a database's
`DBInstance`. ACK's controller also gets our kinds. The difference is
smaller than on Google Cloud: ACK's controller has no cluster-wide
webhook or core rights. But `own` still keeps ACK's databases out of our
manager's reach. Both columns hold the runtime's cluster-wide Secret read
and patch; that is ACK's design, not ours.

One manager has more: the iam manager also creates and deletes Secrets,
cluster-wide, for `AccessKey` (6.30): it makes one Secret per key, owned
by the object, and deletes only one its object owns. With identity `ack`
that right comes to ACK's iam-controller's ServiceAccount with our role.

### 7.4 What was proven

**`TestReconcile`, against envtest:**

- no manager before ACK's ServiceAccount exists;
- identity `own`:
  - our ServiceAccount carries ACK's role ARN, and no non-identity
    annotation;
  - the manager has ACK's arguments without the three kind flags, ACK's
    environment and its credentials volume (not an unused one);
  - it is owned by ACK's Deployment and bound to our ClusterRole;
- no manager for an ACK controller we do not extend (s3);
- switching to identity `ack`: ACK's ServiceAccount, ours removed, the
  binding moved;
- ACK's controller removed: everything of ours is deleted.

**`tests/operator/run.sh` (`task operator-e2e`) on kind** (kindest/node
v1.37.0; last run 2026-11-09 on a Spot VM, e2-standard-8, by
`../offload`), with moto in the cluster and ACK's **real** rds-controller
`v1.14.2` installed from its own chart, with a credentials Secret and an
IRSA role annotation:

```text
== cluster ack-extensions-operator
== images
ok: moto and public.ecr.aws/aws-controllers-k8s/rds-controller:1.14.2 loaded
== fake AWS
ok: moto ready in fake-aws
== ACK's rds-controller v1.14.2, from its own chart
ok: ACK's controller ack-system/ack-rds-rds-chart running as ack-system/ack-rds-controller
== ours: config/default by ko
ok: CRDs installed: scalingpolicies.autoscaling, scheduledactions.autoscaling, rolepolicyattachments.iam, permissions.lambda, dbproxytargets.rds, dbroleassociations.rds, optiongroups.rds (*.aws.hfl.dev); operator running
== identity own: our manager beside ACK's, as ACK's role
ok: manager ack-system/ack-extensions-rds-manager rolled out
ok: manager pod runs as ack-system/ack-extensions-rds-manager, annotated with ACK's role arn:aws:iam::123456789012:role/ack-rds-controller
ok: same credentials Secret (aws-creds), region (us-west-2) and endpoint as ACK's controller
ok: no autoscaling, iam or lambda manager: none of their ACK controllers is installed
ok: rights: ours manages *.rds.aws.hfl.dev and only reads ACK's rds kinds and Roles; ACK's controller has nothing of ours
== gap kinds reconcile against moto
ok: port-forward to moto
ok: DBProxyTarget default/app-db synced through the manager on kind
ok: OptionGroup default/app-mysql synced through the manager on kind
ok: DBRoleAssociation default/app-db-s3-import synced through the manager on kind
ok: in moto: app-proxy targets ['app-db'] ; app-mysql options ['MARIADB_AUDIT_PLUGIN'] ; app-db roles [('app-db-s3', 's3Import')]
== identity ack: share ACK's ServiceAccount
ok: manager switched to ack-system/ack-rds-controller
ok: our ServiceAccount removed
ok: shared: ACK's ServiceAccount now also manages our kinds
ok: back to identity own
all checks passed (cluster ack-extensions-operator left running; kind delete cluster --name ack-extensions-operator)
```

On the way, `kubectl auth can-i get roles.iam.services.k8s.aws` answered
"no" although our ClusterRole grants it. ACK's iam CRDs are not on this
cluster, so kubectl could not resolve the resource and asked about a
core resource of that literal name. The checks of ACK's `Role`s now use a
SubjectAccessReview, which names the group and resource itself.

Also on the way: moto crash-looped on kind because a Service named `moto`
makes Kubernetes set `MOTO_PORT=tcp://...` in the pod, which moto reads
as its port (`enableServiceLinks: false` in `config/fake-aws`). An image
known only by digest loads into kind under a placeholder name, so the
script checks the tag's digest and loads by tag.

**The organization-scoped guard** (`TestReconcileOrganizationScoped`
against envtest; `tests/operator/run.sh` on kind, 2026-11-09, with ACK's
real organizations-controller `v1.7.0` from its own chart): beside ACK's
rds-controller in `ack-system` it gets no manager and a `SharedNamespace`
Warning event, and the rds manager keeps running; moved alone into
`ack-organizations-system` (no role annotation, as for Pod Identity) it
gets one, whose ServiceAccount carries no IRSA annotation, and a `Policy`
syncs through it against moto. In envtest, ACK's s3 controller (one we
do not extend) also counts, and the manager comes back once the
namespace is the controller's alone. On the way, the `aws.hfl.dev/source`
label (the ACK Deployment's `namespace.name`) passed a label value's 63
characters for a controller in `ack-organizations-system`, and every
object was refused; past 63 it is now the start and a hash. And two
checks of `run.sh` had been joined on one line, so the check that ACK's
controller holds none of our kinds' rights had not run since it was
written; it runs again, and passes.

**Not proven, and not possible on kind:**

- IRSA and EKS Pod Identity themselves: the webhook and agent exchanging
  the pod's token for the role's credentials;
- that AWS would authorise the role, since moto does not enforce IAM.

What is proven is everything on our side of that:

- our pod presents a ServiceAccount carrying exactly ACK's role
  annotation, in ACK's namespace, with ACK's credentials file;
- on EKS, the one extra trust-policy entry or association then applies to
  it.

### 7.5 An organization-scoped identity (open question 11, answered)

The Organizations kinds act on the whole organization, so they get an
identity scoped to it, and nothing else does:

- **The install.** ACK's organizations-controller (which our operator
  finds by its chart label) installed alone in a namespace kept for
  organization-level objects, `ack-organizations-system` by convention,
  with a role in the management account (or a delegated administrator's
  account), `ack-organizations-controller`. The operator then runs
  `ack-extensions-organizations-manager` there, with that role (section
  7.2), and no other namespace gets an Organizations manager. Account-level
  ACK controllers (iam, rds, ...) run in their own namespaces with
  account-level roles that hold no `organizations:*` permission. A
  manager only ever takes the identity of the ACK controller beside it,
  and the operator refuses to run the Organizations manager while any
  other ACK controller shares that namespace (section 7.2, item 7).
- **The role is bound with EKS Pod Identity, not IRSA** (decided
  2026-11-09: through Pod Identity rather than Workload Identity, an
  important distinction since Pod Identity is newer). ACK's
  ServiceAccount carries no `eks.amazonaws.com/role-arn` annotation (do
  not set `serviceAccount.annotations` in ACK's chart); the role is bound
  outside the cluster, by one Pod Identity association per
  ServiceAccount, cluster, namespace `ack-organizations-system`:
  - `ack-organizations-controller`, ACK's controller;
  - `ack-extensions-organizations-manager`, our manager (identity `own`,
    the default). With identity `ack` our manager runs as ACK's
    ServiceAccount and this second association is not needed.

  The operator needs no change for this: it copies ACK's
  `eks.amazonaws.com/*` annotations and finds none, and the Pod Identity
  agent (the `eks-pod-identity-agent` add-on, which does not run on
  Fargate) gives our pod the role through our ServiceAccount's
  association. The operator holds no AWS credentials and does not make
  associations; the platform's account-level install does, for example
  with ACK's eks-controller `PodIdentityAssociation` kind
  (`eks.services.k8s.aws`; `clusterName`, `namespace`,
  `serviceAccount`, `roleARN`, `targetRoleARN` at `v1.26.0`, with
  `disableSessionTags` left false, since the trust below reads the
  session tags), never the Organizations manager, whose role holds no
  `eks:*` permission.
- **Trust, narrowed to the namespace.** The associated role trusts the
  service principal `pods.eks.amazonaws.com` for `sts:AssumeRole` and
  `sts:TagSession`. EKS tags each session with the cluster, namespace
  and ServiceAccount, so the trust policy can say what the namespace rule
  says, only these two ServiceAccounts in that namespace of that
  cluster (the same conditions as the Cloud Control route's generated
  trust policy, `docs/cloudcontrol.md`):

  ```json
  {
    "Effect": "Allow",
    "Principal": {"Service": "pods.eks.amazonaws.com"},
    "Action": ["sts:AssumeRole", "sts:TagSession"],
    "Condition": {
      "StringEquals": {
        "aws:SourceAccount": "<cluster account>",
        "aws:RequestTag/kubernetes-namespace": "ack-organizations-system",
        "aws:RequestTag/kubernetes-service-account": ["ack-organizations-controller", "ack-extensions-organizations-manager"]
      },
      "ArnEquals": {"aws:SourceArn": "arn:aws:eks:<region>:<cluster account>:cluster/<cluster>"}
    }
  }
  ```
- **The cluster's account and the management account.** An
  association's role is in the cluster's account. A cluster in the
  management account (which AWS advises against running workloads in)
  associates `ack-organizations-controller` directly. Otherwise the
  association names a role in the cluster's account that may do nothing
  but assume the next, as `roleArn`, and the management account's (or
  delegated administrator's) `ack-organizations-controller` as
  `targetRoleArn`: EKS chains the two. The target role trusts the first
  role's ARN only (`sts:AssumeRole`, `sts:TagSession`), and holds the
  actions below.
- **Proven and not.** `task operator-e2e` installs ACK's real
  organizations-controller `v1.7.0` in `ack-organizations-system` with no
  role annotation and checks that our manager's ServiceAccount carries
  none either, and that a `Policy` reconciles through it against moto
  (section 7.4). The associations, the agent and the trust conditions
  need EKS and AWS: written from AWS's EKS Pod Identity documentation,
  not tested here.
- **Least privilege, per kind** (all `Resource: "*"` unless narrowed; the
  runtime also calls `sts:GetCallerIdentity`):

  | Kind | Actions |
  | --- | --- |
  | `Policy` | `organizations:CreatePolicy`, `DescribePolicy`, `UpdatePolicy`, `DeletePolicy`, `ListTagsForResource`, `TagResource`, `UntagResource` |
  | `PolicyAttachment` | `organizations:AttachPolicy`, `DetachPolicy`, `ListTargetsForPolicy` |
  | `DelegatedAdministrator` | `organizations:RegisterDelegatedAdministrator`, `DeregisterDelegatedAdministrator`, `ListDelegatedAdministrators` |
  | `AccountPlacement` | `organizations:MoveAccount`, `ListParents`, `DescribeAccount` |
  | `Organization` | `organizations:DescribeOrganization`, `ListRoots`, `EnablePolicyType`, `DisablePolicyType`, `EnableAWSServiceAccess`, `DisableAWSServiceAccess`, `ListAWSServiceAccessForOrganization`; and `organizations:CreateOrganization` with `iam:CreateServiceLinkedRole` only if the object is to make the organization |

  The role should also deny `organizations:DeleteOrganization` and
  `organizations:LeaveOrganization` explicitly: no kind calls them.
  `Policy`'s actions can be narrowed with the `organizations:PolicyType`
  condition key to the types in use.
- **Out of scope here:** granting a workload account's team more access
  across accounts. That is an access request to the owning team, in
  Bundt.

### 7.6 Per environment: `ACKContext` (open question 5, answered)

Decided 2026-11-10: ACK's per-controller managers follow the same
environment-scoped Pod Identity model as Cloud Control
(`docs/cloudcontrol.md` section 10), with one manager per controller per
namespace. So an environment (a namespace) enables the
ACK-generated managers it uses, and each runs as the environment's role:

```yaml
apiVersion: core.aws.hfl.dev/v1alpha1
kind: ACKContext
metadata: {name: ack, namespace: team-a-prod}   # one per namespace; CEL refuses any other name
spec:
  roleARN: arn:aws:iam::111122223333:role/team-a-prod-ack
  region: us-west-2
  controllers:
    - service: rds
      kinds: [OptionGroup, DBProxyTarget]   # optional; empty: every kind of the service
    - service: scheduler
  deletionPolicy: delete                    # optional; or retain
```

**A sibling kind, not a wider `CloudControlContext`.** The two options
were (a) widen `CloudControlContext` into one context per environment for
both routes, or (b) a sibling kind. (b) is built, because:

- the routes are separate products: separate Bundt providers
  (`hfl.aws-cloudcontrol` beside the ACK one), separate API groups,
  separately switched on in the operator (Cloud Control only when its
  image is given). A `CloudControlContext` that enables ACK managers
  would name one route after the other, and couple their versions;
- the controllers differ in shape: Cloud Control is one manager for a list
  of `Kind.service`; ACK is one manager per service, each with its own
  kinds, its own ClusterRole and its own ServiceAccount;
- each route's role stays small. One role holding both routes' policies
  would meet IAM's ten managed policies per role sooner, and a team that
  uses only one route never holds the other's permissions. An
  environment may still use one role for both: name the same `roleARN`
  in both contexts, and generate both policies onto it;
- what is shared is code, not API: the plan of ServiceAccount,
  Deployment and RoleBinding, the finalizer and status shape
  (`pkg/operator/ackcontext.go` beside `cloudcontrol.go`), and the trust
  policy and the policy split (`cloudcontrol/pkg/iamgen`'s
  `PodIdentityTrust` and `Split`, used by both).

The group is `core.aws.hfl.dev`, as Config Connector's context is in
`core.cnrm.cloud.google.com`: not a service, so no `<service>.aws.hfl.dev`
fits (open question 17 asks the builder to confirm the name).

**What the operator makes** (`pkg/operator/ackcontext.go`), for each
controller a context lists:

| Where | What | Why |
| --- | --- | --- |
| the operator's namespace | ServiceAccount `ack-extensions-<service>-<environment>`, no IRSA annotation | the identity the Pod Identity association names; out of the environment's namespace, so nobody who may only create pods there can run as the role |
| the operator's namespace | Deployment `ack-extensions-<service>-<environment>`: the service's manager, `--watch-namespace=<environment>`, `--aws-region`, `--deletion-policy`, `--enable-carm=false`, `--reconcile-resources` when the context names kinds, leader election in the environment | one manager per controller per environment |
| the environment's namespace, owned by the context | RoleBinding `ack-extensions-<service>-environment` to the service's manager ClusterRole (`config/rbac`), and a leader-election Role and RoleBinding | Kubernetes rights in that namespace only: its kinds, the ACK kinds it references, its Secrets, its leases and events; nothing cluster-wide, nothing in another namespace |
| the context | a finalizer, and `status`: `managers`, `podIdentityAssociations` (one per manager), `refused`, `Ready` | an owner reference cannot cross namespaces; the status says exactly which associations to make |

A service's kinds are read from the API server (the CRDs served in
`<service>.aws.hfl.dev`), so a kind added later needs no operator change.
With one watch namespace ACK's runtime runs no namespace or CARM cache;
CARM is off: the environment's role is the identity. A reference to an
object in another namespace fails on RBAC, which is the scoping wanted.

**Refused, with the reason in `status.refused`** (the other controllers of
the context still run; `Ready` is `False`, `ControllersRefused`):

- `OrganizationScoped`: `organizations`. Its kinds keep the
  organization-scoped install of section 7.5, beside ACK's
  organizations-controller alone in its namespace; no environment gets
  an Organizations manager.
- `UnknownService`: no manager image for the service, no kinds of it
  installed, or `cloudcontrol` (a `CloudControlContext`'s).
- `UnknownKinds`: a kind the service does not serve. A manager already
  running is left alone until the context is fixed, as Cloud Control does.
- `NamespaceClaimed`: our manager of the same service already runs
  beside an ACK controller that watches this namespace (its
  `--watch-namespace` empty, unreadable, or naming it). Two managers would
  reconcile the same objects as two identities. Narrow ACK's
  `watchNamespace`, or leave the service out of the context. The beside
  manager is not touched: it was there first and serves other namespaces.

Two contexts cannot claim one namespace: the name is fixed (`ack`), so a
second is refused by the API server. A `CloudControlContext` in the same
namespace is no conflict: it serves other kinds.

**The role.** One per environment by default, every manager of the
context associated to it:

```sh
task ack:iam CONTEXT=team-a-prod-ack.yaml ACCOUNT=111122223333 \
  CLUSTER_ARN=arn:aws:eks:us-west-2:111122223333:cluster/platform OUT=iam/team-a-prod-ack
aws eks create-pod-identity-association --cluster-name platform \
  --namespace ack-extensions-system --service-account ack-extensions-rds-team-a-prod \
  --role-arn arn:aws:iam::111122223333:role/team-a-prod-ack     # and one per other manager
```

`permissions-<n>.json` are the actions of the kinds enabled, split into
as few managed policies as IAM's size limit allows (every account-level
kind here together fits in one); `trust.json` lets `pods.eks.amazonaws.com` assume
the role only for the cluster named, and only when Pod Identity's session
tags name the operator's namespace and one of the context's managers'
ServiceAccounts (`aws:RequestTag/kubernetes-service-account` as a list).

**Where the permissions come from** (`pkg/ackiam`). ACK's generator
writes no IAM policy (each ACK controller ships a curated
`config/iam/recommended-inline-policy`), but the code it generates names
every AWS operation it calls. So the Cloud Control generator's approach
is reused on the code: each kind's package and the service's own packages
it imports (ec2's `tags`) are scanned for calls on the SDK client
(`rm.sdkapi.<Operation>`, a `client.<Operation>` for another region,
`svcsdk.New<Operation>Paginator`), each name is kept only if the SDK
has that operation, and the IAM action is the operation in the service's
IAM namespace (`events` for eventbridge, `application-autoscaling`), plus
`sts:GetCallerIdentity` for the runtime. A kind added later is covered
without a change here. What a call needs beyond its own action is not in
the code, so it is curated per kind (`ackiam.Curated`), from AWS's
documentation and unchecked on real AWS:

| Kind | Curated |
| --- | --- |
| `DBRoleAssociation.rds`, `Schedule.scheduler` | `iam:PassRole` |
| `Connection.eventbridge` | `secretsmanager:CreateSecret`, `DescribeSecret`, `UpdateSecret`, `PutSecretValue`, `DeleteSecret` (EventBridge keeps the connection's credentials in a secret it makes as the caller) |
| `ReplicaKey.kms` | `kms:CreateKey` (in the replica's region) |
| `ReplicationConfiguration.ecr` | `iam:CreateServiceLinkedRole` |
| `WebACLAssociation.wafv2` | the protected resource's action: `elasticloadbalancing:SetWebAcl`, `apigateway:SetWebACL`, `appsync:SetWebACL`, `cognito-idp:AssociateWebACL` and the rest |

`task ack:iam LIST=1` prints every kind's actions; the Organizations
kinds' match section 7.5's hand-written table. The generated actions
are what the code calls; whether AWS asks for more on some call (a
condition, a dependent action) shows only on real AWS (section 8).

**The beside mode stays**, for the Organizations kinds (section 7.5) and
for clusters that install ACK the classic way. For an account-level
service an environment should use one or the other, not both: the
`NamespaceClaimed` refusal holds that line.

**Proven** (`TestACKContext` and `TestWatchNamespaces` against envtest;
`TestScan` for the permissions; `tests/operator/run.sh` on kind):

- a manager per controller per namespace: two environments with a
  scheduler controller each get `ack-extensions-scheduler-env-a` and
  `-env-b` in the operator's namespace, each its own ServiceAccount with no
  IRSA annotation, `--watch-namespace` its environment,
  `--reconcile-resources` the kinds named, and the association it needs in
  status;
- watch scoping: rights in the environment only (SubjectAccessReviews:
  its kinds there, nothing in another environment or the operator's
  namespace, no namespace list); a `ScheduleGroup` in env-a syncs against
  moto through env-a's manager, one in env-c (no context) is never touched
  and never reaches moto;
- the refusals: a second context in a namespace (not named `ack`) by the
  API server; `rds` in env-a while ACK's real rds-controller watches every
  namespace with our rds manager beside it (`NamespaceClaimed`; in envtest
  it comes back once ACK's `watchNamespace` names another namespace);
  `organizations` (`OrganizationScoped`); unknown services and kinds;
- a controller taken out of a context, and the context deleted: its
  managers, ServiceAccounts and bindings go; another environment's stay.

**Not proven, and not possible on kind:** EKS Pod Identity itself (the
agent exchanging the pod's token for the role's credentials) and AWS
honouring the trust policy's conditions, as for Cloud Control.

ACK's own controllers per environment (open question 18) are section
7.7.

### 7.7 ACK's own controllers per environment (open question 18, answered)

Decided 2026-11-15 (item ACKCTX): the operator also runs ACK's own
service controllers for each context, so an environment has one role and
one place that says what it runs. Before this, an `ACKContext` ran only
our managers; ACK's `DBInstance`, `Role` and `VPC` were reconciled by
ACK's controller wherever ACK's chart put it, cluster-wide, as ACK's
role. Now one context entry, `service: rds`, runs both of the service's
controllers for the namespace, as the namespace's role:

```text
ack-extensions-system (the operator's namespace)     team-a-prod (the environment)
  Deployment ack-extensions-rds-team-a-prod  ──┐       ACKContext ack: {service: rds}
    (ours: OptionGroup, DBProxyTarget, ...)    ├─ watch ─> OptionGroup, DBInstance, ...
  Deployment ack-rds-controller-team-a-prod  ──┘       RoleBinding ack-extensions-rds-environment
    (ACK's: DBInstance, DBCluster, ...)                RoleBinding ack-rds-controller-environment
  both ServiceAccounts -> Pod Identity -> arn:...:role/team-a-prod-ack
```

**Which controllers a context runs.** For each entry (a service and
optional kinds), the operator reads two groups from the API server: ours,
`<service>.aws.hfl.dev`, and ACK's, `<service>.services.k8s.aws` (its
preferred version). Then:

| | Ours | ACK's |
| --- | --- | --- |
| runs when | the operator has our image for the service, our kinds are served, and `kinds` is empty or names one of ours | the operator has ACK's image for the service, ACK's kinds are served, and `kinds` is empty or names one of ACK's |
| `--reconcile-resources` | the named kinds that are ours | the named kinds that are ACK's |

A kind both groups serve (s3's `Bucket`, ours a fixed copy of ACK's,
section 6.38) goes to both. A kind neither serves is `UnknownKinds`, and
what already runs is left alone, as before. An entry that runs neither is
`UnknownService`. So `{service: rds}` runs both; `{service: rds, kinds:
[OptionGroup]}` runs ours alone; `{service: rds, kinds: [DBInstance,
OptionGroup]}` runs both, each with its one kind; `{service: scheduler}`
runs ours alone (ACK has no Scheduler controller).

The operator has ACK's image for the twelve account-level services
`UPSTREAM.md` pins: applicationautoscaling, autoscaling, ec2, ecr,
eventbridge, iam, kms, lambda, rds, s3, s3control and wafv2. Not
organizations (refused, `OrganizationScoped`, section 7.5), not
secretsmanager (pinned only for a test client), and no service it does
not pin (sns, route53, acm and the rest; assumed ACKCTX-A2: another
service is a pin added to `UPSTREAM.md` first, then one line here).

**Answered** (2026-11-17, item ACKPINS, the builder: "ACKPINS: as
recommended (Yes, pin them on demand: add a service's pin when a catalog
chart needs ACK's controller for it in an environment, then regenerate
(hack/ack-controllers.sh). Each pin is a new upstream dependency.)"):
ACKCTX-A2 is confirmed. The twelve pinned services stay the only ones until
a catalog chart needs ACK's controller for another service in an
environment; then its pin is added to `UPSTREAM.md`, `hack/ack-controllers.sh`
is run again, and one line goes here. Each pin is a new upstream
dependency.

**What the operator makes** for ACK's controller, beside what section 7.6
makes for ours:

| Where | What | Why |
| --- | --- | --- |
| the operator's namespace | ServiceAccount `ack-<service>-controller-<environment>`, no IRSA annotation | the identity the Pod Identity association names (the name the answer's option gave) |
| the operator's namespace | Deployment `ack-<service>-controller-<environment>`: ACK's image at the pin, `./bin/controller` (as ACK's chart runs it), the flags section 7.6 gives ours (`--watch-namespace=<environment>`, `--aws-region`, `--deletion-policy`, `--enable-carm=false`, leader election in the environment), `--reconcile-resources` when the context names ACK's kinds, ACK's chart's security settings | one ACK controller per service per environment |
| the environment's namespace, owned by the context | RoleBinding `ack-<service>-controller-environment` to ClusterRole `ack-extensions-ack-<service>-controller`, and a leader-election Role and RoleBinding `ack-<service>-controller-leader-election` | ACK's own Kubernetes rights, in that namespace only |
| the context | `status.managers` (each now says `controller: ack` or `ack-extensions`), `podIdentityAssociations` (one per Deployment), `Ready` once both roll out | one place that says what runs |

The leader-election leases do not collide: ACK's runtime names its lease
`ack-<service>.services.k8s.aws`, ours `ack-<service>.aws.hfl.dev`.

**RBAC.** `config/ack-controllers/` holds ACK's ClusterRole of each
pinned controller (`config/rbac/cluster-role-controller.yaml` at the
pinned commit), renamed `ack-extensions-ack-<service>-controller` so it
never fights the `ack-<service>-controller` that ACK's chart makes in a
cluster that also installs ACK the classic way; nothing else is changed
(`UPSTREAM.md`, "What is copied"). It is bound only by a RoleBinding in
the environment, so its cluster-wide rules (namespaces, and Secrets and
ConfigMaps everywhere) give nothing outside that namespace; ACK's runtime
with one watch namespace and CARM off needs none of them, as our managers
on the same runtime (`v0.67.0`) already show. The operator may `bind`
those twelve ClusterRoles by name, as it may bind ours.

**Coexistence with ACK installed the classic way.** The `NamespaceClaimed`
refusal widens: a service is refused for an environment when any ACK
controller the operator did not make (found as section 7.2 finds them:
the chart's label or `aws.hfl.dev/ack-service`) serves that service, or
is the one its manager runs beside (scheduler beside eventbridge), and
watches the environment. Before, it took our manager beside that
controller; now ACK's controller alone already reconciles ACK's kinds
there, and a second would reconcile them as a second identity. The
migration from a cluster-wide ACK install is: generate the environment's
role with ACK's policy (below), narrow the classic controller off the
environment (ACK's chart: `installScope: namespace` with
`watchNamespace`; the chart ignores `watchNamespace` alone), and the
context's entry comes back
from `NamespaceClaimed` with both controllers. The objects need nothing:
ACK's controllers keep no state outside the objects, so the new
controller takes them up on its first sync, as the environment's role.

**ACK's CRDs are not the operator's** (assumed ACKCTX-A1). ACK's kinds
(`<service>.services.k8s.aws`) and its common kinds (`services.k8s.aws`
`FieldExport`, `AdoptedResource`, `IAMRoleSelector`) are installed from
ACK's chart's `crds/` at the pinned version, as they are today for the
beside mode and for the ACK kinds our managers reference. The operator
runs ACK's side only when they are served, so a cluster without them
runs ours as before. Shipping them in our install would make two
installers of one cluster-wide object wherever ACK's chart is also
installed.

**IAM** (`task ack:iam`). For each entry whose ACK side the context
enables (`kinds` empty, or naming a kind ACK's ClusterRole serves), the
role also gets ACK's own recommendation, copied at the pin into
`pkg/ackiam/recommended/<service>/`: `recommended-policy-arn` (AWS
managed policies such as `AmazonRDSFullAccess`) is written to
`managed-policies.txt`, to attach; `recommended-inline-policy` (iam, kms,
lambda, s3) goes into `permissions-<n>.json` beside our kinds' actions.
`trust.json` lists ACK's ServiceAccounts with ours. ACK's recommendation
is broad (full access to the service; assumed ACKCTX-A3, as the answer's
option said); a narrower policy, scanned from ACK's generated code as
`pkg/ackiam` scans ours, is left for later (section 8). Managed policies
count against IAM's ten per role: an environment with every service
enabled needs AWS's quota raised, or fewer services per role.

**Pinning and upgrade.** `hack/ack-controllers.sh` writes, from
`upstream.yaml`'s pins, each controller's image (`crane digest` of
`public.ecr.aws/aws-controllers-k8s/<service>-controller:<version>`, the
whole reference `...:<version>@sha256:<digest>` in
`config/operator/operator.yaml` as `ACK_IMAGE_<SERVICE>`), its ClusterRole
and its IAM recommendation, all read at the pinned commit (GitHub,
read-only). `TestACKControllerPins` (in `task check`, offline) fails when
an image's version is not the pin's, or a pinned controller lacks its
ClusterRole, its recommendation or the operator's right to bind it;
`task operator-e2e` checks the digests online. A pin move (section 3: the
runtime, the generator and the controllers move together) is: move the
pins, run the script, install the new ACK CRDs, roll out the operator.
Each environment's ACK controller then rolls to the new image (one
replica; leader election keeps one active), as ours do.

**Proven** (`TestACKControllers`, `TestACKControllerPins` and
`TestACKContext` against envtest with ACK's rds CRDs at the pin;
`TestRecommended`, `TestIsACKKind`; `tests/operator/run.sh` on kind):

- one context entry, `rds`, runs ACK's rds-controller
  (`ack-rds-controller-<env>`, ACK's image by digest, `./bin/controller`,
  `--watch-namespace` the environment, CARM off) beside our rds manager,
  each as its own ServiceAccount with no IRSA annotation, both in
  `status.managers` (with `controller`) and in the associations; neither
  Deployment's selector matches the other's pods; `kms` with ACK's image
  but none of ACK's kms CRDs installed runs ours alone; `scheduler` ours
  alone;
- ACK's controller's rights (SubjectAccessReviews): its kinds, its lease
  and its Secrets in the environment only; nothing in another
  environment or the operator's namespace, no namespace list, none of our
  kinds;
- `kinds` chooses the controllers: `[DBParameterGroup]` runs ACK's alone,
  `[OptionGroup]` ours alone (ACK's Deployment and binding removed),
  both names both, each with its one kind; an unknown kind leaves both
  running;
- a classic ACK rds-controller watching every namespace refuses `rds`
  (`NamespaceClaimed`, both controllers removed); narrowed to another
  namespace, both come back; the context deleted takes both, another
  environment's stay;
- the pins: every `ACK_IMAGE_` is `public.ecr.aws/...:<pin>@sha256:...`
  at `upstream.yaml`'s version, with its ClusterRole (copied at that
  version, in the kustomization), the operator's `bind` and an IAM
  recommendation; on kind, every digest is the registry's;
- on kind, with ACK's classic rds-controller narrowed to its own
  namespace: env-d's context runs ACK's real rds-controller `v1.14.2` and
  our rds manager, `Ready`; an ACK `DBParameterGroup` in env-d syncs
  against moto through env-d's ACK controller and is deleted through it;
  one in env-c (no context) is never touched and never reaches moto;
- `task ack:iam` on a context with `rds`, `iam` (Role, AccessKey),
  `kms` (ReplicaKey) and `scheduler`: `AmazonRDSFullAccess` in
  `managed-policies.txt`, ACK's iam inline policy as a file, nothing of
  ACK's kms (only our kind named), and ACK's two ServiceAccounts in the
  trust policy.

**Not proven:** EKS Pod Identity and the trust policy on real AWS (as in
section 7.6); ACK's controllers other than rds on kind (the same code
path, other images); whether ACK's recommended policies suffice for
every kind (they are ACK's; `applicationautoscaling`'s is
`PowerUserAccess`, the broadest of them).

## 3a. The coverage dashboard

How far ACK and this repository reach is measured, not guessed
(asked for 2026-11-09): `hack/coverage/` reads the CloudFormation
resource schemas (the denominator: every writable property of every
resource, per service), every ACK controller's latest released CRDs
(official) and our `config/crds/bases/` (ours), matches CRD spec paths
to CloudFormation properties, and writes `docs/coverage/` (CSV per
service, resource and attribute; an SVG bar per service) and the
Coverage section of `README.md`. `docs/coverage/README.md` has the
method, pins, matching rules, known error and spot checks;
`task coverage` regenerates, `task coverage:check` fails when the
committed outputs are stale. The CloudFormation zip is committed
because AWS replaces the file at its URL every hour. The Google Cloud
and Azure repositories get the same dashboard with the same CSV schema.

- **Tiers and categories.** `docs/coverage/priority.csv` (hand-edited,
  never written by the generator) gives each service a category
  (`platform-foundation`, `security-adjacent`, `application`, `other`)
  and a tier (1 platform-foundation, 2 security-adjacent plus the
  application services a tracked terraform-aws-module uses, 3 the rest,
  the default); the README and `bars/_tiers.svg` and
  `bars/_categories.svg` roll coverage up by both, `tiers.csv` and
  `categories.csv` have the numbers.
- **The foundation gap report.** `docs/coverage/foundation.md` is the
  ranked work queue for the kind agents (every platform-foundation and
  security-adjacent resource, with what upstream has, moto, module need,
  size and the proposed kinds; first item: Organizations policies, SCP
  attachment, delegated administrators). The numbers are regenerated; the
  research is `hack/coverage/foundation.yaml`, a snapshot of 2026-11-09
  that must be re-read against upstream before an item is started.
- **After adding or changing a kind:** run `task coverage` and commit
  the result; a kind that is a property of a larger CloudFormation
  resource, or a new rename, is a line in `hack/coverage/mappings.yaml`.
- **When ACK releases:** `hack/coverage/run.sh --update-pins`, review
  `docs/coverage/sources.yaml`, commit.
- **Known limits:** official coverage is under-counted where ACK follows
  the SDK's shape and CloudFormation its own and nobody has written the
  alias (about 2% of covered attributes in the spot checks); services
  ACK covers that CloudFormation lacks are listed, not measured.

## 8. What is left

The schema fake test updates the Cloud Control kinds it runs (HFL-1954,
2027-01-01): 1,245 of 1,393, the rest having nothing it can change. The
40 kinds moto backs are not in it.
`cloudcontrol/zz_generated.update-test.md` lists what it leaves unchanged
and why. Both gaps it found are closed (HFL-1954, 2027-01-01). A changed
write-only value inside a property AWS returns is noticed by a salted digest
(`status.cloudControl.nestedWriteOnlyDigest`) and sent; an upgrade records it
and sends nothing. A create-only value in an added object is refused on the
object. Proven on the schema fake only.

Moving a resource between clusters (HFL-1035, [slot moves](slot-moves.md)).
The six hand-written singletons read on a new object under `adopt` and
`observe` (HFL-1103, PR #177). SSH public keys can adopt by their key
material and IAM user without an adoption ID. An existing S3 object with
matching bytes keeps its version. Cloud Control baselines declared
write-only values when adopting. A controller-version default is stamped
at creation and the observed tag is carried forward on later reads.
The two attachment kinds report ARN-shaped identities for their
attachment keys. Beside-ACK resource calls require a tenant role by default
(section 7.2).

Read-only upstream recheck for HFL-1035 (2026-12-13). Reviewed the latest
releases, default branches and open pull requests for EC2, IAM, Auto
Scaling, S3 and the runtime. IAM PR #184 remains open. No upstream change
replaces these extension kinds. Runtime PR #297 also identifies fallback
after a selector is removed. This repository enforces a tenant-role
requirement for beside-ACK managers using its pinned runtime.

Annotation changes still reconcile at the next resync unless managers
run with ACK's `IgnoreFieldDrift` gate. ACK's own controller images follow
their upstream reconciliation policy.

Before it can run on a real cluster:

1. Images, registry, signing and a release version scheme. Today ko
   builds them locally (`config/operator` uses `ko://` references).
2. A namespace-scoped ACK installation (`installScope: namespace`): the
   operator copies ACK's `--watch-namespace`, but always binds our role
   cluster-wide.
3. One run against a real AWS account per kind, to check moto against
   AWS. The path is built (2026-11-15, HFL-623): `task test-live
   SUITE=ack` runs `tests/e2e` on the sandbox account through a
   forwarder in moto's place (`docs/live-runs.md`); the ledger there
   has one row per kind. What each run must check:
   - proxy target health over time;
   - option group behaviour with real option settings;
   - `TrackedClusterId` for cluster members;
   - role associations: how long `PENDING` lasts, when `INVALID` appears
     and whether it mends once the role's trust policy is fixed, and the
     real responses and faults of `RemoveRoleFromDBCluster` and
     `RemoveRoleFromDBInstance`, which moto lacks (section 4.4);
   - virtual MFA devices: the seed decodes as Base32 and the QR code is a
     PNG that an authenticator reads, a device so made can be enabled for
     a user with two codes from the seed, and the delete of an enabled
     device is refused with `DeleteConflict` (section 6.31).
   - VPN connections: the options' read against a real connection (no
     update across resyncs, a tunnel setting changed outside Kubernetes
     put back), a tunnel option change and a CIDR change, static routes
     added and removed, `pending` to `available`, and the keys absent from
     the manager's log at debug level (section 6.32).
   - network interface permissions, the whole kind (moto has none of the
     API): a permission granted to another account, its state, the error
     code for an unknown ID, and the delete (section 6.33).
   - VPN gateway route propagation, the whole kind (moto has neither
     call): a propagation enabled and disabled, read back from the route
     table, and EC2's answer to disabling one already stopped (section
     6.34).
   - S3 `Object` (section 6.49): a put with SSE-KMS and a KMS key by ID
     (S3 returns the ARN), `storageClass` read back (`HeadObject` names no
     class for STANDARD), metadata keys' case, an object put outside
     Kubernetes put back, and a delete in a versioned bucket.
   - the `Trail` extension (`docs/extensions.md`): logging started on a
     trail ACK made, delivery to the bucket (its policy), event selectors
     with S3 data resources read back with AWS's defaults (no put on every
     resync), the switch between event and advanced selectors, Insights
     turned on and off (`InsightNotEnabledException`), and the cost of a
     data-event selector kept small.
   - the `TransitGateway` extension (`docs/extensions.md`): the options
     set once the gateway is `available` (real EC2 takes minutes), the
     `modifying` state after a change waited out, encryption in transit
     through `enabling` to `enabled` (moto keeps no state for it), a
     default route table of the gateway's own accepted, and EC2's answer
     to one that is not (section 4.4).
4. CRD labels marking a gap kind and naming the upstream kind it
   anticipates, as gaps-gcp does.
5. Patches 0001 and 0002 offered upstream on 2026-11-10
   (code-generator #762 and #763, UPSTREAM.md). Comments on PRs #184 and
   #257 with what we found (both conflict with their base) are drafted
   and wait for the builder's approval.
6. `hack/upstream-pr.sh`, as gaps-gcp has, to follow the PR heads copied
   from.
7. CI: `task check` on Linux, with the envtest assets and moto cached.
8. The OptionGroup test takes about 50 seconds: options are added on the
   second reconcile, after the runtime's requeue delay.
9. `DBRoleAssociation`'s delete is proven end to end only up to the
   `RemoveRoleFrom...` call (section 4.4, open question 6).
10. A generated kind cannot reference ACK's kind of the same service
    (`ScalingPolicy` to ACK's `AutoScalingGroup`, section 6.6):
    `hack/generate.sh` rewrites ACK's import path for the service to
    ours. It needs the rewrite limited to the packages generated here, or
    a hand-written references file. `PolicyAttachment` (section 6.26)
    does it with a type alias of ACK's kind in our API package instead;
    `ScalingPolicy` could do the same. EC2's references to ACK's `VPC`,
    `RouteTable`, `TransitGateway` and `Instance` do (2026-11-15,
    question 16).
11. The heavy checks run on a Spot VM (`../offload`), not the laptop. A
    fresh VM has no `third_party/` (gitignored), so the command is
    `task tools && task check && task operator-e2e`.
12. EventBridge Scheduler runs beside ACK's EventBridge controller (open
    question 8). A cluster with Scheduler kinds therefore needs ACK's
    EventBridge controller installed, even with no EventBridge kinds, and
    that controller's role needs `scheduler:*` (and `iam:PassRole` for the
    roles schedules invoke their targets with). Should ACK ship a
    Scheduler controller, the manager moves beside it on its own
    (`pkg/operator`, `ourServices`).
13. Cloud Control (`docs/cloudcontrol.md` section 12): one real-AWS run per
    kind (the sandbox account), types in foundation order, the overlay
    (renames and removed fields; references are built, 2026-11-12),
    selective CRD installation, and
    a non-EKS identity (documented in section 10, not built). The coverage
    dashboard does not count the Cloud Control kinds as ours yet.
14. Version slots (`docs/slot-moves.md`, 2026-11-12): ACK's release, adopt
    and pause annotations work on every manager here (ACK's runtime); the
    opt-in slot guard (`--slot`/`HFL_SLOT`, tag `hfl.dev/slot`) is built
    and a move is proven offline (`task test:slot-move`). Left: the
    operator does not set a slot (`ACKContext` and `CloudControlContext`
    have no field for it); two different versions as the two slots; a
    live move in the sandbox account; the 26 ACK-generated and 141 Cloud
    Control kinds without readable tags are unguarded (the sequence alone
    keeps one writer); `PublicAccessBlock` (no tags) makes it 27.
15. **An upstream bug: ACK's s3-controller panics reading a bucket without
    default encryption** (found by the catalog's fake-AWS layer on moto,
    2026-11-12; reproduced here the same day). Not filed: this repository
    opens nothing upstream (CLAUDE.md); the issue text below waits for the
    builder.

    - **What:** `customFindBucket` (`pkg/resource/bucket/hook.go`) calls
      `GetBucketEncryption`, tolerates the error
      `ServerSideEncryptionConfigurationNotFoundError`, and then reads
      `getEncryptionResponse.ServerSideEncryptionConfiguration.Rules`
      (line 487) from the nil response the SDK returns with that error. The
      same code is in `v1.15.0` (the catalog's pin), `v1.16.0` (the latest
      release) and `main` (read 2026-11-12).
    - **When it fires:** S3 answers that error for a bucket with no default
      encryption configuration. AWS has applied SSE-S3 to every bucket
      since January 2023, so real S3 rarely gives it; moto 5.2.5 does, for
      every new bucket (the catalog now gives each new bucket the default in
      its fake). AWS Emulator 1.0.322 behaves as AWS does: a new bucket
      reports SSE-S3, and still does after `DeleteBucketEncryption`.
    - **Reproduced:** `hack/repro/s3-bucket-encryption-nil.sh` (an offload
      VM: AWS Emulator, s3-controller cloned at the tag, one test added to
      its `bucket` package calling the controller's own read). On the
      emulator alone the read does not panic (new bucket; after
      `DeleteBucketEncryption`); with a loopback proxy in front of the
      emulator answering `GetBucketEncryption` with S3's documented 404
      `ServerSideEncryptionConfigurationNotFoundError` (every other call
      to the emulator) the read panics: `invalid memory address or nil
      pointer dereference` at `hook.go:487`, from `hook.go:227` and
      `sdk.go:62`; after `PutBucketEncryption` it reads normally (offload
      run `off-ack-extensions-1112225246-16771`, s3-controller `v1.15.0`
      at `e6796332`).
    - **Upstream already:** community#2990 reported it on 2026-08-03 and
      its author closed it the same day as not planned (their emulator had
      changed to answer as AWS does), noting the nil check "would still be
      worth adding". No pull request. s3-controller PR #252 (open) touches
      encryption's late initialisation, not this read.

    Draft issue text (for the builder; community#2990 could be reopened
    instead):

    > **[s3-controller] `customFindBucket` panics when `GetBucketEncryption`
    > returns `ServerSideEncryptionConfigurationNotFoundError`**
    >
    > `pkg/resource/bucket/hook.go` (v1.15.0, v1.16.0 and main, line 487)
    > tolerates `ServerSideEncryptionConfigurationNotFoundError` from
    > `GetBucketEncryption` and then dereferences the response, which the
    > SDK returns as nil with the error:
    >
    > ```go
    > getEncryptionResponse, err := rm.sdkapi.GetBucketEncryption(ctx, rm.newGetBucketEncryptionPayload(r))
    > if err != nil {
    >     if awsErr, ok := ackerr.AWSError(err); !ok || awsErr.ErrorCode() != "ServerSideEncryptionConfigurationNotFoundError" {
    >         return err
    >     }
    > }
    > if getEncryptionResponse.ServerSideEncryptionConfiguration.Rules != nil { // nil pointer dereference
    > ```
    >
    > S3 documents that error for a bucket without a default encryption
    > configuration. AWS applies SSE-S3 to new buckets since 2023, so it is
    > rare on AWS, but S3-compatible stores and fakes (moto) give it, and
    > the controller then panics on every read of the bucket. Reproduced
    > with the controller's own `sdkFind` against an S3 endpoint answering
    > `GET /<bucket>?encryption` with a 404
    > `ServerSideEncryptionConfigurationNotFoundError`: `invalid memory
    > address or nil pointer dereference` at `hook.go:487` (via
    > `hook.go:227`, `sdk.go:62`). Fix: guard the response, for example
    > `if err == nil && getEncryptionResponse.ServerSideEncryptionConfiguration != nil && getEncryptionResponse.ServerSideEncryptionConfiguration.Rules != nil`,
    > and keep `ko.Spec.Encryption = nil` otherwise. Earlier report:
    > community#2990 (closed without a fix).

    **Answered** (2026-11-15, item UPBUG, the builder: "UPBUG: i will
    file both, non-urgent but you should create linear tasks due monday
    eve that contains the bug text or even a gh command to create them.
    dont surface until then. Cover the S3 and ASO gaps in krm-extensions
    as intentional overlap, linked to the upstream issues."): the builder
    files the issue above. **Upstream issue: not filed yet**
    (`TODO(builder): link once filed`; until then community#2990). The S3
    gap is covered here as an **intentional overlap** with ACK's `Bucket`,
    under the rule in section 3, "Fixed copies of ACK's kinds":
    `s3.aws.hfl.dev` `Bucket`, ACK's kind with the read guarded
    (built: section 6.38).
    - **Why it overlaps:** ACK's `Bucket` panics on every read of a bucket
      without default encryption (this item). The fix is upstream's; ours
      exists until it ships.
    - **Which to use:** ours wherever the panic can fire (S3-compatible
      stores, fakes such as moto, a bucket whose encryption was removed);
      ACK's is equivalent on AWS today. Never point both at one bucket:
      two controllers would both own it.
    - **When it retires:** when an s3-controller release has the guard,
      charts move back to ACK's `Bucket` (section 3, "Retiring a kind")
      and ours is deprecated with a migration note.
16. S3 Control (`PublicAccessBlock`, section 6.36) runs beside ACK's
    **s3control-controller**, not beside ACK's s3 controller: ACK has an
    S3 Control controller (`AccessPoint`), so ours is a service of its
    own in `pkg/operator`, not a `Beside` entry as Scheduler is (item 12).
    A cluster with our `PublicAccessBlock` and ACK's classic install
    therefore needs ACK's s3control-controller installed, even with no
    access points, and that controller's role needs
    `s3:GetAccountPublicAccessBlock` and `s3:PutAccountPublicAccessBlock`.
    Per environment (`ACKContext`, section 7.6) needs neither. Running it
    beside ACK's s3 controller instead was asked for and is not built:
    open question 22.
17. Live runs (HFL-623, 2026-11-15; `docs/live-runs.md`): the ACK-kind
    suite (`task test-live SUITE=ack`) is built and, since 2026-11-16,
    runs on the catalog instance's role (update the catalog instance and
    apply it again when the role needs a new call); 24 ACK kinds have passed
    live (`docs/live-runs.md`, "Kinds"). Found so
    far: the organization's service control policy allows regional
    services in us-east-2 only, so live runs go there and the tests that
    need a second region (`ReplicaKey`) cannot run live; the sandbox
    account has no Identity Center instance (`PermissionSet`,
    `Assignment` pending); and the Cloud Control manager lost its leader
    lease seconds after start in two of three live runs (the renewal
    waits in the client rate limiter behind 1,345 kinds' informers),
    which a lease renewal on its own client, or fewer kinds per manager,
    would avoid.
18. ACK's own controllers per environment (section 7.7) are left with:
    - **Only the twelve pinned services.** A context cannot run ACK's
      route53, acm, sns, sqs, dynamodb, eks, elasticache or
      secretsmanager controller: each needs a pin in `UPSTREAM.md` first
      (a new upstream dependency, the builder's call), then
      `hack/ack-controllers.sh`.
    - **ACK's IAM recommendation is broad** (AWS managed full-access
      policies; `PowerUserAccess` for applicationautoscaling). A narrower
      policy could be scanned from ACK's generated code as `pkg/ackiam`
      scans ours (the six controllers that are Go modules here have their
      source in the module cache).
    - **ACK's CRDs** are installed outside the operator (assumed
      ACKCTX-A1); the catalog's install of them, without ACK's
      cluster-wide controller, is Bundt's to build.
    - **A real run** of a context with ACK's controllers on EKS (Pod
      Identity, the managed policies) is for `docs/live-runs.md`.
19. The Upjet facts (`hack/upjet`, HFL-699, HFL-700, HFL-701; 2026-11-27).
    Built: `hack/cloudcontrol-gen` reads factory's fold of
    provider-upjet-aws v2.10.0 and wires Upjet's references into the Cloud
    Control kinds (186 reference fields on 146 more kinds; all 24 the
    overlay had agree), cross-checks secrets, identifier style and late-init
    ignores, and turns 162 hand examples into fixtures `TestUpjetExamples`
    runs on the schema fake (`docs/cloudcontrol.md` section 12 item 4,
    `docs/testing.md`). `docs/coverage/upjet.md` counts it, holds the
    per-kind "tested where" ledger (`tested.csv`) and ranks the 112 API
    resources Upjet has and nothing here serves (`upjet-gaps.csv`). Left:
    - **ACK-generated kinds' references.** 22 Upjet references to served
      targets have no reference in `services/<svc>/generator.yaml`
      (`docs/coverage/upjet.md` lists them: `ScalingPolicy`'s
      `AutoScalingGroupName`, `VolumeAttachment`'s `InstanceID`,
      `APIDestination`'s `ConnectionARN`, ...). Not added: `task generate`
      does not run on the 4-core box the work was done on
      (`hack/generate.sh` fails at controller-gen, after goimports rewrote
      every file's imports), and a reference to a kind of a service we
      also build (iam, kms) needs ACK's group, which `service_name`
      cannot name. Add them where `task generate` runs.
    - **References into nested fields and lists** (192 and 30 of Upjet's):
      the overlay's references are top-level strings only.
    - **ACK kinds' ID paths**: `referenceTargets` in `types.yaml` lists 33;
      a reference to another ACK kind by ID waits for its row.
    - **The 386 examples the kinds cannot express** (mostly a Terraform
      block CloudFormation shapes differently, or a required property
      Terraform defaults): a translation per type would add more.
    - **Each new reference resolved end to end**: proven by the generic
      tests and the CRD, not per type on the fake.

**Fields ACK cannot change (BND-502; `docs/mutation-matrix.md`).** Built:
`patches/<service>-controller/0001-immutable-create-only-fields.patch`, from
CloudFormation's `createOnlyProperties`, for the pinned controllers that have
such fields, and the ec2 patch that ends an unapplied change with a terminal
condition. Proven on moto with ACK's released controllers and with the
patches. Left:
- **Nothing installs the patched CRDs** (question 29).
- **No routine check that the controller patches still apply at their pins.**
  `task ack:immutable -- --check` (the `0001` patches) and a `PATCHED=1`
  matrix run (both) are run by hand after a pin move.
- `HostedZone.hostedZoneConfig.comment` is never sent; route53-controller is
  not pinned here.
- The RDS lower-case rule is in the CRDs only: code-generator cannot emit it.
- Live runs on AWS of the same matrix, and Cloud Control's real handlers.
  The matrix's workflow is `.github/workflows/live-aws.yml` (BND-512;
  `docs/live-runs.md`; question 31): it has run against moto only.
- `S3 Bucket` tagging and `EKS Cluster` readiness, which moto cannot show.

## 9. Open questions

1. **Fields on existing ACK kinds** (Secrets Manager rotation in PR #69,
   ACM import in PR #104). gaps-gcp's rule (2026-11-07): wait
   for the release; ship our own copy of the kind, in our group, only when
   a package cannot work without the field and the release is not near.
   Does the same rule hold for ACK? Proposed: yes.

   **Weight, 2026-11-12:** the catalog's AWS charts need eleven fields of
   ACK's kinds that no release or pull request has (section 5, "Gaps on
   ACK's own kinds": `Instance`, `DBInstance`, `Certificate`, `RecordSet`,
   `Key`, `Bucket`), each with the upstream change recommended there.
   Under the proposed rule each waits for upstream; the ones a chart cannot
   work without (`Certificate` synced at `ISSUED`, `Bucket` emptied on
   delete) are the first candidates for a copy here if the release is not
   near.

   **Answered** (2026-11-13, the builder: "Q1 extend in ack-extensions
   with a note to upstream"): missing fields on ACK's own kinds (KMS
   deletion window and rotation, S3 `force_destroy` and the rest of
   section 5's "Gaps on ACK's own kinds") are filled here, by extending
   ACK's kinds in ack-extensions, rather than waiting for the release;
   each one is paired with a note (an issue or pull request) to upstream.

   **Built** (2026-11-15, `docs/extensions.md`): an annotation in our
   group on ACK's own object, acted on by our manager beside ACK's
   controller (`pkg/extend`, generator patch 0004), not a copy of the
   kind and not a patched ACK controller. Filled: KMS `Key`'s rotation
   period (`kms.aws.hfl.dev/rotation-period-in-days`) and enabled state
   (`kms.aws.hfl.dev/enabled`); its deletion window was already ACK's
   annotation; S3 `Bucket`'s `force_destroy`
   (`s3.aws.hfl.dev/force-destroy`, in a new s3 manager). The notes to
   upstream are drafts in `docs/upstream-notes.md`, not filed. The
   other gaps of section 5 are create-time parameters an annotation
   cannot fill: open question 23.
2. **Database users and roles on RDS** have no AWS API. Out of scope
   here, or a separate project that speaks SQL (connection details from
   ACK's `DBInstance`, credentials from Secrets Manager)? Proposed: out of
   scope for this repository.

   **Answered** (2026-11-10): RDS database users and roles are not
   necessarily out of scope; if they exist in the API, include them. Checked 2026-11-10 (read-only):
   - **The RDS API** (aws-sdk-go-v2 `service/rds` v1.93.8, every
     operation): nothing makes, changes or lists a database user or role.
     They live inside the engine (`CREATE USER`, `CREATE ROLE`, `GRANT`
     in SQL). What the API has: the master user (`masterUsername`,
     `manageMasterUserPassword` on ACK's `DBInstance` and `DBCluster`);
     IAM database authentication (`enableIAMDatabaseAuthentication` on
     the same kinds; connecting then needs `rds-db:connect` on
     `arn:aws:rds-db:<region>:<account>:dbuser:<resource-id>/<user>` in an
     IAM policy, which ACK's iam `Policy` writes, while the user itself is
     still made in SQL with `GRANT rds_iam`); a proxy's per-user secrets
     (ACK's `DBProxy` `auth`); and `CreateTenantDatabase` (RDS for Oracle
     multitenant: a tenant database with its own master user), which
     neither ACK nor CloudFormation has.
   - **IAM**: no database user; only the `rds-db:connect` action.
   - **CloudFormation** (the registry schemas pinned in
     `docs/coverage/inputs`): no `AWS::RDS` user or role type, and no
     tenant database. ElastiCache and MemoryDB do have users in their
     APIs (`AWS::ElastiCache::User`, `AWS::MemoryDB::User`; ACK's
     elasticache-controller serves `User` and `UserGroup`), but not RDS.
   - **ACK**: rds-controller `v1.14.2` (the latest release) and `master`
     serve no user kind, and no open pull request adds one; community
     issue #1793 ("Ability to create RDS DB users", 2023) was closed by
     the maintainers as data plane: "There is no AWS API for creating DB
     users."
   - **One AWS API reaches into the engine**: the RDS Data API
     (`rds-data` `ExecuteStatement`), for Aurora PostgreSQL and MySQL
     clusters with the HTTP endpoint on (`EnableHttpEndpoint`),
     authenticated by a Secrets Manager secret. A kind could run
     `CREATE ROLE` and `GRANT` through it and read them back from the
     catalog. It is SQL through an API: engine-specific, Aurora only (not
     RDS for PostgreSQL or MySQL instances), and moto's `rds-data` returns
     canned results, so it could not be proven on the fake.

   So nothing for users and roles is buildable from the RDS, IAM or
   CloudFormation APIs. Buildable from the API, and adjacent:
   `rds.aws.hfl.dev` `TenantDatabase` (ACK's generator; moto has none, so
   unproven on the fake), added to section 5's candidates when a package
   needs it. Recommended for users: IAM database authentication as the
   path (ACK's field, an IAM policy with `rds-db:connect`, one `GRANT
   rds_iam` per user at bootstrap); a Data API kind for Aurora roles only
   if the builder wants SQL spoken here (open, not built).

   **Answered** (2026-11-15, item ACKQ, the builder: "ACKQ: as recommended (Q19 tags stay as ACK has them (exclusive) and listing takes an entry over, as built; AccountPlacement retain-only, delete leaves the account; IAM database auth, no Data API kind; contribute the two moto operations upstream and leave it until then.)"):
   IAM database authentication is the path for database users (ACK's
   `enableIAMDatabaseAuthentication`, an IAM policy with `rds-db:connect`,
   `GRANT rds_iam` at bootstrap); no Data API kind is built, and no SQL is
   spoken here.
3. **`RolePolicyAttachment` on a role an ACK `Role` manages** loses the
   tug of war with ACK's `Role` (section 6.1). Options:
   - document it (done);
   - refuse a `roleRef` to an ACK `Role` with `spec.policies`;
   - ship PR #184's additive mode, which means changing ACK's `Role`,
     a fork.

   Proposed: refuse such a `roleRef` until upstream ships the mode.

   **Answered** (2026-11-15, item ACKQ7-1, the builder: "ACKQ7-1: as
   recommended (Yes. Refuse it with a terminal condition that names the
   conflict, the same answer proposed for ack question 3
   (RolePolicyAttachment on an ACK Role with policies), so both
   rule-beside-owner kinds behave alike. Until then it is only
   documented.)"): refuse a `RolePolicyAttachment` whose role is an ACK
   `Role` with `spec.policies`, with a terminal condition naming the
   conflict, by the same mechanism as question 7's rule kinds.

   **Built** (2026-11-15): section 6.1, "Refused". A `roleRef` only; a
   plain `roleName` is not checked.
4. **Identity default.** `own` is the default (narrower Kubernetes
   rights, one AWS grant per role); `ack` needs no AWS step. Keep `own`?

   **Answered** by question 5's answer (2026-11-10): for the
   account-level kinds the identity is now the environment's, per
   manager: each runs as its own ServiceAccount, bound by EKS Pod
   Identity to the environment's role (section 7.6). Beside ACK's
   controller (the Organizations kinds, and clusters that install ACK the
   classic way), `own` stays the default.
5. **One manager per ACK controller** (per service, per namespace). That
   follows ACK's model, and with the operator it is automatic. Confirm.

   **Answered** (2026-11-10): ACK's per-controller managers follow the
   same environment-scoped Pod Identity model as Cloud Control, and one
   manager per controller per namespace is confirmed. Built (section 7.6): an `ACKContext` per namespace lists
   the controllers; the operator runs one manager per controller, in its
   own namespace as `ack-extensions-<service>-<namespace>`, watching only
   that namespace, its IAM policy generated from the kinds enabled
   (`task ack:iam`). The Organizations kinds keep their own install
   (section 7.5).
6. **moto lacks `RemoveRoleFromDBCluster` and `RemoveRoleFromDBInstance`**
   (section 4.4), so `DBRoleAssociation`'s delete is proven against a
   stand-in, not a fake with state. Options:
   - leave it (the stand-in unit test, and the end-to-end test up to the
     call);
   - carry a patch to moto here, applied by `hack/moto.sh` and in the
     kind image, which means building our own moto image;
   - contribute the two operations to moto (getmoto/moto, Apache-2.0)
     and move the pin when it ships.

   Proposed: contribute them to moto, and leave it until then. It does
   not change the kind.

   **Answered** (2026-11-15, item ACKQ, the builder: "ACKQ: as recommended (Q19 tags stay as ACK has them (exclusive) and listing takes an entry over, as built; AccountPlacement retain-only, delete leaves the account; IAM database auth, no Data API kind; contribute the two moto operations upstream and leave it until then.)"):
   contribute the two operations to moto and leave the stand-in until the
   pin moves to a moto that has them. Agents open nothing upstream
   (CLAUDE.md), so the contribution is a draft for a person:
   `docs/upstream-notes.md` note 13.
7. **Standalone security group rules** (rank 6 in section 5). ACK's
   `SecurityGroup` holds its rules inline (`ingressRules`, `egressRules`)
   and syncs them as the whole set. A rule kind, for a stack that adds a
   rule to a group it does not own (an EKS node group's, an ALB target's),
   would be revoked by the group's next sync. The same tug of war happens
   between `RolePolicyAttachment` and an ACK `Role` (section 6.1, open
   question 3). Options:
   - build the kind for groups ACK does not manage, and document it, as
     section 6.1 does;
   - refuse a rule whose group is an ACK `SecurityGroup` that lists rules;
   - wait for an additive mode upstream.

   Proposed: the second, the same answer as question 3, so the two
   behave alike.

   **Weight, 2026-11-12:** the catalog's ranking (section 5) puts
   `aws_vpc_security_group_ingress_rule` and `_egress_rule` at 11 of the
   40 tracked modules each (and `aws_security_group_rule` at 2): the
   largest gap left, and all of it waits on this answer. Cloud Control
   has the types (`AWS::EC2::SecurityGroupIngress`, `...Egress`, kept out
   in `cloudcontrol/excluded.yaml` for this question), so the first or
   second option is a day's work either way.

   **Answered** (2026-11-13, the builder: "Q7 yes, generated"): build the
   standalone rule kinds (`aws_vpc_security_group_ingress_rule` and
   `_egress_rule`), generated (from Cloud Control's
   `AWS::EC2::SecurityGroupIngress` and `...Egress`, taken out of
   `cloudcontrol/excluded.yaml`).

   **Done** (2026-11-15): `ec2.cloudcontrol.aws.hfl.dev`
   `SecurityGroupIngress` and `SecurityGroupEgress`, generated
   (`task cloudcontrol:generate`), with `groupRef`,
   `sourceSecurityGroupRef`/`destinationSecurityGroupRef` (ACK's
   `SecurityGroup`, `status.id`) and `sourcePrefixListRef`/
   `destinationPrefixListRef` (ACK's `ManagedPrefixList`, `status.id`).
   Proven on moto by `TestSecurityGroupRules` (a backend over
   `AuthorizeSecurityGroupIngress/Egress`, `DescribeSecurityGroupRules`,
   `UpdateSecurityGroupRuleDescriptions*` and revoke by rule ID): the
   references resolved from ACK stand-ins, the rule ID (`sgr-...`) as the
   identifier, the description changed in place, each delete revoking its
   own rule only. Not proven on the fake: `GroupName`/`SourceSecurityGroupName`
   (EC2-Classic and the default VPC), and a description on a rule to a
   group or prefix list (moto keeps a description on CIDR rules only).
   The tug of war is documented, not refused: a rule on a group whose ACK
   `SecurityGroup` lists `ingressRules`/`egressRules` is revoked at that
   group's next sync. Refusing it, as question 3 proposes for
   `RolePolicyAttachment`, waits on the builder (a new question).

   **Answered** (2026-11-15, item ACKQ7-1, the builder: "ACKQ7-1: as
   recommended (Yes. Refuse it with a terminal condition that names the
   conflict, the same answer proposed for ack question 3
   (RolePolicyAttachment on an ACK Role with policies), so both
   rule-beside-owner kinds behave alike. Until then it is only
   documented.)"): a `SecurityGroupIngress` or `SecurityGroupEgress`
   whose group is an ACK `SecurityGroup` listing inline rules goes
   terminal with a condition naming the conflict, and question 3's
   `RolePolicyAttachment` the same way.

   **Built** (2026-11-15): `refuseWhenSet` on a reference in
   `cloudcontrol/types.yaml`, honoured by the generic Cloud Control
   reconciler (`docs/cloudcontrol.md` section 12, item 4):
   `SecurityGroupIngress`'s `groupRef` is refused when the ACK
   `SecurityGroup` lists `spec.ingressRules`, `SecurityGroupEgress`'s
   when it lists `spec.egressRules` (only the direction the group owns).
   A plain `groupId` is not checked. Proven on moto by
   `TestSecurityGroupRuleBesideOwner`.
8. **A service ACK has no controller for** (EventBridge Scheduler,
   rank 10). The operator runs our manager beside an ACK controller, and
   takes its identity from it: the ServiceAccount's role annotations, the
   credentials Secret, the region, CARM and the flags (section 7). With no
   ACK Scheduler controller there is nothing to find, nothing to copy the
   identity from, and the manager would never run. Options:
   - run it beside another ACK controller (EventBridge's, as Scheduler is
     an EventBridge product), with that controller's identity, which then
     needs the `scheduler:*` rights too;
   - an install of its own: a Deployment, ServiceAccount and identity the
     user configures, as ACK's chart does, outside the operator;
   - leave such services out until ACK has a controller for them.

   Proposed: the first, beside EventBridge's controller, documented as
   needing `scheduler:*` on that role.

   **Answered** (2026-11-09): build it, at the implementer's judgment.
   Built as proposed: `pkg/operator` runs the scheduler
   manager beside ACK's EventBridge controller (`Beside`), copying its
   identity; section 8, item 12, says what that asks of the role.
9. **IAM group membership: exclusive or not** (rank 15). Terraform has
   both: `aws_iam_group_membership` owns a group's whole list of users,
   `aws_iam_user_group_membership` adds one user to listed groups and
   leaves the rest. An exclusive kind removes any member another writer
   added (a second object, the console, Terraform), and that writer adds
   it back: the tug of war of questions 3 and 7. `UserGroupMembership`
   is built non-exclusive, remembering in `status.groups` what it put so
   a group taken off its list is still removed. Assumed (coordinator,
   2026-11-09); the builder to confirm. An exclusive group-side kind can
   be added later beside it.

   **Answered** (2026-11-09): group membership stays
   non-exclusive, as built.
10. **IAM `AccessKey`** (rank 15). `CreateAccessKey` returns the secret
    access key once, and never again. A kind has to put it somewhere,
    and ACK's runtime has no pattern for writing a secret out (it only
    reads them, as `SecretKeyReference`). Options:
    - the controller writes a Kubernetes Secret, named in the spec, in
      the object's namespace. The manager then needs rights to create
      and update Secrets, and a lost Secret means rotating the key;
    - the controller writes to an external secret store (Secrets Manager,
      through a reference), which adds a second service and its rights
      to the IAM manager;
    - leave `AccessKey` out.

    Recommended: leave it out. A static key is a long-lived credential
    for a user, where the identity in this repository is a workload's
    role (IRSA or EKS Pod Identity, section 7), and the coordinator
    reports that the direction for identity points the same way.
    Each of the other options would make this repository a writer of
    credentials, which nothing else here is. If a package needs one
    later, the first option is the smallest. `LoginProfile`,
    `SSHPublicKey`, the account alias and the password policy do not
    depend on the answer and go ahead.

    **Answered** (2026-11-09): build it, writing a Kubernetes
    Secret. The secret key, returned only by the create, goes into a
    Secret in the object's namespace, named by a spec field with a default,
    owned by the `AccessKey` object; it is never overwritten on a resync,
    never logged, and never put in status or events. Rotation is a new
    `AccessKey`, never a change to one. Deleting the object deletes the key
    and its Secret. Queued after F01 (`docs/handoff.md`), with tests that
    the secret value appears in no log and no status.
11. **Which account an Organizations kind acts in** (F01 and the kinds
    after it: Identity Center, Control Tower, the security services'
    organization settings). Organization-level APIs run in the
    organization's management account, and some in a delegated
    administrator's account (Identity Center, and policies once a
    delegation policy allows it). Our manager runs with the identity of
    ACK's controller for the same service, as every manager here does
    (section 7), and ACK's own `Account` and `OrganizationalUnit` act in
    the same account. Nothing in a kind names an account. Options:
    - the manager acts in whatever account its identity is, and a
      platform team installs the Organizations managers with the
      management account's role (or the delegated administrator's) and
      keeps them out of workload clusters;
    - a per-object account field, which ACK's CARM already gives:
      annotate the namespace with `services.k8s.aws/owner-account-id`
      and map it to a role in the management account;
    - refuse to start unless the account is the organization's
      management account (checked with `DescribeOrganization`), which
      would also refuse a delegated administrator.

    Recommended: the first, with the second where one cluster serves
    several accounts, and document that these kinds must not run with a
    workload account's role. The cluster holding them holds the
    organization's guardrails (an SCP can lock out every account), so the
    namespace they live in needs the tightest RBAC; that is a note in the
    README, not a code check. The builder to confirm. Not blocking the
    kinds.

    **Answered** (2026-11-09): the scope of permissions attached to any
    identity in a namespace is commensurate with what it manages. An
    identity for organization-level things is constrained at the
    organization level; an identity that manages a GCP project has no
    org-level roles. A principal's permission scopes align with what it
    operates against. Cross-project or cross-account role grants or
    resource builds are therefore trickier but not impossible: identities
    need careful management and a way to request more access from the
    owning team when needed.

    So the Organizations kinds get an organization-scoped identity of their
    own (the management account's, or a delegated administrator's), in a
    namespace that holds only organization-level objects, and no
    account-level manager ever holds an Organizations permission. Section
    7.5 names that install and gives each kind's least-privilege IAM
    policy. Cross-account access (a workload team asking the organization
    team for more) is Bundt's feature, an access request to the owning
    team, and out of scope for this repository.
12. **What deleting an `Organization` does** (F01). `DeleteOrganization`
    works only on an organization with no member accounts and cannot be
    undone. Recommended: deleting the object never deletes the
    organization, it only stops managing it.

    **Answered** (2026-11-09): an organization is not deletable, so it is
    not treated as such. The deletion-policy annotation is forced to
    retain (abandon), which reflects the operational reality anyway, and
    made immutable, enforced by a webhook, a schema or both.
    Built (section 6.28): the controller has no `DeleteOrganization` call
    at all (the guarantee), and a ValidatingAdmissionPolicy requires
    `services.k8s.aws/deletion-policy: retain` on every Organization and
    refuses its change or removal. A CRD's own CEL cannot see
    `metadata.annotations`, and the repository has no webhook server, so
    the policy is CEL in the API server. The policy's list of retain-only
    kinds is where later undeletable kinds join.
13. **Identity of the Cloud Control manager** (the spike in
    `docs/cloudcontrol.md`, branch `agent/cloudcontrol-spike`). The generic
    Cloud Control manager serves types ACK has no controller for, so the
    operator has no ACK controller to run it beside and copy the identity
    from (section 7; `Beside` answered the same question for one service in
    question 8). The manager is built on ACK's runtime, so CARM, team CARM
    and `IAMRoleSelector` work unchanged once it has a base identity.
    Options (`docs/cloudcontrol.md` section 10 has the table):
    - beside an ACK controller with its identity, as Scheduler is beside
      EventBridge: but one process serves many services, and that role
      would need every Cloud Control type's permissions;
    - **its own manager per AWS service**, installed by the operator from a
      small configuration (role ARN or Pod Identity, region, the kinds to
      serve): ServiceAccount `ack-extensions-cloudcontrol-<service>`, one
      image with `--reconcile-resources` for that service's kinds, only
      those CRDs installed, in ACK's namespace so CARM's ConfigMaps are
      shared, its role from the generated IAM policy merged per service;
    - one manager and one role for every Cloud Control type;
    - a static bundle outside the operator.

    Recommended: the second, which keeps ACK's one controller and one role
    per service (question 5) and least privilege per service. The builder
    to decide, with the other Cloud Control decisions in
    `docs/cloudcontrol.md` section 12 (go or not, the API group, the
    default for write-only properties, a sandbox account for real-AWS runs).

    **Answered** (2026-11-09), all five Cloud Control decisions,
    recorded in `docs/cloudcontrol.md` ("Decisions"):
    1. go, with limits: productionize the generic manager, roll types out
       in foundation order, each proven on the fake and marked untested
       on real AWS until it has a real run; ACK-generated kinds where
       ACK's generator gives better behaviour; Upjet the fallback;
    2. the API group `<service>.cloudcontrol.aws.hfl.dev`, matching a
       separate Bundt Provider, `hfl.aws-cloudcontrol`;
    3. identity: "I think it's closer to the one shared cloud control
       manager, but not exactly. I think the scoping should be at the
       environment level, so each environment gets an identity attached,
       and not through Workload Identity but instead through Pod
       Identity. Important distinction there, Pod Identity is newer. I
       don't think a per-service manager is the correct thing. Loosely,
       this follows the KCC model of a GSA and KSA workload identity
       bound that is enabled within a namespace to run KCC, and really
       that namespace has a scope that it works within." Built: a
       `CloudControlContext` per namespace; the operator runs that
       namespace's manager in its own namespace (as Config Connector does
       in `cnrm-system`) as `ack-extensions-cloudcontrol-<namespace>`,
       bound by an EKS Pod Identity association to the environment's
       role, watching only that namespace, with Kubernetes rights only
       there (`docs/cloudcontrol.md` section 10). The per-service
       managers recommended above are not built;
    4. Secret references only for write-only fields marked as secrets,
       opt-in per field;
    5. a sandbox AWS account is coming for one real run per type (the
       builder creates it); the live-test switch and the account's
       CloudFormation template are prepared, credentials by federation
       from the offload VMs' Google service account, never stored keys.
14. **IAM `VirtualMFADevice`** (F03). **Decided** (2026-11-09):
    built here on ACK's generator (hand-written if it must be), not on
    Cloud Control, since Cloud Control never returns the seed (the Cloud
    Control `VirtualMFADevice`, PR #44, is closed). `CreateVirtualMFADevice`
    returns the Base32 seed (and a QR code PNG) once; the create writes the
    seed, and optionally the PNG, into a Kubernetes Secret owned by the
    object, never logged and never written over: the same pattern as
    `AccessKey` (6.30). Queued after `AccessKey` (`docs/handoff.md`).
15. **Control Tower's `LandingZone` through Cloud Control** (F07). Deleting
    an `AWS::ControlTower::LandingZone` decommissions the landing zone: the
    organization's guardrails, the log archive and audit accounts' setup,
    and every enabled control. That is `Organization`'s case (question 12)
    and worse, since it can be undone only by setting the landing zone up
    again. Options:
    - serve it retain-only: add its resource to
      `config/admission/retain-only.yaml`, so every object must carry
      `services.k8s.aws/deletion-policy: retain`. The Cloud Control
      reconciler would still call `DeleteResource` for an object without
      the annotation that predates the policy, so the guarantee is the
      policy alone, not a missing call as for `Organization`; a per-type
      "never delete" in `cloudcontrol/types.yaml`, which the generic
      reconciler honours, would close that;
    - leave `LandingZone` out: a landing zone is set up once, by hand or by
      AWS's own tooling, and adopted nowhere;
    - serve it like any type.

    Recommended: the first, with the per-type "never delete" in the same
    change, so it is the same guarantee as `Organization`'s. Not built
    until the builder answers; `EnabledControl` and `EnabledBaseline` (a
    control or baseline on an OU, which a delete only disables) are served
    without it, unproven on the fake (no emulator has Control Tower).

    **Answered** (2026-11-10): the first, retain-only like
    `Organization`, with `neverDelete` and the retain-only admission
    policy; and for the fake, a test double or recordings for Control
    Tower. Built (`docs/cloudcontrol.md` section 7, batch 3):
    `neverDelete: true` in `cloudcontrol/types.yaml`, `landingzones` in
    `config/admission/retain-only.yaml`, an in-memory test double in
    `cloudcontrol/test/fake/controltower.go` and `TestLandingZone`. A
    never-deleted type is left out of the live-test role and never swept.
16. **A reference from `VPNConnection` to ACK's `TransitGateway`** (F05,
    section 6.32). The connection's other end is our `VPNGateway` or a
    transit gateway, which ACK's ec2-controller manages. A
    `transitGatewayRef` needs ACK's `TransitGateway` type, as `AccessKey`
    and the Organizations kinds reference ACK's kinds: ACK's ec2-controller
    as a Go module here (today only its `pkg/tags` is copied), a new
    upstream dependency. Options:
    - add `github.com/aws-controllers-k8s/ec2-controller` `v1.23.1` (the
      version already pinned), alias `TransitGateway` in
      `services/ec2/apis/v1alpha1/ack_kinds.go`, and register its scheme;
    - leave `transitGatewayID` a plain ID.

    Recommended: the first, the same pattern as the IAM and
    Organizations references. Built meanwhile: the plain ID.

    **Weight, 2026-11-12:** the catalog's `vpc` chart cannot wire a VPN
    gateway to its VPC, or propagate its routes, in one render without
    `VPNGateway.spec.vpcRef` and `VPNGatewayRoutePropagation.spec.routeTableRef`,
    and the four default-object kinds it needs (`aws_default_*`) take a
    `vpcRef` too. All of it waits on this answer (section 5, "The
    catalog's charts").
    `VPNGatewayRoutePropagation`'s `routeTableRef` (PR #50) waits on the
    same answer. So do `VolumeAttachment.spec.instanceRef` and a `Volume`
    whose Availability Zone comes from an instance (the `ec2-instance`
    chart's `ebs_volumes`; section 5). The Cloud Control kinds no longer
    wait on it: their references read ACK's objects as unstructured, so
    need no Go module (`docs/cloudcontrol.md` section 12, item 4).

    **Answered** (2026-11-13, the builder: "Q16 yes"): take ACK's
    ec2-controller as a Go dependency (`v1.23.1`, the pinned version),
    alias `TransitGateway` and the other ACK types the references need,
    and add the `vpcRef`s, `routeTableRef`, `instanceRef` and the
    `aws_default_*` kinds that wait on it.

    **Progress** (2026-11-15): built, ACK's ec2-controller `v1.23.1` as a
    Go module (`UPSTREAM.md`), its `VPC`, `RouteTable`, `TransitGateway`
    and `Instance` aliased in `services/ec2/apis/v1alpha1/ack_kinds.go`
    (the SDK shapes of those names ignored in `generator.yaml`), its
    CRDs in the test harness, and `VPNGateway.spec.vpcRef`,
    `VPNConnection.spec.transitGatewayRef`,
    `VPNGatewayRoutePropagation.spec.routeTableRef`,
    `VolumeAttachment.spec.instanceRef` and `Volume.spec.availabilityZoneRef`
    (sections 6.11, 6.13, 6.14, 6.32, 6.34). Left: the four
    `aws_default_*` kinds (section 5, "The catalog's charts").
    Then `DefaultSecurityGroup` (section 6.37); left: `DefaultNetworkACL`,
    `DefaultRouteTable`, `DefaultVPC`.

    **Answered** (2026-11-15, item ACKQ16-1, the builder: "ACKQ16-1: as
    recommended (Yes to both, as Terraform does: network ACL entries and
    subnet associations, route table routes and propagating VPN gateways,
    all exclusive and never deleted. DefaultVPC adopts the region's
    default VPC (isDefault=true) and manages its DNS settings and tags,
    with no vpcRef.)"): the three remaining kinds are exclusive like
    `DefaultSecurityGroup` and never deleted; `DefaultVPC` takes the
    region's default VPC with no `vpcRef`.

    **Done** (2026-11-15): `DefaultNetworkACL`, `DefaultRouteTable` and
    `DefaultVPC` (sections 6.39 to 6.41), proven on moto. With
    `DefaultSecurityGroup` the four `aws_default_*` kinds the catalog's
    `vpc` chart needs are built. Assumed: ACKQ16-1-A1 (found by the VPC,
    not by the default object's ID) and ACKQ16-1-A2 (no IPv6 block or
    `force_destroy` on `DefaultVPC`).
17. **The name of the per-environment context for the ACK-generated
    kinds** (section 7.6). Built as `core.aws.hfl.dev/v1alpha1`
    `ACKContext`, one per namespace, named `ack`: a sibling of
    `CloudControlContext`, in a group that is not a service's, as Config
    Connector's context is in `core.cnrm.cloud.google.com`. Names and API
    groups are the builder's. Recommended: keep it; a rename now costs a
    CRD and the docs, later it costs every environment's object.

    **Answered** (2026-11-15, item ACKCTX, the builder: "as recommended
    (Q17 keep ACKContext `ack` in core.aws.hfl.dev (renaming later costs
    every environment's object). Q18 the operator also runs ACK's own
    controllers for each context, so an environment has one role and one
    place that says what it runs.)"): the name stays,
    `core.aws.hfl.dev/v1alpha1` `ACKContext`, one per namespace, named
    `ack`.
18. **ACK's own controllers per environment.** An `ACKContext` runs our
    managers per environment; ACK's own controllers (its `DBInstance`,
    `Role`, `VPC`) still run wherever ACK's chart put them, cluster-wide
    as their own role. So an environment's AWS surface is on two
    identities: its role for our kinds, ACK's for ACK's. Options:
    - the operator also runs ACK's controller per context entry
      (`ack-<service>-controller-<namespace>`, ACK's image at the version
      UPSTREAM.md pins, ACK's ClusterRole bound in the namespace), so one
      context is the environment's whole ACK surface on one role, with
      ACK's recommended policy added to `task ack:iam`. The operator would
      then deploy upstream images and their RBAC: a new upstream
      dependency of the install;
    - Bundt installs ACK's chart per environment itself (`watchNamespace`
      the environment, an association for its ServiceAccount), and the
      operator only refuses an overlap, as it does for ours;
    - leave ACK's controllers cluster-wide.

    Recommended: the first, as the next change, so an environment has one
    role and one place that says what it runs. Not built until the
    builder answers.

    **Answered** (2026-11-15, item ACKCTX, the builder: "as recommended
    (Q17 keep ACKContext `ack` in core.aws.hfl.dev (renaming later costs
    every environment's object). Q18 the operator also runs ACK's own
    controllers for each context, so an environment has one role and one
    place that says what it runs.)"): the first option. Designed and
    built in section 7.7.

19. **Do other list-like fields follow A3?** Decision A3 made
    `Organization`'s two lists additive (A3, 2026-11-10; section 6.28):
    what is enabled outside Kubernetes is kept and reported in
    `status.unmanaged<List>`. Two cases A3 does not settle:
    - **Tags.** `Policy` (and every ACK kind) syncs tags exclusively:
      a tag added outside Kubernetes is removed (ACK's `syncTags`, copied
      from upstream). Making tags additive here would diverge from ACK
      and from every ACK controller beside ours.
    - **Taking on by listing.** Built: listing an entry that is already
      enabled makes the object own it, so taking it off the list later
      disables it (an import). The alternative is to own only what the
      object itself enabled, so a found entry is never disabled from
      Kubernetes even after it is listed.

    Recommended: tags stay as ACK has them (A3 was asked about the
    organization's settings, and a tag is not one); listing takes an entry
    on, as built, since that is what importing it means. Not changed until
    the builder answers.

    **Answered** (2026-11-15, item ACKQ, the builder: "ACKQ: as recommended (Q19 tags stay as ACK has them (exclusive) and listing takes an entry over, as built; AccountPlacement retain-only, delete leaves the account; IAM database auth, no Data API kind; contribute the two moto operations upstream and leave it until then.)"):
    as recommended and as built. Tags stay exclusive, as ACK syncs them;
    listing an entry already enabled takes it over. Nothing changes.

20. **Validation on Cloud Control kinds' status** (found by
    `TestEveryKindOnSchemaFake`, 2026-11-11). The generated CRDs keep the
    registry schema's `enum`, `minLength` and `maxLength` on read-only
    properties in `status` (`status.status` of Security Hub's
    `DelegatedAdmin`: `ENABLED`, `DISABLE_IN_PROGRESS`). When AWS returns
    a value the pinned schema does not list (a new state, a longer
    string), the API server refuses the manager's status patch, and the
    object stays unsynced until the schema zip is updated and the CRD
    regenerated. The schema fake showed it for seven types (it filled
    read-only values outside the enums; it now keeps to them).
    Options: drop value validation (`enum`, lengths, bounds, patterns
    already dropped) from `status` in `crdgen`, keeping types; or keep it
    as documentation and accept the risk.

    Recommended: drop it from `status` only. Cloud Control is the source
    of a status value, not the user, so validating it can only wedge an
    object; `spec` keeps its validation. Not changed until the builder
    answers.

    **Answered** (2026-11-11): the recommendation, value checks dropped
    from `status` only. `crdgen` keeps a status property's type and
    structure but writes no `enum`, `minLength`/`maxLength`,
    `minimum`/`maximum` or `minItems`/`maxItems` under `status`
    (`pattern` was already dropped everywhere); `spec` keeps all of them.
    Regenerated: 103 of the 292 Cloud Control CRDs changed.
    `TestNoValueChecksInStatus` fails if any committed CRD (Cloud Control
    and ACK-generated) has a value check under `status`, and
    `TestGenerateDropsValueChecksFromStatusOnly` checks the generator
    itself on every registry type.

21. **The live-test role at IAM's limit** (2026-11-11). With 292 Cloud
    Control types the sandbox template's role needs 10 managed policies
    of 6,144 characters (54,401 characters of actions, already one
    statement per service, `iamgen.Compact`): IAM's default maximum per
    role. The next type added makes `task cloudcontrol:generate` fail.
    Options:
    - the role holds only the kinds chosen for live runs: a `live: true`
      per type in `cloudcontrol/types.yaml` (or a list beside
      `liveTestActions`). Live runs are sampled anyway, and a kind new to
      the role needs a redeploy of the stack either way;
    - wildcards per service and verb (`ec2:Describe*`, `guardduty:Get*`),
      wider than the schemas ask for, in the sandbox account only;
    - raise the quota on managed policies per role to 20 (Service Quotas,
      in the sandbox account), which only defers it.

    Recommended: the first, starting with the kinds proven on moto (the
    moto recheck) and the free kinds the next live runs sample; the
    template then shrinks to a few policies. Until the builder answers,
    no more types are added (the moto upgrades go on).

    **Answered** (2026-11-11): the first option. The live-test
    role holds permissions only for the kinds sampled on live runs,
    starting with the free ones; every other kind is proven on the fakes
    only. Built as `liveKinds`, a list beside `liveTestActions` in
    `cloudcontrol/types.yaml` (first: `AWS::IAM::SAMLProvider`,
    `AWS::SSO::PermissionSet`, `AWS::SSO::Assignment`, the kinds with an
    end-to-end test that AWS does not charge for); the registry marks them
    `Live`, the sandbox template is built from them alone (one managed
    policy) and the sweeper lists them alone. The limit stays IAM's
    default of 10 managed policies: the generator fails beyond it and
    `TestLiveRoleWithinManagedPolicyLimit` checks the committed template.
    The type freeze above is lifted.

22. **Where S3 Control's manager runs beside ACK** (2026-11-12). The
    brief for `PublicAccessBlock` (section 6.36) said S3 Control has no
    ACK controller and asked for `Beside{"s3control": "s3"}`, as
    Scheduler runs beside EventBridge. ACK does have one,
    `aws-controllers-k8s/s3control-controller` (`v1.10.0`, chart
    `s3control-chart`, `AccessPoint` only), so `pkg/operator` already
    runs our s3control manager beside it, as for every service ACK has.
    Adding the `Beside` entry too would run a second s3control manager
    beside ACK's s3 controller wherever both ACK controllers are
    installed: two identities reconciling the same objects. Options:
    - beside ACK's s3control-controller only (built): a cluster that
      wants the account's block in the classic install also installs
      ACK's s3control-controller;
    - beside ACK's s3 controller only (`Beside`), for clusters with ACK's
      s3 controller and no s3control-controller: needs `servicesBeside`
      to stop running our manager beside ACK's own s3control-controller;
    - both, with the operator choosing one when both are installed.

    Recommended: the first. It is what the operator does for every
    service ACK has a controller for, it keeps one manager per service
    per namespace, and per environment (`ACKContext`, the default for
    account-level kinds) no ACK controller is needed at all. Not built:
    the `Beside` entry, until the builder answers.

    **Answered** (2026-11-13, the builder: "Q22 keep as built"): our
    s3control manager runs beside ACK's s3control-controller only, as for
    every service ACK has; no `Beside` entry.

23. **Create-time gaps on ACK's own kinds** (2026-11-15, from question
    1's answer). Question 1's answer is built as annotations on ACK's own
    objects, acted on by our manager beside ACK's controller
    (`docs/extensions.md`). That fills a field our manager can set after
    ACK has made the resource (a key's rotation period, its enabled
    state) or around ACK's delete (emptying a bucket). It cannot fill a
    parameter of ACK's own create call: an instance's network interface
    groups, primary IPv6, placement group ID and SEV-SNP
    (`RunInstances`), a database restored to a point in time or from S3
    (a different create call), a certificate validated by email
    (`RequestCertificate`), a record set created with `UPSERT`. Options:
    - **wait for upstream** for these, with the notes in
      `docs/upstream-notes.md` filed by a person;
    - **a copy of ACK's kind in our group** (for example
      `ec2.aws.hfl.dev` `Instance`), generated here from the controller's
      own `generator.yaml` with the fields off `ignore`: a second kind for
      one resource, which charts would have to choose, and a migration
      (section 3, "Retiring a kind") when ACK ships the field;
    - **a small kind of ours beside ACK's** where the gap is a step, not
      a field: `CertificateValidation` (ready when the certificate is
      `ISSUED`), `DBInstanceRestore` (a restore that ACK's `DBInstance`
      then adopts by `adopt-or-create`).

    Recommended: wait for upstream for the `Instance` and ACM
    validation-method fields (the catalog's charts do not need them to
    render), and build the two small kinds (`CertificateValidation`
    first: the `acm` chart needs "ready when issued") if their notes are
    declined or not taken up in a release; never a copy of an ACK kind.
    Not built until the builder answers.

    **Answered** (2026-11-15, item ACKQ1-1, the builder, verbatim):

    > Wait for upstream on the Instance and ACM validation fields. Build
    > two small kinds of ours beside ACK's (CertificateValidation first,
    > then DBInstanceRestore) if their upstream notes are declined. Never
    > copy an ACK kind into our group unless we're extending it with known
    > bits that it is missing or broken.
    >
    > for any kinds that are broken or have missing attributes, we should
    > fill those gaps and ship the fixes in our own krm-extensions repos
    > for those identtical but fixed kinds

    So: the `Instance` and ACM validation-method fields wait for upstream
    (`docs/upstream-notes.md` notes 5 and 11); `CertificateValidation`,
    then `DBInstanceRestore`, are built if their notes are declined. The
    second paragraph is a standing rule for the repository, recorded in
    section 3, "Fixed copies of ACK's kinds": where an ACK kind is broken
    or misses attributes, we ship the identical kind with the fix in our
    group. Applied first to s3-controller's `Bucket` (the read panic,
    section 8 item 15).

24. **An ARN from another object's status inside a policy document**
    (2026-11-16, from the catalog's eks chart, krm-packages PR #237). The
    module's `attach_encryption_policy` writes an IAM policy whose
    `Resource` is the chart's own KMS key's ARN. ACK's `Key` has that ARN
    only in its status (the key ID is random), and a policy document is a
    string ACK's `Policy` (and `Role`'s inline policies) take as written:
    ACK's references fill one field with one value, never a value inside
    a document. Ways to fill it:
    - **The chart, with no kind:** name the key by its alias instead of
      its ARN, as IAM allows: `Resource` `arn:aws:kms:<region>:<account>:key/*`
      with the condition `ForAnyValue:StringEquals` on `kms:ResourceAliases`
      = `alias/<the chart's alias>` (the chart already makes the alias and
      knows the account and region). The policy grants exactly the key the
      alias names, now and after a re-render, and needs nothing here.
    - **A fixed copy of ACK's `Policy`** (section 3) with
      `policyDocumentRefs`: named placeholders in the document, each filled
      from a referenced object's field before the create and on every
      read. A hand-written resolver (ACK's generator cannot do it), and a
      second `Policy` kind every chart would choose between.
    - **A small kind of ours**, `iam.aws.hfl.dev` `PolicyDocument`, that
      renders a document with values from other objects into its status,
      which ACK's `Policy` cannot read either (no reference to a status
      string): it does not help without the copy above.

    Recommended: the chart's alias condition (first), which needs no new
    kind and keeps one `Policy` kind; build the fixed copy only if a chart
    needs an ARN that no alias or tag condition can stand for. Not built
    until the builder answers.

    **Answered** (2026-11-17, item ACKQ24-1, the builder: "ACKQ24-1: as
    recommended (Grant by alias: Resource
    arn:aws:kms:<region>:<account>:key/* with ForAnyValue:StringEquals
    kms:ResourceAliases = alias/<chart alias>. No new kind, one Policy
    kind for every chart; build the placeholder Policy copy only if a
    chart needs an ARN no alias or tag condition can stand for.)"): the
    first option. The eks chart grants its key by its alias in the
    catalog; nothing is built here. The fixed copy of `Policy` with
    placeholders waits for a chart that needs an ARN no alias or tag
    condition can stand for.

25. **A policy on `FileSystem` that can reference its own ARN** (item
    EFSPOL, 2026-11-16, from the catalog's efs chart, krm-packages PR #243).
    The module's two transport statements (`deny_nonsecure_transport`,
    `deny_nonsecure_transport_via_mount_target`) name the file system's
    own ARN, which exists only in its status, and ACK's `FileSystem`
    takes its policy as a string written before the file system exists.
    The chart refuses both statements today, and any statement without
    `resources`, so the module's default `attach_policy` needs both
    flags `false` (or `attach_policy: false`). Recommended: keep
    refusing for now, since a policy adopted from Terraform must not
    change on first apply, and ask this repository for a file system
    policy that can reference its own ARN; revisit if teams hit the
    refusal often.

    **Answered** (2026-11-17, item EFSPOL, the builder: "EFSPOL: as
    recommended (Keep refusing for now (a policy adopted from Terraform
    must not change on first apply) and ask ack-extensions for a file
    system policy that can reference its own ARN; revisit if teams hit
    the refusal often.)"): the chart keeps refusing the two statements.
    This repository is asked for a file system policy that can reference
    its own ARN (a field or kind on `FileSystem`, in the manner of
    question 24's placeholder `Policy` copy: a named placeholder in the
    document filled from the file system's own `status.ackResourceMetadata.arn`).
    **Built** (2026-11-18, section 6.48): a kind, `efs.aws.hfl.dev`
    `FileSystemPolicy`, with `fileSystemRef` and the placeholder
    `${fileSystemARN}`. The catalog's efs chart can drop its refusal of
    the two transport statements by rendering a `FileSystemPolicy`
    (and no `FileSystem.spec.policy`) once it is released.

26. **How CloudTrail's `Trail` starts logging and selects events** (F10,
    2026-11-19). ACK's cloudtrail-controller (`v1.10.0`, 2026-11-10;
    read-only that day: no open pull request or `community` issue) makes a
    `Trail` but never calls `StartLogging`, and its CRD has no
    `isLogging`, `eventSelectors`, `advancedEventSelectors` or
    `insightSelectors` (18 of the trail's 31 CloudFormation attributes
    uncovered, `docs/coverage/foundation.md`). A trail that does not log
    is no audit trail, so F10 is the largest foundation gap left. Cloud
    Control cannot serve it (`AWS::CloudTrail::Trail` is ACK's type, and
    two controllers must not manage one trail). Two of this repository's
    rules point different ways:
    - `docs/coverage/foundation.md` F10 (2026-11-09) proposes a sidecar
      kind of ours, `cloudtrail.aws.hfl.dev` `TrailLogging`, by
      `trailRef` or `trailARN`: `isLogging` and the three selector lists,
      typed and validated by its CRD, with its own status;
    - question 1's answer and the standing rule after it (section 3,
      "Fixed copies of ACK's kinds"; `docs/extensions.md`) make an
      annotation on ACK's own object the first choice for what ACK's kind
      lacks, and a fixed copy of the kind where an annotation cannot fill
      it. `StartLogging`/`StopLogging`, `PutEventSelectors`,
      `PutAdvancedEventSelectors` and `PutInsightSelectors` all act on a
      trail ACK has made, so annotations can fill every one:
      `cloudtrail.aws.hfl.dev/is-logging: "true"`, and the selectors as
      JSON in CloudTrail's own shapes (`cloudtrail.aws.hfl.dev/event-selectors`,
      `.../advanced-event-selectors`, `.../insight-selectors`), checked
      by our manager (`InvalidAnnotation` Warning events), which
      ACK's CRD cannot validate.

    Either way it needs a cloudtrail manager here beside ACK's
    cloudtrail-controller (a new service in `pkg/operator`, as S3's
    extension has) and a `UPSTREAM.md` row for cloudtrail-controller
    (`v1.10.0`, not a Go module: its `Trail` CRD copied into
    `hack/ack-crds` for the tests, as s3-controller's `Bucket` is). ACK's
    own cloudtrail-controller in an `ACKContext` is a pin under ACKPINS
    (section 7.7), added only when a catalog chart needs it. moto 5.2.5
    has `StartLogging`, `StopLogging`, `GetTrailStatus`,
    `PutEventSelectors`, `GetEventSelectors` and `PutInsightSelectors`,
    not `PutAdvancedEventSelectors`.

    Recommended: **the annotations**, as the standing rule says: one
    `Trail` kind for every chart, nothing to migrate when ACK ships the
    fields (the chart moves the values into the spec), and the pattern
    `pkg/extend` already has for KMS and S3. `is-logging` alone covers
    what a trail needs to work; the selectors follow in the same change.
    The sidecar is the fallback if typed selector fields matter more than
    one kind. Not built until the builder answers.

    **Answered** (2026-11-23, the builder, relayed by the coordinator):
    annotations on ACK's `Trail`, as recommended:
    `cloudtrail.aws.hfl.dev/is-logging`, and the event, advanced event and
    insight selectors as JSON; our cloudtrail manager in `pkg/operator`
    acts on them; an `UPSTREAM.md` row for cloudtrail-controller `v1.10.0`
    with its `Trail` CRD copied into `hack/ack-crds` for the tests; what
    moto lacks of the selectors unit-tested and recorded.

    **Built** (2026-11-23, `docs/extensions.md`): `services/cloudtrail`, a
    manager with no kind of its own beside ACK's cloudtrail-controller
    (`MANAGER_IMAGE_CLOUDTRAIL`), and its `Trail` extension
    (`services/cloudtrail/pkg/extend/trail`): `is-logging`
    (`StartLogging`/`StopLogging`, read with `GetTrailStatus`),
    `event-selectors` and `advanced-event-selectors` (both through
    `PutEventSelectors`, the only call that puts either: CloudTrail has no
    `PutAdvancedEventSelectors` operation; the two annotations together are
    refused), `insight-selectors` (`PutInsightSelectors`; `[]` turns
    Insights off). Proven on moto (`TestTrailExtension`); moto 5.2.5 does
    keep advanced selectors put through `PutEventSelectors`, so they are
    shown end to end too. What moto does differently (section 4.4) is
    unit-tested: switching back from advanced to event selectors, and
    turning Insights off. Upstream note 18 drafted. F10's 18 uncovered
    attributes stay uncovered in `docs/coverage/` (the coverage counts
    fields of kinds, not annotations, as for KMS's).

27. **The shape of an S3 `Object` kind** (plan section 5, rank 17;
    `aws_s3_object` in three of the catalog's tracked modules, 2026-11-19).
    S3 objects have no CloudFormation type, so Cloud Control cannot serve
    them, and ACK's s3-controller (`v1.16.0`) has none; a kind here is
    hand-written on ACK's runtime (`PutObject`'s body is a stream the
    generator does not map). What is not settled is where the content
    comes from: Terraform's `content`, `content_base64` and `source` (a
    local file, which has no meaning in a cluster). Options: inline
    `content` and `contentBase64` only; or those plus `contentFrom` (a key
    of a ConfigMap or Secret, re-put when its value changes, as the
    ElastiCache auth token's SHA-256 annotation detects a change, section
    6.47). Either way an object is small (the API server's object limit,
    about 1.5 MB, bounds inline content), drift is read with
    `HeadObject` (ETag and metadata) and put back, and delete removes the
    current version only (Terraform's default; `force_destroy`-like
    removal of every version would be a further field).

    Recommended: inline `content` and `contentBase64`, plus `contentFrom`
    for a ConfigMap or Secret key, with `bucketRef` to ACK's `Bucket` (or
    ours, section 6.38), `key`, `contentType`, `cacheControl`,
    `contentDisposition`, `contentEncoding`, `metadata`,
    `serverSideEncryption`, `kmsKeyRef` and `tags`, in
    `s3.aws.hfl.dev` beside the fixed `Bucket`. Not built until the
    builder answers.

    **Answered** (2026-11-23, the builder, relayed by the coordinator):
    inline `content` and `contentBase64`, plus `contentFrom`, a ConfigMap
    or Secret key, put again when its value changes, by the hash
    annotation of section 6.47; hand-written on ACK's runtime, as above.

    **Built** (2026-11-23): `s3.aws.hfl.dev` `Object`, section 6.49.

28. **The "not foundation" exclusions against the Upjet ranking**
    (2026-11-28, HFL-699; the last paragraph 2026-12-23).
    `cloudcontrol/excluded.yaml` keeps nine types
    out of the Cloud Control route as not what a chart creates for a
    platform foundation: EC2 `SpotFleet`, `EC2Fleet`, `CarrierGateway`
    (Wavelength) and `Host` (billed while allocated), Direct Connect's
    `PrivateVirtualInterface`, `PublicVirtualInterface` and
    `TransitVirtualInterface` (on a physical circuit), and the Outposts
    `LocalGatewayRoute` and `LocalGatewayRouteTableVPCAssociation`. The
    Upjet gap list (`docs/coverage/upjet-gaps.csv`) ranks all nine tier 1,
    and Upjet's maintainers test seven of them. Batch 15 served every
    other provisionable type with a clean CRD, tier 3 included, so the
    exclusion is now the only thing between these and a kind: each would
    be one line in `types.yaml`, on the schema fake (moto 5.2.5 has
    `RequestSpotFleet`, `CreateFleet`, `CreateCarrierGateway` and
    `AllocateHosts`, and none of Direct Connect's virtual interfaces).
    Should they be served?

    Recommended: serve the fleets, the carrier gateway and the three
    virtual interfaces (a kind costs nothing until an object is made, and
    the fleets and the virtual interfaces are what a platform team
    writes beside a VPC or a Direct Connect gateway, which is served),
    keep `Host` and the Outposts types excluded (dedicated hardware,
    billed or set up with AWS outside a chart). Not changed until the
    builder answers.

    The same rule keeps out more types with a clean CRD, each one line in
    `types.yaml` too: EC2 `FpgaImage`, `IPv4Pool`,
    `SqlHaStandbyDetectedInstance` and `CapacityReservationFleet`, Direct
    Connect `Connection`, `Lag` and `ResiliencyGroup`, the other Outposts
    types, and IAM Identity Center `Instance` (an account's own). The goal
    is now a kind for everything that can be declared (HFL-1582), and these
    are most of the gaps left. Recommended: serve them all, `Host` and
    Outposts included. A kind costs nothing until an object is made.
29. **Should this install refuse create-only changes on ACK's own kinds?**
    (2026-12-12, BND-502.) ACK's CRDs come from ACK's charts and its
    controllers from upstream's images, so the patches under `patches/` change
    nothing that is installed. On released ACK the matrix found 10 changes
    reported synced while AWS kept the old value, and 2 that made a second
    resource (`docs/mutation-matrix.md`).

    **Answered (decided by Brandon, 2026-12-13): yes, at admission.** The
    install ships `config/admission/create-only.yaml`, one
    `ValidatingAdmissionPolicy` and binding per ACK kind, generated by
    `hack/ack-immutable.sh` from the same data as the patches, and on by
    default (BND-507). The patches are offered upstream meanwhile
    (`docs/upstream-create-only.md`). Alternatives not taken: install patched
    CRDs (a second owner for ACK's CRDs, which every ACK upgrade can
    overwrite); run patched controllers (a fork of each); wait for upstream.
30. **Should Cloud Control kinds replace ACK's for the types with false
    successes?** (2026-12-12, BND-502.) On the fake, Cloud Control kinds
    refused every create-only and name change tried, and compare against a
    fresh read, with no per-type code.

    Recommended: not yet. Real handlers have not been seen, the types would
    get a second kind each with its own references and a migration, and
    question 29's policy closes the create-only half for less. Decide after
    the live runs of the same matrix.

    **Answered (decided by Brandon, 2026-12-13): yes, start now.** The
    alternative, deciding after the live runs, was not taken. The first slice
    (BND-509) serves ec2 `VPC`, `Subnet`, `SecurityGroup`, `RouteTable` and
    `NatGateway`, installed only by `config/replace-ack`, with migration by
    adoption; the live runs still decide whether this stays
    (`docs/cloudcontrol-replacements.md`, which lists the other kinds).
    The replacement manager checks for ACK owners across namespaces before
    and after adoption (BND-514). The operator grants cluster-wide list
    access only to the five ACK kinds used by this check.

31. **Should the live-test role also require the workflow file?** (2026-12-13,
    BND-512.) `tf-infra` trusts any job of this repository in the `live`
    environment (`sub` and `aud`). The environment deploys from `main` only
    and each run is approved, so what is left is another workflow on `main`
    naming `live`, approved by mistake.

    Recommended: yes, before the first run. In `tf-infra`'s
    `terraform/aws/live-test-role`, add to the trust's `StringEquals`
    `token.actions.githubusercontent.com:job_workflow_ref` =
    `highfivelabs/ack-extensions/.github/workflows/live-aws.yml@refs/heads/main`
    (AWS STS has the condition key). Alternative: leave the trust as it is
    and rely on the branch rule and the approval.

32. **May the live-test role delete EKS log groups?** (2026-12-13, BND-512.)
    The matrix's EKS `logging` case turns control-plane logging on, and EKS
    then makes `/aws/eks/<cluster>/cluster`, which outlives the cluster. The
    role has no CloudWatch Logs actions, so a live run skips the case.

    Recommended: yes, later. In `tf-infra`, allow `logs:DescribeLogGroups`
    and `logs:DeleteLogGroup` on `/aws/eks/hfl-live-ack-*`, then run the case
    and have the matrix sweep delete the group. Alternative: leave the case
    to moto. The first run does not wait for this.
