#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT

export CGO_ENABLED=0 GOOS=linux
GOARCH="$(docker info --format '{{.Architecture}}' | sed 's/^aarch64$/arm64/; s/^x86_64$/amd64/')"
export GOARCH

manager=./services/ec2/cmd/controller
version=github.com/highfivelabs/ack-extensions/services/ec2/pkg/version.GitVersion

# Overlay the handwritten hook for the fault build without modifying the checkout.
# Preserve creation and response/status handling; remove only the tag write.
hook="$PWD/services/ec2/pkg/resource/volume/hooks.go"
python3 - "$hook" "${work}" <<'PY'
import json
import sys
from pathlib import Path

original, work = map(Path, sys.argv[1:])
code = original.read_text()
start = code.index('\t\tif err := tags.Sync(', code.index('if delta.DifferentAt("Spec.Tags")'))
end = code.index('\n\t}', start)
replacement = work / "hooks.go"
code = code[:start] + '\t\trlog.Info("canary spike: deliberately skipped Volume tag write")' + code[end:]
replacement.write_text(code.replace(
    '\n\t"github.com/highfivelabs/ack-extensions/services/ec2/pkg/tags"\n', ''
))
(work / "overlay.json").write_text(json.dumps({"Replace": {str(original): str(replacement)}}))
PY

image() {
  tar -C "${work}" -cf "${work}/program.tar" program
  docker import --platform "linux/${GOARCH}" --change 'USER 65532:65532' \
    --change 'ENTRYPOINT ["/program"]' "${work}/program.tar" "ack-canary-local:$1"
}

go build -trimpath -ldflags "-s -w -X ${version}=spike-stable" -o "${work}/program" "${manager}"
image stable
go build -trimpath -ldflags "-s -w -X ${version}=spike-broken" -overlay "${work}/overlay.json" -o "${work}/program" "${manager}"
image broken
go build -trimpath -ldflags "-s -w -X ${version}=spike-healthy" -o "${work}/program" "${manager}"
image healthy
go build -trimpath -ldflags '-s -w' -o "${work}/program" ./hack/canary
image checker
