#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
dir=hack/canary
cluster=ack-bnd-513-$$
ns=ack-canary-system
node_image="${KIND_NODE_IMAGE:-kindest/node:v1.37.0}"
flagger_version=1.41.0
flagger_image="ghcr.io/fluxcd/flagger:${flagger_version}"
prom_image=docker.io/prom/prometheus:v3.5.0
fake_url=http://moto.fake-aws.svc.cluster.local:5000
moto_manifest=config/fake-aws/moto.yaml
moto_image="$(sed -n 's/^ *image: \(docker.io\/motoserver\/moto:.*\)$/\1/p' "${moto_manifest}")"
moto_digest="$(sed -n 's/^#   \(sha256:.*\)$/\1/p' "${moto_manifest}")"

fail() { echo "FAIL: $*" >&2; exit 1; }
wait_for() {
  local description="$1" deadline=$((SECONDS + $2))
  shift 2
  until "$@"; do
    (( SECONDS < deadline )) || fail "${description}"
    sleep 2
  done
}

go test ./hack/canary
"${dir}/build.sh"
[[ "$(crane digest "${moto_image}")" == "${moto_digest}" ]] || fail "moto digest changed"
platform="linux/$(docker info --format '{{.Architecture}}' | sed 's/^aarch64$/arm64/; s/^x86_64$/amd64/')"

work="$(mktemp -d)"
export KUBECONFIG="${work}/kubeconfig"
started=0
cleanup() {
  local status=$?
  if (( started )); then
    if (( status != 0 )) && [[ -s "${KUBECONFIG}" ]]; then
      kubectl --request-timeout=5s get pods -A >&2 || true
      kubectl --request-timeout=5s -n "${ns}" describe canary ack-ec2 >&2 || true
      for deploy in ack-ec2 ack-ec2-primary checker flagger prometheus; do
        kubectl --request-timeout=5s -n "${ns}" logs "deploy/${deploy}" --tail=30 >&2 || true
      done
    fi
    kind delete cluster --name "${cluster}" || true
  fi
  rm -rf "${work}"
}
trap cleanup EXIT

started=1
kind create cluster --name "${cluster}" --image "${node_image}" --kubeconfig "${KUBECONFIG}" --wait 180s
# Follow tests/operator/run.sh for public multi-platform images. Docker save
# can retain index entries for platforms whose content it did not pull.
for image in "${moto_image}" "${flagger_image}" "${prom_image}"; do
  crane pull --platform "${platform}" "${image}" "${work}/upstream.tar"
  kind load image-archive --name "${cluster}" "${work}/upstream.tar"
done
kind load docker-image --name "${cluster}" \
  ack-canary-local:stable ack-canary-local:broken ack-canary-local:healthy ack-canary-local:checker

for namespace in "${ns}" primary canary; do kubectl create namespace "${namespace}"; done
runtime="$(go list -m -f '{{.Dir}}' github.com/aws-controllers-k8s/runtime)"
kubectl apply -f "${runtime}/config/crd/bases" -f config/crds/bases/ec2.aws.hfl.dev_volumes.yaml \
  -f config/rbac/ec2-manager-role.yaml -f "${moto_manifest}" \
  -f "${dir}/checker.yaml" -f "${dir}/prometheus.yaml"
kubectl -n fake-aws rollout status deploy/moto --timeout=180s
kubectl -n "${ns}" rollout status deploy/checker --timeout=180s
kubectl -n "${ns}" rollout status deploy/prometheus --timeout=180s

helm install flagger oci://ghcr.io/fluxcd/charts/flagger --version "${flagger_version}" \
  -n "${ns}" --set meshProvider=kubernetes \
  --set metricsServer="http://prometheus.${ns}.svc:9090" --set image.pullPolicy=Never \
  --wait --timeout 180s

kube_ip="$(kubectl -n default get service kubernetes -o jsonpath='{.spec.clusterIP}')"
fake_env="$(go run ./hack/noaws env "${fake_url}" "${kube_ip}")"
# Render and verify the ACK container before it starts. Apply the non-Deployment
# resources alongside the checked Deployment.
kubectl create --dry-run=client -f "${dir}/controller.yaml" -o json |
  jq -s '.[] | if .kind == "List" then .items[] else . end | select(.kind != "Deployment")' | kubectl apply -f -
kubectl create --dry-run=client -f "${dir}/controller.yaml" -o json |
  jq -s '.[] | if .kind == "List" then .items[] else . end | select(.kind == "Deployment")' >"${work}/controller.json"
# shellcheck disable=SC2086 # noaws emits whitespace-delimited NAME=value pairs
kubectl set env --local -f "${work}/controller.json" ${fake_env} -o json >"${work}/guarded.json"
jq '{items:[.]}' "${work}/guarded.json" | go run ./hack/noaws verify-deployments
kubectl apply -f "${work}/guarded.json" -f "${dir}/analysis.yaml"

kubectl -n "${ns}" wait --for=jsonpath='{.status.phase}'=Initialized canary/ack-ec2 --timeout=180s
kubectl -n "${ns}" rollout status deploy/ack-ec2-primary --timeout=120s
kubectl wait --for=condition=Established crd/volumes.ec2.aws.hfl.dev --timeout=30s

