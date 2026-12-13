#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# The Cloud Control column of the mutation matrix (docs/mutation-matrix.md):
# in a throwaway copy of the repository, serve the EC2 types that ACK's
# ec2-controller covers as Cloud Control kinds too, and run
# TestMutationMatrix (envtest, the manager's real binary, the fake Cloud
# Control). Nothing reaches real AWS and the repository is not changed.
set -o errexit -o nounset -o pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
copy="$(mktemp -d)"
trap 'rm -rf "${copy}"' EXIT
mkdir -p "${ROOT}/.cache/out"
git -C "${ROOT}" ls-files -z | (cd "${ROOT}" && xargs -0 tar -cf -) | tar -xf - -C "${copy}"
mkdir -p "${copy}/.cache" "${copy}/bin"
[[ ! -d "${ROOT}/.cache/moto-venv" ]] || ln -s "${ROOT}/.cache/moto-venv" "${copy}/.cache/moto-venv"
cd "${copy}"
git init -q

# Served on the schema fake: moto has no backend of ours for them.
entries=""
for t in VPC Subnet SecurityGroup RouteTable NatGateway; do
  entries+="  - typeName: AWS::EC2::${t}\n    unproven: \"mutation matrix only\"\n"
done
awk -v add="${entries}" '{print} /^types:$/ {printf "%s", add}' cloudcontrol/types.yaml >types.tmp
mv types.tmp cloudcontrol/types.yaml

task cloudcontrol:generate >/dev/null
hack/moto.sh >/dev/null
# envtest's assets, installed by the repository's own pinned setup-envtest.
task go:install-tool NAME=setup-envtest PKG="$(sed -n 's/^  SETUP_ENVTEST: //p' Taskfile.yml)" >/dev/null
KUBEBUILDER_ASSETS="$(bin/setup-envtest use -p path "$(sed -n 's/^  ENVTEST_K8S_VERSION: //p' Taskfile.yml)")"
export KUBEBUILDER_ASSETS
MATRIX_OUT="${ROOT}/.cache/out/matrix-cloudcontrol.md" GOTOOLCHAIN=local \
  go test -count=1 -tags matrix -run '^TestMutationMatrix$' -timeout 20m ./cloudcontrol/test/e2e
cat "${ROOT}/.cache/out/matrix-cloudcontrol.md"
