#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

scratch=$(mktemp -d)
worktree="$scratch/revision"
cleanup() {
  if [[ -e "$worktree/.git" ]]; then
    git worktree remove --force "$worktree"
  fi
  rm -rf "$scratch"
}
trap cleanup EXIT

# Run exactly the generator and pinned inputs at each snapshot. This workflow
# has read-only permissions, no persisted token and no shared Actions cache.
mkdir -p "$scratch/cache" "$RUNNER_TEMP/coverage-data"
# Compare with where the head left the base branch. Its tip may hold changes the
# pull request does not have, which would show as removed coverage.
merge_base=$(git merge-base "$BASE_SHA" "$HEAD_SHA")
for side in base head; do
  sha=$merge_base
  if [[ "$side" == head ]]; then
    sha=$HEAD_SHA
  fi
  git worktree add --detach "$worktree" "$sha"
  mkdir -p "$worktree/.cache"
  ln -s "$scratch/cache" "$worktree/.cache/coverage"
  (cd "$worktree" && GOTOOLCHAIN=auto hack/coverage/run.sh)
  cp "$worktree/docs/coverage/services.csv" "$RUNNER_TEMP/coverage-data/$side-services.csv"
  cp "$worktree/docs/coverage/resources.csv" "$RUNNER_TEMP/coverage-data/$side-resources.csv"
  git worktree remove --force "$worktree"
done

jq --arg base "$merge_base" '{pr: .number, base: $base, base_ref: .pull_request.base.ref, head: .pull_request.head.sha}' \
  "$GITHUB_EVENT_PATH" > "$RUNNER_TEMP/coverage-data/event.json"
