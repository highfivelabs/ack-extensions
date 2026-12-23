# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Commit the main branch's coverage history to a dedicated reporting branch."""

import argparse
import csv
from datetime import datetime, timezone
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile

from coverage_data import COLUMNS, SHA, ZERO, counts, total

CSV_PATH = "docs/coverage/history.csv"
SVG_PATH = "docs/coverage/history.svg"
BRANCH = "refs/heads/coverage-history"
ROWS_LIMIT = 4 * 1024 * 1024
CATEGORIES = ("platform-foundation", "security-adjacent", "application", "other")
# The published file outlives any one generator version, so its columns are
# listed here instead of following coverage_data.COLUMNS. Changing them needs a
# migration of the coverage-history branch.
METRICS = (
    "resources_total",
    "resources_official",
    "resources_ours_beyond",
    "attributes_distinct_total",
    "attributes_distinct_official",
    "attributes_distinct_ours_beyond",
)
HEADER = ("date", "commit", "pr", *(
    f"{category}_{metric}"
    for category in ("all", *CATEGORIES)
    for metric in METRICS
))


def history_row(date, commit, pr, categories):
    def metrics(values):
        named = dict(zip(COLUMNS, values, strict=True))
        return [named[metric] for metric in METRICS]

    return (date, commit, pr, *metrics(total(categories)), *(
        value for category in CATEGORIES for value in metrics(categories.get(category, ZERO))
    ))


def parse_rows(content):
    reader = csv.reader(io.StringIO(content))
    if tuple(next(reader, ())) != HEADER:
        raise ValueError("unexpected history header")
    rows = list(reader)
    if len({row[1] for row in rows}) != len(rows):
        raise ValueError("history needs one row per commit")
    for row in rows:
        if len(row) != len(HEADER) or not SHA.fullmatch(row[1]) or (row[2] and not row[2].isdigit()):
            raise ValueError("invalid history row")
        if datetime.fromisoformat(row[0]).utcoffset() != timezone.utc.utcoffset(None):
            raise ValueError("history dates must be UTC")
        if any(not value.isdigit() or int(value) > 100_000_000 for value in row[3:]):
            raise ValueError("invalid history count")
    return rows


def read_history(content):
    rows = parse_rows(content)
    if not rows:
        raise ValueError("history needs a seed")
    return rows


def write_history(rows):
    output = io.StringIO()
    writer = csv.writer(output, lineterminator="\n")
    writer.writerow(HEADER)
    writer.writerows(rows)
    return output.getvalue()


def chart(rows):
    parts = [
        '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 760 344" role="img" aria-labelledby="title desc">',
        '<title id="title">ACK coverage over time</title>',
        '<desc id="desc">Coverage as a percentage of the API at each main revision, for resources and distinct writable attributes.</desc>',
        '<rect width="760" height="344" rx="8" fill="#fff"/>',
        '<g font-family="system-ui, sans-serif" font-size="13" fill="#182230">',
        '<text x="24" y="27" font-size="17" font-weight="bold">Coverage over time</text>',
        '<text x="24" y="51" fill="#254fb0">Official ACK</text>',
        '<text x="132" y="51" fill="#087763">Official plus extensions</text>',
    ]
    for offset, title, start in ((0, "Resources", 3), (122, "Distinct writable attributes", 6)):
        top = 80 + offset
        parts.append(f'<text x="66" y="{top - 9}" font-weight="bold">{title}</text>')
        first = int(rows[0][start + 1]) + int(rows[0][start + 2])
        latest = int(rows[-1][start + 1]) + int(rows[-1][start + 2])
        parts.append(f'<text x="736" y="{top - 9}" text-anchor="end">'
                     f'{latest:,} covered ({latest - first:+,} since first revision)</text>')
        for percent in (0, 25, 50, 75, 100):
            y = top + 80 - percent * 0.8
            parts.append(f'<text x="56" y="{y + 4:g}" text-anchor="end">{percent}%</text>')
            parts.append(f'<path d="M66 {y:g}H736" stroke="#d7dce3"/>')
        for combined, color in ((False, "#254fb0"), (True, "#087763")):
            points = []
            for i, row in enumerate(rows):
                denom, official, extra = map(int, row[start:start + 3])
                if denom:
                    covered = official + (extra if combined else 0)
                    x = 66 + 670 * i / max(1, len(rows) - 1)
                    y = top + 80 - 80 * covered / denom
                    points.append((x, y))
            if points:
                path = " ".join(f"{x:.2f},{y:.2f}" for x, y in points)
                parts.append(f'<polyline points="{path}" fill="none" stroke="{color}" stroke-width="2"/>')
                x, y = points[-1]
                parts.append(f'<circle cx="{x:.2f}" cy="{y:.2f}" r="3" fill="{color}"/>')
    first = datetime.fromisoformat(rows[0][0]).date().isoformat()
    last = datetime.fromisoformat(rows[-1][0]).date().isoformat()
    parts.append(f'<text x="66" y="308">{first}</text>')
    if first != last:
        parts.append(f'<text x="736" y="308" text-anchor="end">{last}</text>')
    parts.append('<text x="400" y="329" text-anchor="middle">Main revisions in merge order</text>')
    return "\n".join([*parts, "</g></svg>", ""])


