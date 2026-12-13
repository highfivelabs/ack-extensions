#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# The mutation matrix (BND-502, docs/mutation-matrix.md): for each kind, one
# in-place change, one create-only change and, where the kind has a name, a
# name change, on kind against the fake AWS (moto). Each case records
# admission, conditions, the value the cloud holds, and the same after the
# change is reverted. Nothing reaches real AWS.
#
#   tests/immutable/matrix.sh            released CRDs
#   PATCHED=1 tests/immutable/matrix.sh  with patches/<service>-controller/
#
# Needs what tests/immutable/run.sh needs. KEEP=1 leaves the cluster up,
# ONLY=<substring> runs matching cases, OUT=<file> also writes the table.
set -o errexit -o nounset -o pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SERVICES="ec2 iam kms rds s3 route53 eks"
CLUSTER="${CLUSTER:-ack-matrix}"
# shellcheck source=tests/immutable/cluster.sh
source "${ROOT}/tests/immutable/cluster.sh"

fake_py "${ROOT}/tests/immutable/matrix.py" "${KUBECONFIG}" "${OUT:-${work}/matrix.md}" "${ONLY:-}" "${SETTLE:-90}"
