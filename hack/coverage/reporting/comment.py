# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Publish one coverage comment from a read-only pull_request run."""

import io
import json
import os
from pathlib import Path
import re
import subprocess
import zipfile

from coverage_data import SHA, counts, kinds, report

MARKER = re.compile(r"^<!-- coverage-delta run=(\d+) attempt=(\d+) -->\n")
ARTIFACT_LIMIT = 4 * 1024 * 1024
FILES = {"event.json", "base-services.csv", "head-services.csv", "base-resources.csv", "head-resources.csv"}


def api(path, *args, body=None):
    command = ["gh", "api", path, *args]
    if body is not None:
        command += ["--input", "-"]
    return subprocess.check_output(command, input=json.dumps(body).encode() if body is not None else None)


def artifact_data(blob):
    with zipfile.ZipFile(io.BytesIO(blob)) as archive:
        entries = archive.infolist()
        if len(entries) != len(FILES) or {entry.filename for entry in entries} != FILES:
            raise ValueError("unexpected coverage artifact contents")
        if sum(entry.file_size for entry in entries) > ARTIFACT_LIMIT:
            raise ValueError("coverage artifact is too large")
        # Read these files in memory. Never extract a path from the artifact.
        return {entry.filename: archive.read(entry).decode() for entry in entries}


def matches_pr(repo_id, run, metadata, pr):
    source = run.get("head_repository") or {}
    head_repo = pr["head"].get("repo") or {}
    associated = {item["number"] for item in run["pull_requests"]}
    return (
        pr["state"] == "open"
        and pr["base"]["repo"]["id"] == repo_id
        and pr["number"] == metadata["pr"]
        and (not associated or pr["number"] in associated)
        and source.get("id") == head_repo.get("id") is not None
        and pr["head"]["ref"] == run["head_branch"]
        and pr["head"]["sha"] == run["head_sha"] == metadata["head"]
    )


def publish(repo, event):
    run = event["workflow_run"]
    if run["event"] != "pull_request" or run["conclusion"] != "success" or run["path"] != ".github/workflows/coverage-measure.yml":
        return
    run_id, attempt = run["id"], run["run_attempt"]
    root = f"repos/{repo}"
    name = f"coverage-data-{attempt}"
    artifacts = json.loads(api(f"{root}/actions/runs/{run_id}/artifacts?name={name}"))["artifacts"]
    if len(artifacts) != 1 or artifacts[0]["expired"] or artifacts[0]["size_in_bytes"] > ARTIFACT_LIMIT:
        raise ValueError("expected one bounded, unexpired coverage artifact")
    data = artifact_data(api(f"{root}/actions/artifacts/{artifacts[0]['id']}/zip"))
    metadata = json.loads(data["event.json"])
    number = metadata["pr"]
    if type(number) is not int or not 0 < number < 2**31 or not all(
        isinstance(metadata[key], str) and SHA.fullmatch(metadata[key]) for key in ("base", "head")
    ):
        raise ValueError("invalid coverage metadata")
    pr = json.loads(api(f"{root}/pulls/{number}"))
    if not matches_pr(event["repository"]["id"], run, metadata, pr):
        print("Coverage source no longer matches this open pull request.")
        return

    run_url = f"https://github.com/{repo}/actions/runs/{run_id}"
    body = f"<!-- coverage-delta run={run_id} attempt={attempt} -->\n" + report(
        counts(data["base-services.csv"], "service"), counts(data["head-services.csv"], "service"),
        kinds(data["base-resources.csv"]), kinds(data["head-resources.csv"]),
        metadata["base"], metadata["head"], run_url,
    )
    pages = json.loads(api(f"{root}/issues/{number}/comments?per_page=100", "--paginate", "--slurp"))
    for comment in (item for page in pages for item in page):
        match = MARKER.match(comment["body"] or "")
        if comment["user"]["login"] != "github-actions[bot]" or not match:
            continue
        if tuple(map(int, match.groups())) <= (run_id, attempt) and comment["body"] != body:
            api(f"{root}/issues/comments/{comment['id']}", "--method", "PATCH", body={"body": body})
        return
    api(f"{root}/issues/{number}/comments", "--method", "POST", body={"body": body})


if __name__ == "__main__":
    publish(os.environ["GITHUB_REPOSITORY"], json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text()))
