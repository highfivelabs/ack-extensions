# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
# shellcheck shell=bash
#
# Credential helper for live runs: it keeps a web identity token in a file
# for the AWS SDK to exchange. In GitHub Actions (hack/live/matrix.sh) the
# token is GitHub's OIDC token for sts.amazonaws.com, which expires in
# minutes, so it is fetched again every four.
#
# For the legacy offload-VM harness (task test-live, sourced by
# hack/live/run.sh on an offload VM started with --sa): Google's metadata
# server gives the VM's service account an ID token for LIVE_AUDIENCE
# (defaulting to the earlier role name ack-extensions-live-tests); the AWS
# SDK exchanges it with AssumeRoleWithWebIdentity for LIVE_ROLE_ARN. No
# stored keys. Tokens last an hour; a background loop writes a fresh one
# every 30 minutes, and live_creds_stop ends it.
#
# Current live-test identity (BND-502): the tf-infra role hfl-ack-live-tests
# in hfl-test (us-east-2), assumed from GitHub Actions over OIDC in the
# `live` environment on `main` with a reviewer's approval
# (.github/workflows/live-aws.yml; docs/live-runs.md).
LIVE_AUDIENCE="${LIVE_AUDIENCE:-ack-extensions-live-tests}"
_live_token_pid=""

live_token() {
  if [[ -n "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]]; then
    curl -fsS -H "Authorization: bearer ${ACTIONS_ID_TOKEN_REQUEST_TOKEN}" \
      "${ACTIONS_ID_TOKEN_REQUEST_URL}&audience=sts.amazonaws.com" | jq -jer .value
    return
  fi
  curl -fsS -H 'Metadata-Flavor: Google' \
    "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=${LIVE_AUDIENCE}&format=full"
}

live_creds_start() { # live_creds_start <role ARN> <directory>
  local role="$1" dir="$2"
  [[ "${role}" =~ ^arn:aws:iam::[0-9]{12}:role/ ]] || { echo "live: LIVE_ROLE_ARN '${role}' is not a role ARN" >&2; return 1; }
  # No other credential source may be in the environment.
  unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_PROFILE AWS_ENDPOINT_URL
  export AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null
  local tok="${dir}/google-id-token"
  live_token >"${tok}.new" || { echo "live: no ID token: neither GitHub Actions with id-token: write nor an offload VM run with --sa" >&2; return 1; }
  mv "${tok}.new" "${tok}"
  chmod 600 "${tok}"
  local every=1800
  [[ -z "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]] || every=240
  # Its output goes nowhere: a sleeping child must not hold the step's pipe.
  ( while sleep "${every}"; do live_token >"${tok}.new" && mv "${tok}.new" "${tok}"; done ) >/dev/null 2>&1 &
  _live_token_pid=$!
  export AWS_ROLE_ARN="${role}" AWS_WEB_IDENTITY_TOKEN_FILE="${tok}" AWS_ROLE_SESSION_NAME="ack-extensions-live"
}

live_creds_stop() {
  [[ -n "${_live_token_pid}" ]] && kill "${_live_token_pid}" 2>/dev/null || true
}
