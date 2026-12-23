# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0

import csv
import io
import json
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch
from xml.etree import ElementTree
import zipfile

import history
from comment import FILES, artifact_data, event_metadata, matches_pr, publish, publish_pending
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
    "number": 7, "state": "open", "base": {"repo": {"id": 10}, "ref": "main"},
    "head": {"sha": HEAD, "ref": "change", "repo": {"id": 20}},
}
METADATA = {"pr": 7, "base": BASE, "base_ref": "main", "head": HEAD}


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

    def test_truncated_rows_are_rejected_but_empty_kinds_are_not(self):
        self.assertEqual(kinds(RESOURCES + "rds,A,\n"), {"rds": set()})
        for rows in ("rds,A\n", "rds\n", "rds,A,Kind,extra\n"):
            with self.assertRaises(ValueError):
                kinds(RESOURCES + rows)
        with self.assertRaises(ValueError):
            counts(SERVICES + "rds,10,2\n", "service")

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

    def test_history_columns_do_not_follow_the_generator(self):
        with patch("history.COLUMNS", ("new_metric", *COLUMNS)), patch("history.ZERO", (0,) * 7), \
                patch("history.total", return_value=(9, 10, 2, 2, 100, 10, 20)):
            row = history_row("2026-12-22T07:30:00Z", BASE, 21, {"application": (9, 10, 2, 2, 100, 10, 20)})
        self.assertEqual(read_history(write_history([row]))[0][3:9], ["10", "2", "2", "100", "10", "20"])

    def test_each_measured_revision_is_published_before_the_next(self):
        third = "c" * 40
        seed = write_history([history_row("2026-12-22T07:30:00Z", BASE, 21, {"other": (1, 0, 0, 1, 0, 0)})])
        replies = {"ls-remote": "", "show": seed, "rev-list": "\n".join((third, HEAD, BASE))}
        measured = {"other": (1, 0, 1, 1, 0, 1)}
        with patch("history.git", side_effect=lambda *args, **kwargs: replies[args[0]]), \
                patch("history.pr_at", return_value=("", "2026-12-22T08:30:00+00:00")), \
                patch("history.measure", side_effect=[measured, TimeoutError]), \
                patch("history.commit_snapshot", return_value="d" * 40) as snapshot:
            with self.assertRaises(TimeoutError):
                history.publish("owner/repo")
        snapshot.assert_called_once()
        self.assertEqual([row[1] for row in snapshot.call_args.args[0]][-1], HEAD)


