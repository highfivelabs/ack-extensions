# Testing: what proves a kind

Three levels, cheapest first. Every kind has the first; the second where
moto has the service; the third is sampled over time.

| Level | Where | What it proves | Marked |
| --- | --- | --- | --- |
| Schema fake | `task check`, every Cloud Control kind moto lacks (`TestEveryKindOnSchemaFake`) | the CRD is served and accepts an example built from it; the spec reaches Cloud Control as the type's model (names, nesting, Secret references); Cloud Control's own rules (required, read-only, create-only, write-only, asynchronous requests); the identifier and read-only values land in the status; no update on a resync; one update carries a second value of each mutable value the test can build (a list's first element) to Cloud Control, with nothing create-only or read-only in it; a change to a write-only value inside a returned property, alone, is sent once; an object added with create-only values is refused and nothing is sent; kinds moto backs are not in this update (what is left unchanged: `cloudcontrol/zz_generated.update-test.md`); the delete ends | "unproven on fake" in the coverage data, with the reason |
| moto | `task check`, a backend in `cloudcontrol/test/fake` and a test in `cloudcontrol/test/e2e` (Cloud Control kinds), or `tests/e2e` (ACK-generated kinds) | the above, and what the service does in moto: values it validates, state it keeps, drift made through the service's own API put back | proven on fake (no note) |
| Live | the sandbox account only, sampled (below) | the real service: defaults, validation, eventual consistency, what moto gets wrong | a row in `docs/live-runs.md`'s ledger |

A third backend, AWS Emulator, can stand in for both fakes
(`ACK_TEST_BACKEND=aws-emulator`). It is not part of `task check`; CI runs
the ACK-kind tests on it beside moto (`task test:aws-emulator:ack`,
pinned to 1.0.338, judged against the expected failures in
`tests/e2e/aws-emulator-expected-failures.yaml`). What it covers and what
it gets wrong, and how the CI run is judged: `docs/aws-emulator.md`.

On kind, AWS Emulator is the first fake and moto the fallback per service
(`task immutable:matrix`, `task immutable:run`, the live matrix's dry run;
`tests/immutable/fake-aws.map`, `docs/aws-emulator.md` "On kind and in
Docker"). Where the two fakes give different answers for a case, the table
is `docs/fake-cloud-agreement.md`. Neither fake evaluates IAM or resource
policies, and AWS Emulator has one account and one Region: a live run
decides what the fakes cannot.

## In `task check`

Every kind is tested on a fake in `task check`, or its CRD says why not.
A Cloud Control type moto has no backend for is marked `unproven:` in
`cloudcontrol/types.yaml` (the batch tool writes the reason from moto's
service list) and runs on the schema fake; one with neither fails the
harness ("no fake backend"). Nothing in a test path can reach AWS
(`pkg/fakeaws`, `task noaws`; `docs/cloudcontrol.md` section 6).

Upjet's hand-written examples (HFL-700) run there too: `hack/cloudcontrol-gen`
turns each example of a served Cloud Control type whose every field the kind
can express into a fixture (`cloudcontrol/zz_generated.upjet-examples.json`,
162 of 548 on the first run), and `TestUpjetExamples` (`cloudcontrol/test/fake`,
no envtest) checks each against the kind's generated CRD (its schema and CEL
rules, as the API server would) and runs it through the fake Cloud Control on
the schema fake: created, read back with every property it set, deleted. A
field Upjet fills by reference gets a stand-in value. The rest, and why each
cannot be expressed (mostly a Terraform block CloudFormation shapes
differently), are listed in `cloudcontrol/zz_generated.upjet.md`. This proves
the example fits our kind, not what the service does with its values.

## Live runs

- **Where:** the sandbox account `hfl-test` (`$AWS_SANDBOX_ACCOUNT_ID`) in
  `us-east-2` only, as the IAM role `hfl-ack-live-tests` (declared in
  `tf-infra`), assumed from GitHub Actions over OIDC
  (`sts:AssumeRoleWithWebIdentity`, no stored keys, no session tags) in the
  `live` GitHub environment (which deploys from `main` only and requires a
  reviewer's approval on each run), with `ACK_EXT_LIVE=create-real-aws-resources`.
  `.github/workflows/live-aws.yml` is the one that does so, for the mutation
  matrix (`docs/live-runs.md`). Never from a laptop, never with a laptop AWS
  profile or stored keys.
- **What:** sampled over time, not every kind on every change, and only
  kinds that are free and quick to create (configuration objects: filters,
  rules, policies, settings). Nothing that costs money, even a little
  (decided by Brandon, 2027-01-01); a kind that does is tested on the fakes.
  One ledger row per kind per run in `docs/live-runs.md`; a kind is
  "untested on real AWS" until it has one.
- **Identity and scope (BND-502):** `hfl-ack-live-tests` (`tf-infra`
  `terragrunt/global/aws/live-tests/ack-extensions`) is scoped to `us-east-2`
  and the services under test (EC2 networking, Route 53, IAM, KMS, S3, RDS,
  EKS), restricted to resources carrying the tag `hfl.dev/live=ack-extensions`
  (EC2, KMS), the name prefix `hfl-live-ack-` (IAM, S3, RDS, EKS, KMS
  aliases), or records under `*.hfl-live.test` (Route 53), with permissions
  boundary `hfl-ack-live-boundary` (`AWS_LIVE_BOUNDARY_ARN`) required on any
  IAM role a run creates and account-wide S3 Block Public Access enforced on
  `hfl-test` (`docs/live-runs.md`). The earlier `ack-extensions-live-tests`
  offload-VM role (catalog `google-federated-role` chart, used for the
  2026-11 runs in the ledger) is historical. A test deletes every fixture it
  makes with the SDK and everything it retains (on a live run nothing else
  would; the sweeper finds only what carries the run's tag).

## Rechecking the fake against real AWS

A moto backend is a claim about the service. Each live run of a kind
proven on moto is also a recheck of that claim: when the live run and the
fake disagree, the ledger row says how, and the backend or its test is
fixed to match AWS (or the difference is written down where moto cannot
change). Sample at least one moto-proven kind per service each week, the
oldest live row first, so every backend is rechecked over time.

## Run CI locally

Every workflow job's work is a `task` target or a `hack/ci/` script, so
CI runs the same way on a laptop, an offload VM or GitHub's runner:

| Workflow job | Locally |
| --- | --- |
| tools (every job) | `task tools` (its `ci:tools`: task, kind, ko, crane, kubectl, helm at `hack/ci/tools.sh`'s pins into `bin/ci`, first on every task's `PATH`) |
| hfl-ci.yml plan (inside `hack/ci/pr.sh`) | `hack/ci/select.sh plan origin/main HEAD` |
| hfl-ci.yml check | `hack/ci/pr.sh check`: `task ci:check MODE=full` (or `MODE=groups GROUPS="iam"`) |
| hfl-ci.yml e2e | `hack/ci/pr.sh e2e`: `task operator-e2e`; `task operator-e2e:debug` after a failure |
| hfl-ci.yml e2e, after the operator e2e | `task test:aws-emulator:ack` (Linux with apt: it installs the pinned emulator) |
| nightly.yml full | `task tools`, `task check`, `task operator-e2e` |
| release.yml images | `task release TAG=v0.1.0` (needs registry write access) |
| hfl-ci.yml's check and e2e, as one | `task ci` (below) |

Go is go.mod's version, as `setup-go` picks it; `task ci` sets
`GOTOOLCHAIN` to it. The GitHub-only step (the nightly issue,
`hack/ci/nightly-report.sh`) has no local counterpart: `task ci`'s exit
status is the result.

Task fetches the krm-ci include (`Taskfile.yml`) into each checkout's
`.task/remote` the first time it reads the Taskfile there, through one
clone directory per user, so two `task` runs started at once in checkouts
with no cache can fail. In a new worktree, run `task ci:remote` once
before starting several tasks at once; `task ci` does it for its own
worktree. `task ci:remote-test` checks it.

## The merge gate

CI runs on GitHub for every pull request (`.github/workflows/hfl-ci.yml`,
from highfivelabs/krm-ci) on GitHub's free runners, since the repository
is public (HFL-818). **Its `ci` status is the merge gate: merge only when
`ci` is green on the pull request's head.** The same jobs can also run
before the push, on an offload Spot VM, which is optional:

```sh
task ci                                # by hand: HEAD (or SHA=..., CI_BASE=<base branch>)
task hooks; export HFL_PREPUSH_GATE=1  # opt in to running it on every push
```

`task ci` (`hack/ci/gate.sh`) checks the commit out into a temporary
worktree, makes `hfl-ci.yml`'s plan (`hack/ci/select.sh plan`, against the
merge base with `origin/main`), and runs on one VM what the plan
selects: `task tools`, then `task check` (mode full) or
`hack/ci/select.sh run GROUPS` (mode groups), then `task operator-e2e`
when the plan says `e2e=true`, then `task test:aws-emulator:ack` when it
says `emulator=true`. A docs-only change runs nothing. In GitHub CI, mode full is
`hack/ci/select.sh full`: `task check`, or, when krm-ci runs the job as
shards (its `test_shards`), this shard's part of it. The two packages that
take most of the time, `cloudcontrol/test/e2e` and `tests/e2e`, are split by
test name, the other packages by package, and the second shard also runs
the static checks and the build. `TestEveryKindOnSchemaFake` runs the kinds
in batches, each with its own API server: all at once they take it past
9 GB. The VM is
16 vCPUs and 64 GB (8 and 32 GB on a quota error, never smaller: `go vet`
needs the memory). Only the fakes (moto, AWS Emulator): no credentials
reach a test.

It then posts the commit status `offload/ci` (success or failure, the
machine type and the minutes; no link and no environment identifiers,
since the repository's statuses are public: the gate prints the run's
log location in the private offload bucket locally)
on the commit. The pre-push hook (`hack/hooks/pre-push`) does nothing
unless `HFL_PREPUSH_GATE=1`; with it, it runs the gate for every branch
commit pushed and refuses the push on a failure, and a commit that already
has `offload/ci` success is not run again. GitHub's `ci` runs `test` and
`e2e` whatever `offload/ci` says.
