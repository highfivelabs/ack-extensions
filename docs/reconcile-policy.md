# The reconcile policy: fence and observe

Every kind this repository serves (the ACK-generated managers under
`services/` and the Cloud Control manager) reads one annotation that says
what the controller may do while the object exists:

```yaml
metadata:
  annotations:
    krm.hfl.dev/reconcile-policy: pause   # manage | observe | pause
```

| Value | AWS calls | Status |
| --- | --- | --- |
| `manage`, or none | ACK's reconciler as upstream has it | ACK's |
| `pause` | none, read or write | `Paused` True; `ACK.ResourceSynced` and `Ready` False, reason `Paused` |
| `observe` | reads only | `Ready` False, reason `Drifted`, the message listing the fields that differ; `Ready` True, reason `Observed`, at zero diff; reason `NotFound` when the read finds nothing (nothing is created) |
| anything else | none | `Ready` False, reason `UnknownReconcilePolicy`, the message naming the value |

It is how a resource moves between clusters with no writes: fence the
source (`pause`), release it (`krm.hfl.dev/deletion-policy: abandon`, or
ACK's `services.k8s.aws/deletion-policy: retain`, then delete the object:
nothing is sent), adopt on the destination under `observe` until `Ready`
is True, then remove the annotation.

## The deletion policy

The deletion policy the other providers' extensions share is read beside
ACK's own, so one move recipe works on every provider:

```yaml
metadata:
  annotations:
    krm.hfl.dev/deletion-policy: abandon   # delete | abandon
```

| Value | Deleting the object |
| --- | --- |
| `delete`, or none | ACK's deletion policy decides, as upstream has it: the object's `services.k8s.aws/deletion-policy`, then the namespace's, then the controller's `--deletion-policy` |
| `abandon` | no AWS call, read or write; the finalizer is removed and the AWS resource stays |
| anything else | no call; the finalizer stays, `ACK.ResourceSynced` False with reason `UnknownDeletionPolicy` naming the value, until it is fixed. Only where ACK's own deletion policy is `delete`: under ACK's `retain` the object is released with no call whatever the value |

`abandon` is ACK's `retain` under the shared name. It wins over every ACK
setting, an object's `services.k8s.aws/deletion-policy: delete` included:
of two policies that disagree, the one that leaves the resource is kept.
It applies whatever the reconcile policy, so it releases a paused or
observed object with no call. ACK's own `retain` keeps working as before.
The S3 `force-destroy` extension follows it too: `abandon` leaves the
bucket's objects, and an unknown value empties nothing
(`docs/extensions.md`).

Only managers built with HFL-1101 or later read it. ACK's own
controllers, and any older manager (a rollback, or a `previous` version
slot still running one), ignore it and apply ACK's policy, whose default
is `delete`. Where either can reconcile the object, set ACK's
`services.k8s.aws/deletion-policy: retain` beside it.

The six singleton kinds (`DefaultVPC`, `DefaultSecurityGroup`,
`DefaultNetworkACL`, `DefaultRouteTable`, `AccountAlias`,
`AccountPasswordPolicy`) are taken over, not adopted, when the annotation
is removed: the status the observe read filled does not count without
ACK's finalizer (`reconcilepolicy.FindsSingleton`), so the create path
runs as for a new object. Observe compares only the fields the spec
sets, but take-over makes the singleton the spec's: the security group's
rules, the network ACL's entries and the whole password policy (a field
left out goes back to IAM's default) are written where the spec leaves
them out. Declare them before removing the annotation, or adopt with
`services.k8s.aws/adoption-policy: adopt` instead (`docs/slot-moves.md`).

Rolling a manager back to a version before HFL-1103 undoes that rule:
the older version takes a status identifier as taken over even without
the finalizer, and refuses such an object as not managed once observe is
removed. After a rollback, delete and recreate each singleton object
that has a status identifier and no ACK finalizer before removing the
annotation. Deleting it sends nothing to AWS, since it holds no
finalizer.

## How

`pkg/reconcilepolicy` wraps every resource manager factory, outside the
version-slot guard (`docs/slot-moves.md`): the generated managers through
`patches/code-generator/0005-reconcile-policy.patch` (the `main.go`
template), the Cloud Control manager in `cloudcontrol/cmd/manager`. ACK's
runtime is not patched; every AWS call its reconciler makes goes through
the resource manager, and the wrapper refuses them:

- `pause` and an unknown value: `ReadOne` returns the object with the
  conditions above and a requeue, before any call, so nothing after it in
  ACK's sync (create, update, late initialization) runs. `Create`,
  `Update`, `Delete`, `LateInitialize` and `IsSynced` make no call either.
  Deleting a paused object with deletion policy `delete` waits with the
  finalizer; with `retain` or `abandon` nothing is sent and it goes.
- `observe`: `ReadOne` reads, then compares the read with the declared
  spec by the kind's own delta, the one ACK updates from, and stops the
  sync there with the result in status. A field the declared spec leaves
  unset is not drift: it is AWS's to fill (a default or a late-initialized
  value). `Create`, `Update` and `Delete` are refused (reason
  `WriteRefused`); deleting an observed object that holds ACK's finalizer
  waits until its deletion policy is `retain` or `abandon`.
- `krm.hfl.dev/deletion-policy: abandon`: on an object being deleted,
  `ReadOne` returns the object unchanged with no call (so ACK's pre-delete
  sync finds no difference), and `Update` and `Delete` send nothing. ACK's
  runtime then removes the finalizer as after any successful delete.

A held object is looked at again every 30 seconds, an observed one every
5 minutes: ACK reconciles on spec changes only (unless its
`IgnoreFieldDrift` gate is on), so the requeue is how a changed annotation
is noticed once the object is paused or observed. Setting the annotation
on a managed object takes effect at its next reconcile; wait for the
`Paused` condition before relying on the fence.

ACK's own `services.k8s.aws/read-only` annotation works as upstream has
it (reads, no writes, drift only logged).

## What is proven

`pkg/reconcilepolicy` runs ACK's real reconciler (`Sync`) over the real
generated `Volume` manager and over the Cloud Control manager of
`AWS::GuardDuty::Detector`, each pointed at a loopback endpoint that
records every request and answers reads with a recorded response:
paused, no request at all (also on the delete path and for an object not
yet created); observed, reads only, with the drift in `Ready`; with no
annotation the same drift is written, so the endpoint does see writes.
`TestDeletionPolicy` takes a deleting object down the calls ACK's delete
path makes (`ReadOne`, the pre-delete `Update`, `Delete`): with `abandon`,
no request at all on either manager, also over an object's
`services.k8s.aws/deletion-policy: delete` and on a paused object; with
`delete` or none, `DeleteVolume` and `DeleteResource` are sent; an unknown
value sends nothing and requeues.

## Not covered

ACK's own controllers, run by the operator as ACK's images, do not read
the annotation; for those use ACK's `read-only` annotation, which still
reads.
