# ACK controller canary spike (BND-513)

This is a local kind experiment with the ACK-generated EC2 extension manager,
one EBS Volume per watch namespace, moto 5.2.5, Flagger 1.41.0 and Prometheus
3.5.0. The ACK manager reconciles only `Volume`. Flagger uses its Kubernetes
blue/green provider. No workload traffic is sent to either controller.

```sh
go test ./hack/canary
hack/canary/run.sh
```

The run uses Docker, kind, kubectl, Helm, crane, jq, Python 3 and the repo's Go
toolchain. It builds and loads four local images, uses a separate kubeconfig,
and deletes its kind cluster on exit. `KIND_NODE_IMAGE` overrides the node
image. The ACK manager's service and identity endpoints and SDK environment
point at moto via the repo's fake AWS guard. The checker uses static fake
credentials and a client restricted to the same moto Service.

```mermaid
flowchart LR
    F[Flagger] -->|Rollout webhook| C[Volume checker]
    F -->|Metric query| P[Prometheus]
    P -->|Scrape| C
    C -->|Patch one spec tag value| V[Volume in canary]
    V -->|Reconcile| G[Candidate EC2 manager]
    G -->|Apply change| M[moto EC2]
    C -->|DescribeVolumes| M
    F -->|Copy Deployment template on success| B[Primary EC2 manager]
```

The checker gates the rollout on a direct read from moto. The primary starts
by watching `primary`, while each candidate watches `canary`.

## Experiment

1. Initialize the Flagger primary from the stable build and verify that it
   reconciles a Volume in `primary`. The target is scaled down between rollouts.
2. Submit a candidate built with a Go overlay that skips only the Volume tag
   write. It still creates the Volume and returns the normal successful update
   result, preserving ACK's status path. Observe `ACK.ResourceSynced=True`
   for evidence of false success.
3. Submit the healthy build. Compare the primary's image, watch argument,
   ConfigMap reference and ConfigMap data after each rollout.

Each rollout webhook finds the canary Volume in moto by its fixture tag,
patches only the `canary-revision` tag's value to a fresh nonce, then polls
`DescribeVolumes` for the nonce on the same Volume ID. The checker never
uses ACK status for the verdict. A missing object, failed API call, unchanged
tag or replacement Volume fails the check. The webhook returns HTTP 200 or
503. Prometheus scrapes `ack_canary_probe_success{kind="Volume"}` and the
check completion time. The Flagger metric requires a fresh success sample,
and the synchronous webhook checks the current candidate every analysis cycle.

## Results

The PR's end-to-end job ran the spike on kind with moto. Each broken-build
probe changed the desired tag while moto kept `baseline`. The injected
controller skipped the write and still reported `ACK.ResourceSynced=True`.
Two webhook failures reached Flagger's threshold. The primary Deployment's
generation stayed the same throughout the rejected rollout.

| Build | Flagger phase | Webhook / Prometheus | Primary image | Primary watch namespace | Primary ConfigMap / `data.namespace` |
| --- | --- | --- | --- | --- | --- |
| Stable | `Initialized` | — | `stable` | `primary` | `stable-scope-primary` / `primary` |
| Broken candidate | `Failed` | HTTP 503 / 0 | `stable` | `primary` | `stable-scope-primary` / `primary` |
| Healthy candidate | `Succeeded` | HTTP 200 / 1 | `healthy` | `canary` | `candidate-scope-primary` / `canary` |

The healthy candidate applied fresh tag values to the same moto Volume.
Flagger copied its watch flag and ConfigMap data into the newly promoted
primary. During that promotion, both deployments can reconcile the same
namespace until Flagger scales the candidate down.
[End-to-end run](https://github.com/highfivelabs/ack-extensions/actions/runs/49256032923/job/151538193897#step:7:190)

## Promotion boundary

Stock Flagger promotes the full pod template spec. Its Deployment controller
copies tracked ConfigMaps first and rewrites the primary's references to the
copies before updating the primary Deployment. A literal watch flag travels
with the pod template. Config tracking gives the primary its own ConfigMap
name, with the candidate's data inside it.
[Deployment promotion](https://github.com/fluxcd/flagger/blob/v1.41.0/pkg/canary/deployment_controller.go#L65-L126) · [ConfigMap tracking](https://github.com/fluxcd/flagger/blob/v1.41.0/pkg/canary/config_tracker.go#L296-L350)

For BND-506 and BND-522, a ring controller can own the primary's watch scope,
configuration and identity separately from the shadow runner. After analysis
passes, it can apply the approved image digest to the primary Deployment and
preserve those fields. This spike exercises Flagger's stock promotion to
measure where it crosses that boundary. A future ring needs disjoint write
ownership while its candidate runs. The measured signal covers one mutable
EC2 field against moto. Live estates and kind selection are separate work.
