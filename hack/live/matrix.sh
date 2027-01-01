#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# The mutation matrix (tests/immutable/matrix.sh) on real AWS, with the
# install's create-only admission policies (docs/live-runs.md, BND-512).
# A person starts a real run, on a VM (docs/live-runs.md); nothing in task
# check does.
#
#   hack/live/matrix.sh run       sweep leftovers, then run the matrix
#   hack/live/matrix.sh sweep     delete everything under the live marks and
#                                 fail unless nothing is left
#   hack/live/matrix.sh dry-run   run and sweep against a fake in place of AWS:
#                                 the same names, forwarder and cleanup. FAKE_AWS
#                                 is aws-emulator (the default; AWS Emulator in a
#                                 container, hack/aws-emulator/run.sh) or moto
#   hack/live/matrix.sh redact    take the account ID out of the output (run
#                                 and sweep do it; this is for a killed step)
#
# A real run needs an offload VM of the live-test identity (`offload run
# --identity live`; no GitHub workflow runs it, HFL-1961),
# ACK_EXT_LIVE=create-real-aws-resources, AWS_LIVE_ROLE_ARN and
# AWS_LIVE_BOUNDARY_ARN. Follow `run` with `sweep`, whatever it returned. ACK's controllers on kind keep fake keys: they send
# to hack/live/forward, which alone holds the run's credentials. ONLY=<text>
# runs the matching cases. Linux only (kind's pods reach the forwarder on the
# docker network's gateway).
#
# Output, with the account ID taken out: offload-artifacts/live-matrix/.
set -o errexit -o nounset -o pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT}"
export GOTOOLCHAIN=local

what="${1:?usage: hack/live/matrix.sh run|sweep|dry-run|redact}"
case "${what}" in run | sweep | dry-run | redact) ;; *) echo "live: run, sweep, dry-run or redact, not '${what}'" >&2; exit 2 ;; esac
dry=0
[[ "${what}" != dry-run ]] || dry=1

export LIVE_REGION=us-east-2
out="${ROOT}/offload-artifacts/live-matrix"
mkdir -p "${out}"
tmp="$(mktemp -d)"
forward_pid="" moto_pid="" emu_name=""
account=""
live_started=0

# The artifact of a public repository: no account ID, no access key ID.
redact() {
  [[ -n "${account}" ]] || return 0
  find "${out}" -type f -exec perl -pi -e "s/${account}/ACCOUNT/g; s/(AKIA|ASIA)[0-9A-Z]{16}/ACCESSKEY/g" {} +
}
cleanup() {
  # A real run that got past its first sweep sweeps again however it ends,
  # while it still holds its credentials.
  if [[ "${live_started}" == 1 ]]; then
    kind delete cluster --name ack-matrix >/dev/null 2>&1 || true
    timeout 55m go run -tags live ./hack/live/sweep --suite matrix 2>&1 | tee "${out}/sweep.log" \
      || echo "live: the sweep failed: run hack/live/matrix.sh sweep" >&2
  fi
  [[ -z "${forward_pid}" ]] || kill "${forward_pid}" 2>/dev/null || true
  [[ -z "${forward_pid}" ]] || wait "${forward_pid}" 2>/dev/null || true
  [[ -z "${moto_pid}" ]] || kill "${moto_pid}" 2>/dev/null || true
  [[ -z "${emu_name}" ]] || hack/aws-emulator/run.sh down "${emu_name}" || true
  if declare -f live_creds_stop >/dev/null; then live_creds_stop; fi
  [[ "${dry}" == 1 ]] || redact
  rm -rf "${tmp}"
}
trap cleanup EXIT

if [[ "${what}" == redact ]]; then
  [[ "${AWS_LIVE_ROLE_ARN:-}" =~ ^arn:aws:iam::([0-9]{12}):role/ ]] || { echo "live: AWS_LIVE_ROLE_ARN is not a role ARN" >&2; exit 2; }
  account="${BASH_REMATCH[1]}"
  exit 0 # cleanup redacts