class PublisherTests(unittest.TestCase):
    def test_fork_identity_and_stale_head(self):
        self.assertTrue(matches_pr(10, RUN, PR))
        self.assertFalse(matches_pr(11, RUN, PR))
        self.assertFalse(matches_pr(10, {**RUN, "head_sha": BASE}, PR))
        self.assertFalse(matches_pr(10, {**RUN, "pull_requests": [{"number": 8}]}, PR))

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
        for comments, method, endpoint in (
            ([user_comment], "POST", "issues/7/comments"),
            ([user_comment, bot_comment], "PATCH", "issues/comments/100"),
        ):
            responses = [[comments], artifacts, data, PR, {"id": 100}]
            api.side_effect = [reply if isinstance(reply, bytes) else json.dumps(reply).encode()
                               for reply in responses]
            publish("owner/repo", 10, RUN, [PR], {})
            self.assertEqual(api.call_args.args, ("repos/owner/repo/" + endpoint, "--method", method))
            self.assertIn("NewKind", api.call_args.kwargs["body"]["body"])
        bot_comment["body"] = "<!-- coverage-delta run=43 attempt=1 -->\n"
        api.reset_mock()
        api.side_effect = [json.dumps([[bot_comment]]).encode()]
        publish("owner/repo", 10, RUN, [PR], {})
        self.assertEqual(api.call_count, 1)

    @patch("comment.measurement")
    @patch("comment.existing_comment", return_value=(None, (0, 0)))
    @patch("comment.api")
    def test_does_not_post_a_measurement_for_a_former_target(self, api, existing, measurement):
        measurement.return_value = {"event.json": json.dumps(METADATA)}
        retargeted = {**PR, "base": {**PR["base"], "ref": "release"}}
        publish("owner/repo", 10, RUN, [retargeted], {})
        api.assert_not_called()
        # Retargeting can also happen after the scheduled job listed open PRs.
        api.return_value = json.dumps(retargeted).encode()
        publish("owner/repo", 10, RUN, [PR], {})
        api.assert_called_once_with("repos/owner/repo/pulls/7")

    @patch("comment.publish")
    @patch("comment.api")
    def test_discovers_fresh_attempts_of_old_runs(self, api, publish_run):
        rerun = {**RUN, "run_attempt": 2, "created_at": "2026-12-01T00:00:00Z"}
        api.side_effect = [json.dumps([[PR]]).encode(),
                           json.dumps([{"workflow_runs": [rerun]}]).encode()]
        publish_pending("owner/repo", 10)
        self.assertIn(f"head_sha={HEAD}", api.call_args.args[0])
        self.assertNotIn("created=", api.call_args.args[0])
        publish_run.assert_called_once_with("owner/repo", 10, rerun, [PR], {})

    @patch("comment.publish")
    @patch("comment.api")
    def test_malformed_csv_does_not_block_other_runs(self, api, publish_run):
        other = {**RUN, "id": 41}
        api.side_effect = [json.dumps([[PR]]).encode(),
                           json.dumps([{"workflow_runs": [RUN, other]}]).encode()]
        publish_run.side_effect = [csv.Error("field larger than field limit"), None]
        with self.assertRaisesRegex(SystemExit, "42"):
            publish_pending("owner/repo", 10)
        self.assertEqual(publish_run.call_count, 2)

    @patch("comment.existing_comment", return_value=(None, (0, 0)))
    @patch("comment.measurement")
    @patch("comment.api")
    def test_bad_artifacts_do_not_block_other_runs(self, api, measurement, existing):
        good = {
            "event.json": json.dumps(METADATA), "base-services.csv": BEFORE, "head-services.csv": AFTER,
            "base-resources.csv": RESOURCES + "rds,A,OldKind\n", "head-resources.csv": RESOURCES + "rds,A,NewKind\n",
        }
        older = {**RUN, "id": 41}
        for bad in (
            {**good, "head-resources.csv": RESOURCES + "rds,A\n"},
            {**good, "event.json": "[" * 200_000},
            {**good, "event.json": "[]"},
        ):
            measurement.side_effect = [bad, good]
            api.reset_mock()
            api.side_effect = [json.dumps(reply).encode() for reply in (
                [[PR]], [{"workflow_runs": [RUN, older]}], PR, PR, {"id": 100})]
            if bad["event.json"] != good["event.json"]:
                api.side_effect = [json.dumps(reply).encode() for reply in (
                    [[PR]], [{"workflow_runs": [RUN, older]}], PR, {"id": 100})]
            with self.assertRaisesRegex(SystemExit, "42$"):
                publish_pending("owner/repo", 10)
            self.assertIn("NewKind", api.call_args.kwargs["body"]["body"])

    def test_event_metadata_is_validated(self):
        self.assertEqual(event_metadata(json.dumps(METADATA)), METADATA)
        for change in ({"pr": True}, {"base_ref": None}, {"head": "short"}):
            with self.assertRaises(ValueError):
                event_metadata(json.dumps({**METADATA, **change}))

    @patch("comment.api")
    def test_expired_artifact_is_skipped(self, api):
        expired = {"artifacts": [{"id": 88, "expired": True, "size_in_bytes": 10}]}
        api.side_effect = [json.dumps(reply).encode() for reply in (
            [[PR]], [{"workflow_runs": [RUN]}], [[]], expired)]
        publish_pending("owner/repo", 10)
        self.assertEqual(api.call_count, 4)

    @patch("comment.publish")
    @patch("comment.api")
    def test_failed_lookup_does_not_block_other_heads(self, api, publish_run):
        second = {**PR, "number": 8, "head": {**PR["head"], "sha": BASE}}
        api.side_effect = [json.dumps([[PR, second]]).encode(), subprocess.CalledProcessError(1, "gh"),
                           json.dumps([{"workflow_runs": [RUN]}]).encode()]
        with self.assertRaisesRegex(SystemExit, "lookup for " + HEAD[:12]):
            publish_pending("owner/repo", 10)
        publish_run.assert_called_once_with("owner/repo", 10, RUN, [second], {})
