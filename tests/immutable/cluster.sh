# shellcheck shell=bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# Sourced by run.sh and matrix.sh: a kind cluster with the fake AWS (moto)
# and ACK's released controllers of ${SERVICES}, at the pins, with no way to
# reach real AWS. Sets NS, PY, work and fake_py.
#
# FAKE_AWS picks the fake: aws-emulator (AWS Emulator in a container beside
# the cluster, hack/aws-emulator/run.sh), moto (in the cluster), or auto, the
# default: each service by tests/immutable/fake-aws.map, AWS Emulator unless
# the map says moto. Both fakes run only when the map or FAKE_AWS needs them.
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT}"
export GOTOOLCHAIN=local
CLUSTER="${CLUSTER:-ack-immutable}"
NODE_IMAGE="${NODE_IMAGE:-kindest/node:v1.37.0}"
KEEP="${KEEP:-0}"
SETTLE="${SETTLE:-45}"
NS=ack-system
REGION="${REGION:-us-west-2}"
# EXTERNAL_AWS=<ip>:<port> puts a forwarder outside the cluster behind the
# fake AWS's Service name, in place of moto in the cluster. FAKE_PY_PORT is
# where this host reaches the same endpoint.
EXTERNAL_AWS="${EXTERNAL_AWS:-}"
FAKE_PY_PORT="${FAKE_PY_PORT:-15000}"
FAKE_AWS_CHOICE="${FAKE_AWS:-auto}"
case "${FAKE_AWS_CHOICE}" in auto | aws-emulator | moto) ;; *) echo "FAKE_AWS=${FAKE_AWS_CHOICE}: auto, aws-emulator or moto" >&2; exit 2 ;; esac
EMU_PY_PORT="${EMU_PY_PORT:-15002}"
EMU_NAME="${EMU_NAME:-ack-fake-aws-emulator-${CLUSTER}}"
PY="${ROOT}/.cache/moto-venv/bin/python"
[[ -x "${PY}" ]] || hack/moto.sh # boto3 for fake_py, whichever fake answers
arch="$(go env GOARCH)"
SERVICES="${SERVICES:-rds ec2 s3}"
# backend_of <service>: aws-emulator or moto. With EXTERNAL_AWS (a live run
# or its dry run) the one fake is the forwarder, called moto here.
backend_of() {
  [[ -z "${EXTERNAL_AWS}" ]] || { echo moto; return; }
  case "${FAKE_AWS_CHOICE}" in
    auto) awk -v s="$1" '$1==s {print $2; f=1} END {if (!f) print "aws-emulator"}' "${ROOT}/tests/immutable/fake-aws.map" | head -n 1 ;;
    *) echo "${FAKE_AWS_CHOICE}" ;;
  esac
}
# service_of <fake_py service name>: the map's service for a boto3 client.
uses_backend() { # uses_backend <backend>: whether any of SERVICES needs it
  local svc
  for svc in ${SERVICES} ${EXTRA_FAKE_SERVICES:-}; do [[ "$(backend_of "${svc}")" == "$1" ]] && return 0; done
  return 1
}
[[ "${PATCHED:-0}" != 1 ]] || hack/ack-immutable.sh --check