fi
# A run that was killed leaves its cluster and forwarder up, and ACK's
# controllers would go on making what the sweep deletes.
if [[ "${what}" == sweep ]]; then
  kind delete cluster --name ack-matrix >/dev/null 2>&1 || true
  pkill -f 'forward --listen' || true
fi

fake_flag=() upstream=()
if [[ "${dry}" == 1 ]]; then
  [[ -z "${ACK_EXT_LIVE:-}" ]] || { echo "live: a dry run takes no ACK_EXT_LIVE" >&2; exit 2; }
  hack/moto.sh # boto3 for the boundary policy, whichever fake answers
  fake="${FAKE_AWS:-aws-emulator}"
  case "${fake}" in
    moto)
      env -i PATH="${PATH}" HOME="${tmp}" HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9 NO_PROXY=127.0.0.1,localhost \
        .cache/moto-venv/bin/moto_server -H 127.0.0.1 -p 15002 >"${out}/moto.log" 2>&1 &
      moto_pid=$!
      fake_account=123456789012
      ;;
    aws-emulator)
      emu_name=ack-live-dry-emulator
      hack/aws-emulator/run.sh up "${emu_name}" 15002 >"${out}/emulator-up.log"
      fake_account=000000000000
      ;;
    *) echo "live: FAKE_AWS=${fake}: aws-emulator or moto" >&2; exit 2 ;;
  esac
  moto=http://127.0.0.1:15002 # the fake, whichever it is
  fake_flag=(--fake "${moto}")
  upstream=(--upstream "${moto}" --fake-account "${fake_account}")
  boundary="arn:aws:iam::${fake_account}:policy/hfl-ack-live-boundary"
else
  [[ "${ACK_EXT_LIVE:-}" == create-real-aws-resources ]] \
    || { echo "live: a live run creates real AWS resources; set ACK_EXT_LIVE=create-real-aws-resources to mean it" >&2; exit 2; }
  : "${AWS_LIVE_ROLE_ARN:?}" "${AWS_LIVE_BOUNDARY_ARN:?}"
  # The caller names the sandbox account; the role and
  # the boundary must be tf-infra's, in that one account.
  [[ "${AWS_LIVE_ROLE_ARN}" =~ ^arn:aws:iam::([0-9]{12}):role/hfl-ack-live-tests$ ]] \
    || { echo "live: AWS_LIVE_ROLE_ARN is not the hfl-ack-live-tests role" >&2; exit 2; }
  account="${BASH_REMATCH[1]}"
  [[ "${AWS_LIVE_BOUNDARY_ARN}" == "arn:aws:iam::${account}:policy/hfl-ack-live-boundary" ]] \
    || { echo "live: AWS_LIVE_BOUNDARY_ARN is not the role's account's hfl-ack-live-boundary" >&2; exit 2; }
  export LIVE_ACCOUNT_ID="${account}" AWS_SANDBOX_ACCOUNT_ID="${account}"
  boundary="${AWS_LIVE_BOUNDARY_ARN}"
  # shellcheck source=hack/live/credentials.sh
  source hack/live/credentials.sh
  live_creds_start "${AWS_LIVE_ROLE_ARN}" "${tmp}"
fi

sweep() { go run -tags live ./hack/live/sweep --suite matrix ${fake_flag[@]+"${fake_flag[@]}"}; }

if [[ "${what}" == sweep ]]; then
  sweep 2>&1 | tee -a "${out}/sweep.log"
  exit
fi

CLUSTER=ack-matrix
export CLUSTER
run_id="ackx-$(date -u +%m%d%H%M)-$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')"
export LIVE_RUN_ID="${run_id}"
echo "== live matrix ${run_id}: sweeping what an earlier run left"
sweep 2>&1 | tee "${out}/presweep.log"
[[ "${dry}" == 1 ]] || live_started=1

