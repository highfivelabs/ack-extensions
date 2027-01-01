#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# The mutation matrix (BND-502, docs/mutation-matrix.md): for each kind, one
# in-place change, one create-only change and, where the kind has a name, a
# name change, on kind against the fake AWS (FAKE_AWS=auto, aws-emulator or moto, as
# tests/immutable/run.sh). Each case records
# admission, conditions, the value the cloud holds, and the same after the
# change is reverted. Nothing reaches real AWS.
#
#   tests/immutable/matrix.sh            released CRDs
#   PATCHED=1 tests/immutable/matrix.sh  with patches/<service>-controller/
#   POLICY=1 tests/immutable/matrix.sh   released ACK plus the install's
#                                        config/admission/create-only.yaml; fails
#                                        unless every change the patches closed
#                                        is refused at admission
#
# The live run (hack/live/matrix.sh) points this at a forwarder outside the
# cluster (EXTERNAL_AWS, FAKE_PY_PORT and REGION, cluster.sh) and names what
# the cases make through MATRIX_* (matrix.py).
#
# Needs what tests/immutable/run.sh needs. KEEP=1 leaves the cluster up,
# ONLY=<text>[,<text>] runs matching cases, OUT=<file> also writes the table.
set -o errexit -o nounset -o pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SERVICES="ec2 iam kms rds s3 route53 eks"
CLUSTER="${CLUSTER:-ack-matrix}"
# shellcheck source=tests/immutable/cluster.sh
source "${ROOT}/tests/immutable/cluster.sh"

if [[ "${POLICY:-0}" == 1 ]]; then
  echo "== the install's create-only admission policies"
  kubectl apply --server-side -f config/admission/create-only.yaml >/dev/null
  sleep 15 # the API server takes a moment to enforce a new policy
fi
# MATRIX_TARGET names the fake in the table; MATRIX_MOTO_SERVICES, the services
# it is moto for (matrix.py's moto-only notes).
export MATRIX_TARGET="${MATRIX_TARGET:-${FAKE_AWS_CHOICE}}"
MATRIX_MOTO_SERVICES=""
# A dry run's one fake is the forwarder (EXTERNAL_AWS): moto only when that is.
if [[ -z "${EXTERNAL_AWS}" ]]; then
  for svc in ${SERVICES}; do [[ "$(backend_of "${svc}")" != moto ]] || MATRIX_MOTO_SERVICES+="${svc} "; done
elif [[ "${MATRIX_TARGET}" == moto ]]; then
  MATRIX_MOTO_SERVICES="${SERVICES}"
fi
export MATRIX_MOTO_SERVICES
FAKE_PY_ENV=()
for v in $(compgen -e MATRIX_ || true); do FAKE_PY_ENV+=("${v}=${!v}"); done
POLICY="${POLICY:-0}" fake_py "${ROOT}/tests/immutable/matrix.py" "${KUBECONFIG}" "${OUT:-${work}/matrix.md}" "${ONLY:-}" "${SETTLE:-90}" "${POLICY:-0}"