primary_state() {
  local image="$1" scope="$2" config="$3"
  kubectl -n "${ns}" get deploy ack-ec2-primary -o json |
    jq -e --arg image "ack-canary-local:${image}" --arg scope "--watch-namespace=${scope}" --arg config "${config}" '
      .spec.template.spec.containers[0] as $c |
      ($c.image == $image) and (($c.args | map(select(startswith("--watch-namespace=")))) == [$scope]) and
      ([$c.env[] | select(.name == "CONFIGURED_SCOPE") | .valueFrom.configMapKeyRef.name] == [$config])
    ' >/dev/null || fail "primary pod template: expected image=${image} watch=${scope} config=${config}"
  [[ "$(kubectl -n "${ns}" get configmap "${config}" -o jsonpath='{.data.namespace}')" == "${scope}" ]] ||
    fail "primary ConfigMap ${config} did not contain ${scope}"
  echo "primary image=${image} watch=${scope} config=${config} data.namespace=${scope}"
}

submit_candidate() {
  kubectl -n "${ns}" get deployment ack-ec2 -o json |
    jq --arg image "ack-canary-local:$1" '.spec.template.spec.containers[0] |= (
      .image = $image |
      .args |= map(if startswith("--watch-namespace=") then "--watch-namespace=canary" else . end) |
      (.env[] | select(.name == "CONFIGURED_SCOPE") | .valueFrom.configMapKeyRef.name) = "candidate-scope"
    )' | kubectl replace -f -
}

volume_synced() {
  kubectl -n "$1" get volume "$2" -o json |
    jq -e 'any(.status.conditions[]?; .type == "ACK.ResourceSynced" and .status == "True")' >/dev/null
}

canary_scaled_down() {
  [[ "$(kubectl -n "${ns}" get deploy ack-ec2 -o jsonpath='{.spec.replicas}')" == 0 ]]
}

metric_is() {
  kubectl get --raw "/api/v1/namespaces/${ns}/services/prometheus:9090/proxy/api/v1/query?query=ack_canary_probe_success" |
    jq -e --arg want "$1" '.data.result | length == 1 and .[0].value[1] == $want' >/dev/null
}

kubectl apply -f "${dir}/volume.yaml"
jq -n --arg namespace primary '{
  apiVersion:"ec2.aws.hfl.dev/v1alpha1", kind:"Volume", metadata:{name:"primary-volume",namespace:$namespace},
  spec:{availabilityZone:"us-west-2a",size:1,volumeType:"gp3"}
}' | kubectl apply -f -
wait_for "primary never reconciled its Volume" 90 volume_synced primary primary-volume
canary_scaled_down || fail "target was running before analysis"
if volume_synced canary canary-volume; then fail "primary reconciled the canary Volume"; fi
primary_state stable primary stable-scope-primary
primary_generation="$(kubectl -n "${ns}" get deploy ack-ec2-primary -o jsonpath='{.metadata.generation}')"

echo "== Broken build"
submit_candidate broken
broken_reports_success() {
  local logs
  logs="$(kubectl -n "${ns}" logs deploy/ack-ec2 2>/dev/null)" || return 1
  if [[ "${logs}" == *"deliberately skipped Volume tag write"* ]] && volume_synced canary canary-volume; then
    echo "broken build skipped the write while ACK.ResourceSynced=True"
    return 0
  fi
  return 1
}
wait_for "broken candidate did not demonstrate ACK false success" 130 broken_reports_success
kubectl -n "${ns}" wait --for=jsonpath='{.status.phase}'=Failed canary/ack-ec2 --timeout=180s
wait_for "failed candidate still running" 30 canary_scaled_down
wait_for "Prometheus did not observe the failed probe" 15 metric_is 0
kubectl -n "${ns}" logs deploy/checker >"${work}/broken.log"
grep 'check failed: moto Volume .* baseline="baseline" .* observed="baseline"' "${work}/broken.log"
kubectl -n "${ns}" describe canary/ack-ec2 |
  grep 'external check change-volume-tag-and-read-moto failed'
primary_state stable primary stable-scope-primary
[[ "$(kubectl -n "${ns}" get deploy ack-ec2-primary -o jsonpath='{.metadata.generation}')" == "${primary_generation}" ]] ||
  fail "primary Deployment generation changed during the failed rollout"
echo "Flagger Failed, Prometheus=0, stable primary retained"

echo "== Healthy build"
submit_candidate healthy
kubectl -n "${ns}" wait --for=jsonpath='{.status.phase}'=Succeeded canary/ack-ec2 --timeout=240s
wait_for "healthy candidate still running after promotion" 30 canary_scaled_down
wait_for "Prometheus did not observe the successful probe" 15 metric_is 1
kubectl -n "${ns}" rollout status deploy/ack-ec2-primary --timeout=120s
kubectl -n "${ns}" logs deploy/checker | grep -E '^[0-9/]+ [0-9:]+ moto Volume | check passed$'
primary_state healthy canary candidate-scope-primary
kubectl -n "${ns}" get deploy -o json | go run ./hack/noaws verify-deployments
echo "Flagger Succeeded, Prometheus=1, primary inherited both forms of scope"
