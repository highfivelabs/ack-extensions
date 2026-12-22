# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0

import io
import json
from pathlib import Path
import unittest
from unittest.mock import patch
from xml.etree import ElementTree
import zipfile

from comment import FILES, artifact_data, matches_pr, publish
from coverage_data import COLUMNS, counts, kinds, report
from history import chart, history_row, pending_commits, read_history, write_history

BASE = "a" * 40
HEAD = "b" * 40
SERVICES = "service," + ",".join(COLUMNS) + "\n"
BEFORE = SERVICES + "rds,10,2,2,100,10,20\n"
AFTER = SERVICES + "rds,11,2,3,105,10,25\n"
RESOURCES = "service,resource,ours_kinds\n"
RUN = {
    "event": "pull_request", "conclusion": "success", "path": ".github/workflows/coverage-measure.yml",
    "head_sha": HEAD, "head_branch": "change", "head_repository": {"id": 20},
    "pull_requests": [], "id": 42, "run_attempt": 1,
}
PR = {
    "number": 7, "state": "open", "base": {"repo": {"id": 10}},
    "head": {"sha": HEAD, "ref": "change", "repo": {"id": 20}},
}
METADATA = {"pr": 7, "base": BASE, "head": HEAD}


def archive(files):
    data = io.BytesIO()
    with zipfile.ZipFile(data, "w", zipfile.ZIP_DEFLATED) as output:
        for name, content in files.items():
            output.writestr(name, content)
    return data.getvalue()


class CoverageTests(unittest.TestCase):
    def test_counts_use_distinct_attributes_and_include_kind_only_changes(self):
        old = kinds(RESOURCES + "iam,A,OldKind\nrds,A,ExistingKind\n")
        new = kinds(RESOURCES + "iam,A,NewKind\nrds,A,ExistingKind;NewKind (Cloud Control)\n")
        body = report(counts(BEFORE, "service"), counts(AFTER, "service"), old, new, BASE, HEAD, "https://example.org")
        self.assertIn("20 → 25 (+5)", body)
        self.assertIn("100 → 105 (+5)", body)
        self.assertIn("| `NewKind` | `OldKind` |", body)
        self.assertIn("| `NewKind (Cloud Control)` |", body)
        self.assertNotIn("`ExistingKind`", body)

    def test_invalid_csv_and_comment_injection_are_rejected(self):
        with self.assertRaises(ValueError):
            counts(SERVICES + "rds,10,8,8,100,10,20\n", "service")
        with self.assertRaises(ValueError):
            kinds(RESOURCES + "rds,A,<script>\n")

    def test_seed_chart_is_regenerable(self):
        root = Path(__file__).resolve().parents[3]
        rows = read_history((root / "docs/coverage/history.csv").read_text())
        self.assertEqual(chart(rows), (root / "docs/coverage/history.svg").read_text())
        ElementTree.fromstring(chart(rows))

    def test_history_round_trip_and_catch_up(self):
        row = history_row("2026-12-22T07:30:00Z", BASE, 21, {"application": (10, 2, 2, 100, 10, 20)})
        self.assertEqual(read_history(write_history([row]))[0][1:3], [BASE, "21"])
        self.assertEqual(pending_commits(["c", HEAD, BASE], BASE), [HEAD, "c"])
        self.assertEqual(pending_commits([HEAD, BASE], HEAD), [])
        with self.assertRaises(ValueError):
            pending_commits([HEAD], BASE)
        with self.assertRaises(ValueError):
            read_history(write_history([row, row]))


class PublisherTests(unittest.TestCase):
    def test_fork_identity_and_stale_head(self):
        self.assertTrue(matches_pr(10, RUN, METADATA, PR))
        self.assertFalse(matches_pr(11, RUN, METADATA, PR))
        self.assertFalse(matches_pr(10, {**RUN, "head_sha": BASE}, METADATA, PR))
        self.assertFalse(matches_pr(10, {**RUN, "pull_requests": [{"number": 8}]}, METADATA, PR))

    def test_archive_limits_and_paths(self):
        files = dict.fromkeys(FILES, "")
        self.assertEqual(artifact_data(archive(files)), files)
        with self.assertRaises(ValueError):
            artifact_data(archive({**files, "../escape": "content"}))
        with self.assertRaises(ValueError):
            artifact_data(archive({**files, "event.json": "x" * (4 * 1024 * 1024 + 1)}))

    @patch("comment.api")
    def test_updates_bot_comment_and_ignores_copied_markers(self, api):
        marker = "<!-- coverage-delta run=40 attempt=1 -->\n"
        user_comment = {"body": marker, "id": 99, "user": {"login": "someone"}}
        bot_comment = {"body": marker, "id": 100, "user": {"login": "github-actions[bot]"}}
        data = archive({
            "event.json": json.dumps(METADATA),
            "base-services.csv": BEFORE, "head-services.csv": AFTER,
            "base-resources.csv": RESOURCES + "rds,A,OldKind\n",
            "head-resources.csv": RESOURCES + "rds,A,NewKind\n",
        })
        artifacts = {"artifacts": [{"id": 88, "expired": False, "size_in_bytes": len(data)}]}
        event = {"workflow_run": RUN, "repository": {"id": 10}}
        for comments, method, endpoint in (
            ([user_comment], "POST", "issues/7/comments"),
            ([user_comment, bot_comment], "PATCH", "issues/comments/100"),
        ):
            responses = [artifacts, data, PR, [comments], {}]
            api.side_effect = [reply if isinstance(reply, bytes) else json.dumps(reply).encode()
                               for reply in responses]
            publish("owner/repo", event)
            self.assertEqual(api.call_args.args, ("repos/owner/repo/" + endpoint, "--method", method))
            self.assertIn("NewKind", api.call_args.kwargs["body"]["body"])
        bot_comment["body"] = "<!-- coverage-delta run=43 attempt=1 -->\n"
        api.reset_mock()
        api.side_effect = [json.dumps(artifacts).encode(), data, json.dumps(PR).encode(),
                           json.dumps([[bot_comment]]).encode()]
        publish("owner/repo", event)
        self.assertEqual(api.call_count, 4)