def git(*args, data=None, env=None, cwd=None):
    return subprocess.check_output(["git", *args], input=data, env=env, cwd=cwd, text=True).rstrip("\n")


def pr_at(repo, commit):
    response = subprocess.check_output(["gh", "api", f"repos/{repo}/commits/{commit}/pulls"])
    for pr in json.loads(response):
        if pr["merged_at"] and pr["base"]["ref"] == "main" and pr["merge_commit_sha"] == commit:
            return pr["number"], pr["merged_at"]
    date = datetime.fromisoformat(git("show", "-s", "--format=%cI", commit))
    return "", date.astimezone(timezone.utc).isoformat(timespec="seconds")


def pending_commits(chain, anchor):
    if anchor not in chain:
        raise ValueError(f"last recorded revision {anchor} is missing from main's first-parent history")
    return list(reversed(chain[:chain.index(anchor)]))


class MeasureError(Exception):
    """One revision's generator failed, or wrote output that cannot be read."""


def measure(commit, scratch):
    worktree = scratch / "revision"
    git("worktree", "add", "--detach", str(worktree), commit)
    try:
        (worktree / ".cache").mkdir(exist_ok=True)
        (worktree / ".cache/coverage").symlink_to(scratch / "cache", target_is_directory=True)
        env = {**os.environ, "GOTOOLCHAIN": "auto"}
        env.pop("GH_TOKEN", None)
        try:
            subprocess.run(["hack/coverage/run.sh"], check=True, cwd=worktree, env=env)
            return counts((worktree / "docs/coverage/categories.csv").read_text(), "category")
        except (subprocess.CalledProcessError, OSError, ValueError, KeyError, TypeError, csv.Error) as error:
            raise MeasureError(error) from error
    finally:
        git("worktree", "remove", "--force", str(worktree))


def commit_snapshot(rows, parent, scratch):
    # Build a tree containing just the two public reports. No existing
    # reporting-branch file is checked out or executed by the publisher.
    env = {
        **os.environ,
        "GIT_INDEX_FILE": str(scratch / "index"),
        "GIT_AUTHOR_NAME": "github-actions[bot]",
        "GIT_AUTHOR_EMAIL": "41898282+github-actions[bot]@users.noreply.github.com",
        "GIT_COMMITTER_NAME": "github-actions[bot]",
        "GIT_COMMITTER_EMAIL": "41898282+github-actions[bot]@users.noreply.github.com",
    }
    for path, content in ((CSV_PATH, write_history(rows)), (SVG_PATH, chart(rows))):
        blob = git("hash-object", "-w", "--stdin", data=content)
        git("update-index", "--add", "--cacheinfo", f"100644,{blob},{path}", env=env)
    tree = git("write-tree", env=env)
    commit = git("commit-tree", tree, *(("-p", parent) if parent else ()),
                 data="Record ACK coverage on main\n\n"
                 "Signed-off-by: github-actions[bot] <41898282+github-actions[bot]@users.noreply.github.com>\n",
                 env=env)
    git("-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential",
        "push", "origin", f"{commit}:{BRANCH}")
    return commit


