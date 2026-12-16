#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# AWS Emulator in a container, for the kind-based runs (the mutation matrix,
# the live matrix's dry run; docs/aws-emulator.md, "On kind and in Docker").
# Works on macOS and Linux: needs docker, go (for emuproxy) and network for
# the first build.
#
#   hack/aws-emulator/run.sh up NAME [HOST_PORT]   build the image if there
#       is none, start the container on the docker network `kind`, wait until
#       it answers, print "<container ip> <host port>"
#   hack/aws-emulator/run.sh down NAME             remove the container
#
# The image is hack/aws-emulator/Dockerfile: Ubuntu, the release
# hack/aws-emulator.sh pins (AWS_EMULATOR_VERSION overrides it; the package's
# signature is checked at build) and emuproxy. The emulator listens on the
# container's loopback only; emuproxy serves plain HTTP on 4567, re-signing
# each request with the emulator's keys. The container publishes 4567 on the
# host's 127.0.0.1 only, and kind's pods reach it by the container's address
# on the `kind` network.
set -o errexit -o nounset -o pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cmd="${1:?usage: run.sh up NAME [HOST_PORT] | down NAME}"
name="${2:?usage: run.sh up NAME [HOST_PORT] | down NAME}"
# shellcheck disable=SC2016 # a pattern, not an expansion
version="${AWS_EMULATOR_VERSION:-$(sed -n 's/^VERSION="${AWS_EMULATOR_VERSION:-\(.*\)}"$/\1/p' "${ROOT}/hack/aws-emulator.sh")}"
[[ -n "${version}" ]] || { echo "aws-emulator/run.sh: no version in hack/aws-emulator.sh" >&2; exit 1; }

case "${cmd}" in
  down)
    docker rm -f "${name}" >/dev/null 2>&1 || true
    exit 0
    ;;
  up) ;;
  *) echo "aws-emulator/run.sh: up or down, not ${cmd}" >&2; exit 2 ;;
esac

port="${3:-15002}"
arch="$(go env GOARCH)"
image="ack-extensions-aws-emulator:${version}-${arch}"
if ! docker image inspect "${image}" >/dev/null 2>&1; then
  ctx="$(mktemp -d)"
  trap 'rm -rf "${ctx}"' EXIT
  (cd "${ROOT}" && CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" GOTOOLCHAIN=local go build -o "${ctx}/emuproxy" ./hack/emuproxy)
  cp "${ROOT}/hack/aws-emulator.sh" "${ROOT}/hack/aws-emulator/entrypoint.sh" "${ctx}/"
  cp "${ROOT}/hack/aws-emulator/Dockerfile" "${ctx}/Dockerfile"
  docker build -q --platform "linux/${arch}" --build-arg "AWS_EMULATOR_VERSION=${version}" -t "${image}" "${ctx}" >/dev/null
fi
docker network inspect kind >/dev/null 2>&1 || docker network create kind >/dev/null
docker rm -f "${name}" >/dev/null 2>&1 || true
docker run -d --name "${name}" --network kind --memory 2g --memory-swap 2g \
  -p "127.0.0.1:${port}:4567" "${image}" >/dev/null
for _ in $(seq 1 120); do
  if curl -s -o /dev/null "http://127.0.0.1:${port}/"; then
    ip="$(docker inspect -f '{{ .NetworkSettings.Networks.kind.IPAddress }}' "${name}")"
    echo "${ip} ${port}"
    exit 0
  fi
  [[ "$(docker inspect -f '{{.State.Running}}' "${name}")" == true ]] || break
  sleep 1
done
docker logs "${name}" >&2 || true
docker rm -f "${name}" >/dev/null 2>&1 || true
echo "aws-emulator/run.sh: the emulator did not answer" >&2
exit 1
