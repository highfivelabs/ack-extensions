# Cloud Control schema drift

The Cloud Control generator writes [cloudcontrol/zz_generated.provenance.json](../../cloudcontrol/zz_generated.provenance.json) alongside its other generated outputs. It records each generated Kubernetes group and kind, its CloudFormation type, and the SHA-256 of the exact JSON entry used to generate it. The pinned archive contains normalized schema facts with descriptive prose stripped. The versioned manifest identifies the public AWS source archive. Its baseline is the [pinned archive](inputs/CloudformationSchema.zip) in the same checkout.

From the repository root, download the current archive for the same region and write the per-kind report under `docs/coverage/`:

```sh
(
  set -eu
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  curl --fail --silent --show-error --location \
    https://schema.cloudformation.us-east-1.amazonaws.com/CloudformationSchema.zip \
    --output "$work/head.zip"
  go run ./hack/cloudcontrol-gen --schema-head "$work/head.zip" > "$work/report.md"
  mv "$work/report.md" docs/coverage/cloudcontrol-schema-drift.md
)
```

The report starts with the number of kinds whose source entry changed. It lists each affected kind, the source type, and added, removed or changed JSON Pointer paths. This includes paths in shared definitions and behavior keys such as `createOnlyProperties`. A missing type gets its own finding. The report applies the same facts-only filter to the current archive, so archive repacking, JSON formatting and changes confined to stripped prose leave the report unchanged. Use the complete regional archive so a missing entry means the type was removed from that archive.

The command exits successfully when the comparison completes, including when it finds drift. It exits with an error for an unreadable archive, a changed entry that cannot be parsed, or a baseline entry that disagrees with its recorded digest. If the pinned archive moves, regenerate the kinds and commit the new manifest with them. To compare a kind before that move, run the report from the checkout that still has its original baseline.

This report covers kinds generated for Cloud Control, including opt-in replacements for ACK kinds. The ACK-native generators use Smithy inputs and have separate provenance work. The report is generated on demand from the supplied archive, so its output is a local artifact.
