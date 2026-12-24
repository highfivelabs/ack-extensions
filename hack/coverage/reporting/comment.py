# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Publish one coverage comment from a read-only pull_request run."""

import csv
import io
import json
import os
import re
import struct
import subprocess
from urllib.parse import urlencode
import zipfile
import zlib

from coverage_data import SHA, counts, kinds, report

MARKER = re.compile(r"^<!-- coverage-delta run=(\d+) attempt=(\d+) -->\n")
ARTIFACT_LIMIT = 4 * 1024 * 1024
COMPRESSION = {zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED}
FILES = {"event.json", "base-services.csv", "head-services.csv", "base-resources.csv", "head-resources.csv"}


class ArtifactExpired(Exception):
    """GitHub no longer retains the measurement."""


def api(path, *args, body=None):
    command = ["gh", "api", path, *args]
    if body is not None:
        command += ["--input", "-"]
    return subprocess.check_output(command, input=json.dumps(body).encode() if body is not None else None)


def artifact_data(blob):
    try:
        with zipfile.ZipFile(io.BytesIO(blob)) as archive:
            entries = archive.infolist()
            if len(entries) != len(FILES) or {entry.filename for entry in entries} != FILES:
                raise ValueError("unexpected coverage artifact contents")
            # The other decompressors raise their own errors and can expand a
            # few bytes enormously. upload-artifact writes neither.
            if any(entry.compress_type not in COMPRESSION for entry in entries):
                raise ValueError("unsupported coverage artifact compression")
            if sum(entry.file_size for entry in entries) > ARTIFACT_LIMIT:
                raise ValueError("coverage artifact is too large")
            # Read these files in memory. Never extract a path from the artifact.
            # The sizes above are only what the artifact declares, so bound the
            # output of each read too.
            result, remaining = {}, ARTIFACT_LIMIT
            for entry in entries:
                with archive.open(entry) as source:
                    content = source.read(remaining + 1)
                if len(content) > remaining:
                    raise ValueError("coverage artifact is too large")
                remaining -= len(content)
                result[entry.filename] = content.decode()
            return result
    except (RuntimeError, EOFError, OSError, OverflowError, struct.error, zlib.error) as error:
        # Encrypted, unsupported or corrupt entries.
        raise ValueError("unreadable coverage artifact") from error


def event_metadata(content):
    try:
        metadata = json.loads(content)
    except RecursionError as error:
        raise ValueError("invalid coverage metadata") from error
    if (
        not isinstance(metadata, dict)
        or type(metadata.get("pr")) is not int
        or not isinstance(metadata.get("base_ref"), str)
        or not all(
            isinstance(metadata.get(key), str) and SHA.fullmatch(metadata[key]) for key in ("base", "head")
        )
    ):
        raise ValueError("invalid coverage metadata")
    return metadata


def matches_pr(repo_id, run, pr):
    source = run.get("head_repository") or {}
    head_repo = pr["head"].get("repo") or {}
    associated = {item["number"] for item in run["pull_requests"]}
    return (
        pr["state"] == "open"
        and pr["base"]["repo"]["id"] == repo_id
        and (not associated or pr["number"] in associated)
        and source.get("id") == head_repo.get("id") is not None
        and pr["head"]["ref"] == run["head_branch"]
        and pr["head"]["sha"] == run["head_sha"]
    )


def pages(path):
    return [item for page in json.loads(api(path, "--paginate", "--slurp")) for item in page]


def existing_comment(root, number):
    for comment in pages(f"{root}/issues/{number}/comments?per_page=100"):
        match = MARKER.match(comment["body"] or "")
        if comment["user"]["login"] == "github-actions[bot]" and match:
            return comment["id"], tuple(map(int, match.groups()))
    return None, (0, 0)


def measurement(root, run):
    name = f"coverage-data-{run['run_attempt']}"
    run_id = run["id"]
    artifacts = json.loads(api(f"{root}/actions/runs/{run_id}/artifacts?name={name}"))["artifacts"]
    if len(artifacts) != 1 or artifacts[0]["size_in_bytes"] > ARTIFACT_LIMIT:
        raise ValueError("expected one bounded coverage artifact")
    if artifacts[0]["expired"]:
        raise ArtifactExpired
    return artifact_data(api(f"{root}/actions/artifacts/{artifacts[0]['id']}/zip"))


def publish(repo, repo_id, run, candidates, comments):
    root = f"repos/{repo}"
    run_id, attempt = run["id"], run["run_attempt"]
    eligible = {}
    for pr in candidates:
        if matches_pr(repo_id, run, pr):
            number = pr["number"]
            if number not in comments:
                comments[number] = existing_comment(root, number)
            if comments[number][1] < (run_id, attempt):
                eligible[number] = pr
    if not eligible:
        return

    data = measurement(root, run)
    metadata = event_metadata(data["event.json"])
    number = metadata["pr"]
    if (
        number not in eligible
        or metadata["head"] != run["head_sha"]
        or metadata["base_ref"] != eligible[number]["base"]["ref"]
    ):
        return
    pr = json.loads(api(f"{root}/pulls/{number}"))
    if not matches_pr(repo_id, run, pr) or metadata["base_ref"] != pr["base"]["ref"]:
        return

    run_url = f"https://github.com/{repo}/actions/runs/{run_id}"
    body = f"<!-- coverage-delta run={run_id} attempt={attempt} -->\n" + report(
        counts(data["base-services.csv"], "service"), counts(data["head-services.csv"], "service"),
        kinds(data["base-resources.csv"]), kinds(data["head-resources.csv"]),
        metadata["base"], metadata["head"], run_url,
    )
    comment_id = comments[number][0]
    if comment_id:
        api(f"{root}/issues/comments/{comment_id}", "--method", "PATCH", body={"body": body})
    else:
        response = api(f"{root}/issues/{number}/comments", "--method", "POST", body={"body": body})
        comment_id = json.loads(response)["id"]
    comments[number] = (comment_id, (run_id, attempt))


def publish_pending(repo, repo_id):
    root = f"repos/{repo}"
    candidates = pages(f"{root}/pulls?state=open&per_page=100")
    if not candidates:
        return
    # GitHub keeps a run's original creation time when it is rerun. Look up
    # successful attempts by the currently open heads instead of by date.
    by_head = {}
    for pr in candidates:
        by_head.setdefault(pr["head"]["sha"], []).append(pr)
    comments = {}
    failed = []
    for head, prs in by_head.items():
        query = urlencode({"event": "pull_request", "status": "success", "head_sha": head, "per_page": 100})
        try:
            runs = [
                run
                for page in json.loads(api(f"{root}/actions/workflows/coverage-measure.yml/runs?{query}", "--paginate", "--slurp"))
                for run in page["workflow_runs"]
            ]
        except (ValueError, KeyError, TypeError, subprocess.CalledProcessError):
            failed.append(f"lookup for {head[:12]}")
            continue
        for run in sorted(runs, key=lambda item: (item["id"], item["run_attempt"]), reverse=True):
            try:
                publish(repo, repo_id, run, prs, comments)
            except ArtifactExpired:
                print(f"Skipping run {run['id']} attempt {run['run_attempt']}: its artifact expired", flush=True)
            except (ValueError, KeyError, TypeError, csv.Error, zipfile.BadZipFile, subprocess.CalledProcessError):
                failed.append(str(run["id"]))
    if failed:
        raise SystemExit("Unable to publish some coverage runs: " + ", ".join(failed))


if __name__ == "__main__":
    publish_pending(os.environ["GITHUB_REPOSITORY"], int(os.environ["GITHUB_REPOSITORY_ID"]))