def branch_history():
    """The reporting branch's head and rows, and main's first-parent chain."""
    remote = git("ls-remote", "origin", BRANCH)
    parent = ""
    if remote:
        git("fetch", "--no-tags", "origin", BRANCH)
        parent = git("rev-parse", "FETCH_HEAD")
    source = git("show", f"{parent or 'HEAD'}:{CSV_PATH}")
    return parent, read_history(source), git("rev-list", "--first-parent", "HEAD").splitlines()


def save_rows(path, rows):
    # Replace the file in one step, so a killed run leaves a whole one.
    partial = path.with_name(path.name + ".partial")
    partial.write_text(write_history(rows))
    partial.replace(path)


def measure_pending(repo, output):
    """Measure the revisions the reporting branch lacks. Needs no write access."""
    _, recorded, chain = branch_history()
    commits = pending_commits(chain, recorded[-1][1])
    rows, skipped, failed = [], [], []
    save_rows(output, rows)
    with tempfile.TemporaryDirectory(prefix="coverage-history-") as directory:
        scratch = Path(directory)
        (scratch / "cache").mkdir()
        for commit in commits:
            print(f"Measuring {commit}", flush=True)
            pr, date = pr_at(repo, commit)
            try:
                categories = measure(commit, scratch)
            except MeasureError as error:
                print(f"Could not measure {commit}: {error}", flush=True)
                failed.append(commit)
                continue
            rows.append(history_row(date, commit, pr, categories))
            # Save every revision, so a run that times out keeps its progress.
            save_rows(output, rows)
            # A later revision measured, so the earlier failures were not the
            # run's own trouble. The history moves past them.
            skipped += failed
            failed = []
    problems = []
    if skipped:
        problems.append("Skipped, and will not be retried: " + ", ".join(skipped))
    if failed:
        problems.append("Not measured, to be retried by the next run: " + ", ".join(failed))
    if problems:
        raise SystemExit(". ".join(problems))


def check_new_row(row, chain):
    if row[1] not in chain:
        raise ValueError(f"measured revision {row[1]} is not on main's first-parent history")
    for start in range(3, len(HEADER), 3):
        whole, official, beyond = map(int, row[start:start + 3])
        if official + beyond > whole:
            raise ValueError("coverage exceeds denominator")


def publish(measured):
    """Append measured rows to the reporting branch. Runs no generator."""
    if measured.stat().st_size > ROWS_LIMIT:
        raise ValueError("measured history is too large")
    new = parse_rows(measured.read_text())
    parent, rows, chain = branch_history()
    pending = pending_commits(chain, rows[-1][1])
    on_main = set(chain)
    position = -1
    added = []
    for row in new:
        check_new_row(row, on_main)
        # Another run may have published this revision since it was measured.
        if row[1] not in pending:
            continue
        if pending.index(row[1]) <= position:
            raise ValueError("measured revisions are out of order")
        position = pending.index(row[1])
        added.append(row)
    if not added and parent:
        return
    with tempfile.TemporaryDirectory(prefix="coverage-history-") as directory:
        commit_snapshot([*rows, *added], parent, Path(directory))


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("chart", "measure", "publish"))
    parser.add_argument("rows", nargs="?", type=Path, help="measured rows: written by measure, read by publish")
    arguments = parser.parse_args()
    if arguments.mode != "chart" and arguments.rows is None:
        parser.error(f"{arguments.mode} needs a rows file")
    if arguments.mode == "measure":
        measure_pending(os.environ["GITHUB_REPOSITORY"], arguments.rows)
    elif arguments.mode == "publish":
        publish(arguments.rows)
    else:
        Path(SVG_PATH).write_text(chart(read_history(Path(CSV_PATH).read_text())))
