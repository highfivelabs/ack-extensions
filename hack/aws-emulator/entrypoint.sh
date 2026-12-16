#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# The container's entrypoint: the emulator on the container's own loopback
# (telemetry off, the dead proxy of the image's environment: it reaches
# nothing), then emuproxy in front of it on 0.0.0.0:4567, plain HTTP, with
# the emulator's keys and certificate. Nothing but the proxy is published.
set -o errexit -o nounset -o pipefail
aws-emulator --port 4566 --telemetry off --idle-timeout 36000 >/tmp/emulator.log 2>&1 &
emu=$!
line=""
for _ in $(seq 1 120); do
  kill -0 "${emu}" 2>/dev/null || { cat /tmp/emulator.log >&2; exit 1; }
  line="$(grep -m1 'emulator server information' /tmp/emulator.log || true)"
  [[ -n "${line}" ]] && break
  sleep 0.5
done
[[ -n "${line}" ]] || { echo "entrypoint: the emulator wrote no startup line in 60s" >&2; cat /tmp/emulator.log >&2; exit 1; }
field() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p" <<<"${line}" | head -n 1; }
endpoint="$(field endpoint_url)"
ca="$(field ca_file)"
[[ -n "${endpoint}" && -n "${ca}" ]] || { echo "entrypoint: no endpoint_url or ca_file in: ${line}" >&2; exit 1; }
echo "entrypoint: aws-emulator $(aws-emulator -v | awk '/^Version/ {print $2}') at ${endpoint}"
emuproxy -listen 0.0.0.0:4567 -upstream "${endpoint}" -ca "${ca}" \
  -credentials "$(dirname "${ca}")/emulator_credentials" -base emulator.fake-aws.svc &
wait -n