DOCKER_CONFIG="$(mktemp -d)"
echo '{}' >"${DOCKER_CONFIG}/config.json"
export DOCKER_CONFIG
work="$(mktemp -d)"
export KUBECONFIG="${work}/kubeconfig"
pf_pid=""
cleanup() {
  # Each step may fail (a port-forward already gone); the rest still run.
  [[ -n "${pf_pid}" ]] && kill "${pf_pid}" 2>/dev/null || true
  # A kept cluster keeps its fake: the emulator's container goes with the
  # cluster, and `hack/aws-emulator/run.sh down NAME` removes it after KEEP=1.
  if [[ -n "${EMU_STARTED:-}" ]]; then
    if [[ "${KEEP}" == 1 ]]; then echo "kept: kind cluster ${CLUSTER} and AWS Emulator container ${EMU_NAME}"; else hack/aws-emulator/run.sh down "${EMU_NAME}" || true; fi
  fi
  if [[ -n "${LOGS_DIR:-}" ]]; then
    for d in $(kubectl -n "${NS}" get deploy -o name 2>/dev/null); do
      kubectl -n "${NS}" logs "${d}" --tail=-1 >"${LOGS_DIR}/${d##*/}.log" 2>&1 || true
    done
  fi
  [[ "${KEEP}" == 1 ]] || kind delete cluster --name "${CLUSTER}" >/dev/null 2>&1 || true
  rm -rf "${work}" "${DOCKER_CONFIG}"
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
ok() { echo "ok: $*"; }
failed=0
# expect <what> <actual> <bash pattern>: record a mismatch and go on.
expect() {
  # shellcheck disable=SC2053
  if [[ "$2" == $3 ]]; then ok "$1"; else echo "MISMATCH: $1: got '$2', want '$3'"; failed=1; fi
}
retry() { local n=0; until "$@"; do n=$((n + 1)); [[ ${n} -ge 6 ]] && return 1; sleep $((n * 5)); done; }
# fake_py: boto3 with fake credentials, every endpoint at the fake that
# answers its service (FAKE_PY_ENDPOINTS, a JSON map of service to URL, read
# by tests/immutable/matrix.py; AWS_ENDPOINT_URL is the moto port-forward)
# and every other host behind a closed proxy port.
fake_py() {
  env -i PATH="${PATH}" HOME="${work}" \
    AWS_ACCESS_KEY_ID=testing AWS_SECRET_ACCESS_KEY=testing AWS_DEFAULT_REGION="${REGION}" \
    AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true \
    AWS_ENDPOINT_URL="http://127.0.0.1:${FAKE_PY_PORT}" FAKE_PY_ENDPOINTS="${FAKE_PY_ENDPOINTS:-{\}}" ${FAKE_PY_ENV[@]+"${FAKE_PY_ENV[@]}"} \
    HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9 NO_PROXY=127.0.0.1,localhost \
    "${PY}" -I -u "$@"
}

echo "== cluster"
kind get clusters | grep -qx "${CLUSTER}" && kind delete cluster --name "${CLUSTER}"
kind create cluster --name "${CLUSTER}" --image "${NODE_IMAGE}" --kubeconfig "${KUBECONFIG}" --wait 120s

# A live run's VM has the live identity: nothing in the cluster may ask the
# metadata server for its tokens.
if [[ "${MATRIX_LIVE:-}" == 1 ]]; then
  for node in $(kind get nodes --name "${CLUSTER}"); do
    for chain in FORWARD OUTPUT; do
      docker exec "${node}" iptables -I "${chain}" -d 169.254.169.254 -p tcp -m multiport --dports 80,443 -j DROP
    done
    docker exec "${node}" bash -c 'command -v curl >/dev/null && ! curl -s -o /dev/null -m 5 http://169.254.169.254/' \
      || { echo "matrix: ${node} still reaches the metadata server" >&2; exit 1; }
  done
fi

echo "== fake AWS (${FAKE_AWS_CHOICE})"
# ".svc", not ".svc.cluster.local": moto reads every bucket name from the path
# on the latter, and the S3 controller puts it in the host name. Naming the
# endpoint a custom one keeps requests to the bare host path-style.
MOTO_URL="http://moto.fake-aws.svc:5000"
EMU_URL="http://emulator.fake-aws.svc:4567"
FAKE_AWS="${MOTO_URL}"
dns_rewrites=""
if [[ -n "${EXTERNAL_AWS}" ]]; then
  kubectl create namespace fake-aws >/dev/null
  kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata: {name: moto, namespace: fake-aws}
spec:
  ports: [{port: 5000, targetPort: ${EXTERNAL_AWS##*:}}]
---
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata: {name: moto-external, namespace: fake-aws, labels: {kubernetes.io/service-name: moto}}
addressType: IPv4
ports: [{port: ${EXTERNAL_AWS##*:}}]
endpoints: [{addresses: ["${EXTERNAL_AWS%:*}"]}]
YAML
  dns_rewrites="moto"
else
  if uses_backend moto; then
    MOTO_IMAGE="$(sed -n 's/^ *image: \(docker.io\/motoserver\/moto:.*\)$/\1/p' config/fake-aws/moto.yaml)"
    retry crane pull --platform "linux/${arch}" "${MOTO_IMAGE}" "${work}/moto.tar"
    kind load image-archive --name "${CLUSTER}" "${work}/moto.tar" >/dev/null
    kubectl apply -f config/fake-aws/moto.yaml >/dev/null
    kubectl -n fake-aws set env deploy/moto MOTO_S3_CUSTOM_ENDPOINTS="${MOTO_URL}" >/dev/null
    kubectl -n fake-aws rollout status deploy/moto --timeout=180s >/dev/null
    dns_rewrites="moto"
  fi
  if uses_backend aws-emulator; then
    # AWS Emulator in a container on the kind network, emuproxy in front of
    # it (hack/aws-emulator/run.sh): pods reach the container's address.
    kubectl get namespace fake-aws >/dev/null 2>&1 || kubectl create namespace fake-aws >/dev/null
    read -r emu_ip emu_port < <(hack/aws-emulator/run.sh up "${EMU_NAME}" "${EMU_PY_PORT}")
    EMU_STARTED=1
    EMU_PY_PORT="${emu_port}"
    kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata: {name: emulator, namespace: fake-aws}
spec:
  ports: [{port: 4567, targetPort: 4567}]
---
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata: {name: emulator-external, namespace: fake-aws, labels: {kubernetes.io/service-name: emulator}}
addressType: IPv4
ports: [{port: 4567}]
endpoints: [{addresses: ["${emu_ip}"]}]
YAML
    dns_rewrites="${dns_rewrites} emulator"
    echo "AWS Emulator $(docker exec "${EMU_NAME}" aws-emulator -v | awk '/^Version/ {print $2}') at ${emu_ip}:4567 (emulator.fake-aws.svc), host port ${emu_port}"
  fi
fi
# endpoint_of <service>: the URL ACK's controller of that service is given.
endpoint_of() { if [[ "$(backend_of "$1")" == moto ]]; then echo "${MOTO_URL}"; else echo "${EMU_URL}"; fi; }
# S3 clients ask <bucket>.<endpoint host>: resolve those names to the fake.
corefile="$(kubectl -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')"
for fk in ${dns_rewrites}; do
  corefile="$(awk -v fk="${fk}" '{print} /^ *ready *$/ {print "    rewrite name regex (.+)\\." fk "\\.fake-aws\\.svc\\.cluster\\.local " fk ".fake-aws.svc.cluster.local answer auto"}' <<<"${corefile}")"
done
[[ -z "${dns_rewrites}" ]] || grep -q 'rewrite name regex' <<<"${corefile}" || fail "could not add the CoreDNS rewrite"
kubectl -n kube-system create configmap coredns --from-literal=Corefile="${corefile}" --dry-run=client -o yaml | kubectl apply -f - >/dev/null 2>&1
kubectl -n kube-system rollout restart deploy/coredns >/dev/null
kubectl -n kube-system rollout status deploy/coredns --timeout=120s >/dev/null
KUBE_HOST="$(kubectl get svc kubernetes -n default -o jsonpath='{.spec.clusterIP}')"
kubectl create namespace "${NS}" >/dev/null
kubectl -n "${NS}" create secret generic aws-creds \
  --from-literal=credentials=$'[default]\naws_access_key_id = testing\naws_secret_access_key = testing\n' >/dev/null

pin() { awk -v n="$1" -v f="$2" '$1=="-" && $2=="name:"{c=$3;next} c==n && $1==f":"{print $2;exit}' upstream.yaml; }
chart_dir() { # chart_dir <service>: the controller's Helm chart at the pin
  local svc="$1" mod="github.com/aws-controllers-k8s/$1-controller" dir
  if go list -m "${mod}" >/dev/null 2>&1; then
    go mod download "${mod}"
    dir="$(go list -m -f '{{.Dir}}' "${mod}")"
  else
    dir="${work}/src-${svc}"
    git init -q "${dir}"
    local ref
    ref="$(pin "${svc}-controller" commit)"
    git -C "${dir}" fetch -q --depth 1 "https://${mod}" "${ref:-refs/tags/v1.8.0}"
    git -C "${dir}" checkout -q FETCH_HEAD
  fi
  echo "${dir}/helm"
}
for svc in ${SERVICES}; do
  version="$(pin "${svc}-controller" version)"
  # route53-controller is not pinned (nothing here is built from it).
  [[ "${svc}" != route53 ]] || version=v1.8.0
  image="public.ecr.aws/aws-controllers-k8s/${svc}-controller:${version#v}"
  echo "== ACK's ${svc}-controller ${version}"
  retry crane pull --platform "linux/${arch}" "${image}" "${work}/${svc}.tar"
  kind load image-archive --name "${CLUSTER}" "${work}/${svc}.tar" >/dev/null
  helm upgrade --install "ack-${svc}" "$(chart_dir "${svc}")" -n "${NS}" \
    --set aws.region="${REGION}" \
    --set aws.endpoint_url="$(endpoint_of "${svc}")" \
    --set aws.identity_endpoint_url="$(endpoint_of "${svc}")" \
    --set aws.allow_unsafe_aws_endpoint_urls=true \
    --set aws.credentials.secretName=aws-creds \
    --set log.level="${LOG_LEVEL:-debug}" \
    ${RESOURCE_TAGS_JSON:+--set-json "resourceTags=${RESOURCE_TAGS_JSON}"} \
    --set image.pullPolicy=IfNotPresent >/dev/null
  patched=""
  # PATCHED=1: the pin's CRDs plus patches/<service>-controller/.
  if [[ "${PATCHED:-0}" == 1 ]]; then
    src="${ROOT}/.cache/ack-controllers/${svc}-controller"
    [[ ! -e "${src}/.git" ]] || { git -C "${src}" checkout -q --force HEAD && git -C "${src}" clean -qfd; }
    for p in "${ROOT}/patches/${svc}-controller/"*.patch; do
      [[ -e "${p}" ]] || continue
      git -C "${src}" apply "${p}"
      kubectl apply --server-side --force-conflicts -f "${src}/helm/crds" >/dev/null
      echo "applied $(basename "${p}") to ${svc}-controller"
    done
    # A patch to the controller's code: its binary, built from the patched
    # pin, in place of the released one.
    src="${ROOT}/.cache/ack-controllers/${svc}-controller"
    if [[ -e "${src}/.git" ]] && ! git -C "${src}" diff --quiet -- '*.go'; then
      (cd "${src}" && CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" GOTOOLCHAIN=auto go build -o "${work}/patched-${svc}/controller" ./cmd/controller)
      printf 'FROM %s\nCOPY controller /bin/controller\n' "${image}" >"${work}/patched-${svc}/Dockerfile"
      docker load -i "${work}/${svc}.tar" >/dev/null
      docker build -q -t "${image}-patched" "${work}/patched-${svc}" >/dev/null
      kind load docker-image --name "${CLUSTER}" "${image}-patched" >/dev/null
      patched="${image}-patched"
    fi
  fi
  deploy="$(kubectl -n "${NS}" get deploy -l "app.kubernetes.io/name=${svc}-chart" -o jsonpath='{.items[0].metadata.name}')"
  [[ -z "${patched}" ]] || kubectl -n "${NS}" set image "deploy/${deploy}" "controller=${patched}" >/dev/null
  # shellcheck disable=SC2046
  kubectl -n "${NS}" set env "deploy/${deploy}" $(go run ./hack/noaws env "$(endpoint_of "${svc}")" "${KUBE_HOST}") >/dev/null
  kubectl -n "${NS}" rollout status "deploy/${deploy}" --timeout=180s >/dev/null
done
kubectl get deploy -A -o json >"${work}/deployments.json"
go run ./hack/noaws verify-deployments <"${work}/deployments.json" || fail "an AWS client in the cluster could reach real AWS"
if [[ -z "${EXTERNAL_AWS}" ]] && uses_backend moto; then
  kubectl -n fake-aws port-forward svc/moto "${FAKE_PY_PORT}:5000" >/dev/null 2>&1 &
  pf_pid=$!
  # A port-forward left by an earlier run would hold the port and answer for
  # a cluster that is gone: the host must reach this cluster's moto.
  for _ in $(seq 1 20); do
    kill -0 "${pf_pid}" 2>/dev/null || fail "kubectl port-forward to moto exited: is port ${FAKE_PY_PORT} in use?"
    curl -s -o /dev/null "http://127.0.0.1:${FAKE_PY_PORT}/moto-api/" && break
    sleep 1
  done
  curl -s -o /dev/null "http://127.0.0.1:${FAKE_PY_PORT}/moto-api/" || fail "moto does not answer on 127.0.0.1:${FAKE_PY_PORT}"
fi
# boto3 on this host: each service at the fake that answers it (the emulator's
# container publishes emuproxy on 127.0.0.1:${EMU_PY_PORT}; the moto
# port-forward and a live run's forwarder are on 127.0.0.1:${FAKE_PY_PORT}).
FAKE_PY_ENDPOINTS="{"
for svc in ${SERVICES} ${EXTRA_FAKE_SERVICES:-}; do
  if [[ "$(backend_of "${svc}")" == moto ]]; then ep="http://127.0.0.1:${FAKE_PY_PORT}"; else ep="http://127.0.0.1:${EMU_PY_PORT}"; fi
  FAKE_PY_ENDPOINTS+="\"${svc}\": \"${ep}\","
done
FAKE_PY_ENDPOINTS="${FAKE_PY_ENDPOINTS%,}}"
export FAKE_PY_ENDPOINTS