# kind uses a docker network named kind; its gateway is this host.
docker network inspect kind >/dev/null 2>&1 || docker network create kind >/dev/null
gateway="$(docker network inspect kind -f '{{range .IPAM.Config}}{{println .Gateway}}{{end}}' | grep -E '^[0-9]+(\.[0-9]+){3}$' | head -n 1)"
[[ -n "${gateway}" ]] || { echo "live: the kind docker network has no IPv4 gateway" >&2; exit 1; }

go build -tags live -o "${tmp}/forward" ./hack/live/forward
"${tmp}/forward" --listen "127.0.0.1:15000,${gateway}:15001" ${upstream[@]+"${upstream[@]}"} \
  >"${out}/forward.log" 2>&1 &
forward_pid=$!
for _ in $(seq 60); do
  (exec 3<>/dev/tcp/127.0.0.1/15000) 2>/dev/null && break
  kill -0 "${forward_pid}" 2>/dev/null || { cat "${out}/forward.log" >&2; exit 1; }
  sleep 1
done

settle=420 wait=1800 budget=3900 target=aws
if [[ "${dry}" == 1 ]]; then
  settle="${SETTLE:-60}" wait=420 target="${fake}"
  # The fake holds no boundary policy until one is made.
  env -i PATH="${PATH}" HOME="${tmp}" AWS_ACCESS_KEY_ID=testing AWS_SECRET_ACCESS_KEY=testing AWS_DEFAULT_REGION=us-east-2 \
    AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true AWS_ENDPOINT_URL="${moto}" \
    HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9 NO_PROXY=127.0.0.1,localhost \
    .cache/moto-venv/bin/python -I -c 'import boto3, json
boto3.client("iam").create_policy(PolicyName="hfl-ack-live-boundary", PolicyDocument=json.dumps(
    {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": "ec2:Describe*", "Resource": "*"}]}))'
fi

mkdir -p "${out}/controllers"
tags="[\"services.k8s.aws/controller-version=%CONTROLLER_SERVICE%-%CONTROLLER_VERSION%\",\"services.k8s.aws/namespace=%K8S_NAMESPACE%\",\"hfl.dev/live=ack-extensions\",\"hfl.dev/live-run=${run_id}\"]"
status=0
# Nothing below needs the run's credentials, so none of it gets them.
env -u AWS_ROLE_ARN -u AWS_WEB_IDENTITY_TOKEN_FILE -u AWS_LIVE_ROLE_ARN \
  POLICY=1 REGION="${LIVE_REGION}" EXTERNAL_AWS="${gateway}:15001" FAKE_PY_PORT=15000 \
  LOG_LEVEL=info LOGS_DIR="${out}/controllers" RESOURCE_TAGS_JSON="${tags}" SETTLE="${settle}" OUT="${out}/matrix.md" \
  MATRIX_LIVE=1 MATRIX_TARGET="${target}" MATRIX_PREFIX=hfl-live-ack- MATRIX_RUN="${run_id}" MATRIX_DOMAIN="${run_id}.hfl-live.test" \
  MATRIX_BOUNDARY="${boundary}" MATRIX_WAIT="${wait}" MATRIX_BUDGET="${budget}" \
  timeout 100m tests/immutable/matrix.sh 2>&1 | tee "${out}/matrix.log" || status=$?

kill "${forward_pid}" && wait "${forward_pid}" || true
forward_pid=""
{
  echo "Run \`${run_id}\`, commit \`$(git rev-parse --short HEAD)\`, $(date -u +%Y-%m-%dT%H:%M:%SZ), $([[ "${dry}" == 1 ]] && echo "dry run against ${fake}" || echo "real AWS, ${LIVE_REGION}"), cases \`${ONLY:-all}\`, exit ${status}."
  echo
  cat "${out}/matrix.md" 2>/dev/null || echo "No table: the matrix stopped before writing one (matrix.log)."
} >"${out}/summary.md"

if [[ "${dry}" == 1 ]]; then
  echo "== dry run: sweeping"
  sweep 2>&1 | tee "${out}/sweep.log"
fi
exit "${status}"
