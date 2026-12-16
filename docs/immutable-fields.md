# Immutable fields in ACK

What AWS Controllers for Kubernetes (ACK) do when a spec field AWS treats as
immutable changes. Read on 2026-12-12 (BND-500): the source at the pins
(`upstream.yaml`: code-generator v0.67.0 `5a7bcc2c`, runtime v0.67.0
`6655c743`) and a run of the released rds-controller v1.14.2, ec2-controller
v1.23.1 and s3-controller v1.15.0 on kind against moto
(`tests/immutable/run.sh`). Rerun on AWS Emulator 1.0.338 on 2026-12-15
(HFL-1318): the same 45 checks, none different
([`fake-cloud-agreement.md`](fake-cloud-agreement.md)).

The wider measurement (14 kinds, the fields CloudFormation marks create-only,
and the patches that mark them) is in
[`mutation-matrix.md`](mutation-matrix.md) and
[`immutable-create-only.md`](immutable-create-only.md) (BND-502). This page
describes upstream, without those patches.

## How ACK knows

One thing: `is_immutable: true` on a field in a controller's `generator.yaml`
(code-generator `pkg/config/field.go` lines 470-473,
`pkg/model/field.go` lines 236-246). The generator turns it into a CRD rule,
`self == oldSelf`, "Value is immutable once set"
(`templates/apis/crd.go.tpl` lines 25-26,
`templates/apis/type_def.go.tpl` lines 11-12), so the API server refuses the
change. The runtime has no list of its own.

The list is short. In the twelve account-level controllers `upstream.yaml`
pins, 39 spec fields in 24 of 62 kinds carry the rule. RDS `DBInstance` marks
only `availabilityZone`; EC2 `VPC` and `Subnet` mark nothing.

## What happens to everything else

The change is accepted, and what follows depends on the controller's update
code for that kind. The runtime compares the spec with what it read from AWS
and calls `Update` when they differ (`pkg/runtime/reconciler.go` lines
1059-1178). It never deletes and recreates. The run found four outcomes:

| Outcome | Case | What the object says | AWS (moto) | Changed back |
| --- | --- | --- | --- | --- |
| Refused at admission | `DBInstance.availabilityZone`, `Bucket.name`, `SecurityGroup.description` | nothing changes | unchanged | nothing to do |
| **Silently ignored** | `Subnet.cidrBlock`, `Subnet.availabilityZone` | **`Ready=True`, `ACK.ResourceSynced=True`**, the new value in the spec | **old value** | syncs |
| Loops | `DBInstance.storageEncrypted`, `DBInstance.masterUsername` | `Ready=False`, `ACK.ResourceSynced=False`, no reason or message; `ModifyDBInstance` again every 30 seconds | old value | `Ready=True` |
| AWS refuses, retried | `VPC.cidrBlocks` (primary block) | `Ready=False`, `ACK.Recoverable=True` with AWS's `OperationNotPermitted`, retried with backoff | old value | `Ready=True` |

No case recorded a Kubernetes event.

* **Silently ignored:** the EC2 `Subnet` update is hand-written
  (`customUpdateSubnet`), handles the fields it can modify, and returns the
  desired object as the result, so fields it cannot modify are reported as
  applied. The next resync sees the difference and does the same again.
* **Loops:** `ModifyDBInstance` has no such parameter. The controller sends
  the call without the field and sets `ACK.ResourceSynced=False` after every
  modify, so the object never settles.
* **AWS refuses:** a code a controller lists as terminal
  (`exceptions.terminal_codes`) gives `ACK.Terminal` and stops retrying; any
  other error gives `ACK.Recoverable`.
* **The region annotation** (`services.k8s.aws/region`), every kind: an
  annotation edit bumps no generation, so the runtime does not reconcile it
  (`pkg/runtime/reconciler.go` lines 118-137; annotation edits count only
  with the `IgnoreFieldDrift` feature gate). At the next reconcile (a spec
  edit or the resync) it returns a terminal error before it writes status
  (lines 358-368). The controller's log says "Resource already exists in
  region ..."; the object's conditions do not change and it stays
  `Ready=True`.

## What moto does not show

* **`DBInstance.engine`** (unmarked, sent to `ModifyDBInstance`): moto changed
  a MySQL instance to PostgreSQL and the object went `Ready=True`. AWS does
  not allow that change. What ACK then reports depends on AWS's error code
  (`InvalidParameterValue` and `InvalidParameterCombination` are terminal for
  `DBInstance`); only a live run settles which it sends.
* Moto's refusal of the primary CIDR block matches AWS's documented rule; the
  other AWS refusals were not exercised.
* The s3-controller panics reading a new bucket back from moto, so no S3
  object synced. The `Bucket.name` case is the CRD rule, which needs no sync.

## Deriving a replace-on list

The CRD rules are machine-readable (`x-kubernetes-validations` with
`oldSelf`), and reliable where present, but far from complete: an unmarked
field can be silently ignored. AWS's public CloudFormation resource schemas
([download](https://schema.cloudformation.us-east-1.amazonaws.com/CloudformationSchema.zip))
list `createOnlyProperties` and `conditionalCreateOnlyProperties` per type.
For example `AWS::EC2::Subnet` marks `CidrBlock`, `AvailabilityZone` and
`VpcId` create-only, and `AWS::RDS::DBInstance` marks `StorageEncrypted` and
`MasterUsername` create-only and `Engine` conditionally. A list is the union
of the CRD rules and those properties, mapped by name, with the mapping
reviewed.

## References to another object's outputs

An EC2 `VPC` and `Subnet` write `status.vpcID` and `status.subnetID`. An RDS
`DBSubnetGroup` (rds-controller v1.14.2) reaches `Ready=True` with either:

* `spec.subnetIDs` holding the IDs copied from those statuses; or
* `spec.subnetRefs[].from.name` naming the `Subnet` objects. The controller
  reads their `status.subnetID` and waits for them to be synced. The IDs are
  not written into `spec.subnetIDs`.

With `from.namespace` naming another namespace, the default install refuses:
`ACK.ReferencesResolved=False`, reason "cross-namespace resource reference is
not allowed. Set --enable-cross-namespace=true to allow it." With
`--enable-cross-namespace=true` (chart value `enableCrossNamespace`, default
`false`) the same object reaches `Ready=True`. The check is in the runtime
(`pkg/runtime/resource_reference.go` lines 42-63), so it applies to every
controller. The rights needed were already in the rds chart's ClusterRole
(`get` and `list` on `ec2.services.k8s.aws` `subnets` and
`subnets/status`); a namespace-scoped install grants Roles only in the
watched namespaces. The `Subnet` objects must be in the same cluster.
