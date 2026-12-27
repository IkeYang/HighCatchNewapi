"""Synthetic V2 envelopes only. Every transport call is replaced in memory."""
import base64
import contextlib
import decimal
import importlib.util
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("reader", Path(__file__).with_name("v7_quality_history.py"))
q = importlib.util.module_from_spec(spec)
spec.loader.exec_module(q)

NOW = 1_755_000_000_000
REMOTE = dict(channel_id=891, actual_model="actual", credential_revision="remote-2")
BINDING = dict(channel_id=12, pool_id="F", model="alias", actual_model="actual",
               credential_revision="local-3", account_id="acct-42", binding_version="1",
               from_ms=NOW - q.DAY, until_ms=0, remote_channel_id=891, remote_revision="remote-2")
ROW = dict(REMOTE, probe_id="p1", score=0, status="ok", observed_at=NOW - 60_000,
           valid_until=NOW + 600_000, pelican=False, fingerprint=False, body="must-never-appear")
PNG = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")


def encode(**data):
    return json.dumps(dict(schema_version=2, **data)).encode()


class ReaderTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        self.mapping = self.directory / "bindings.json"
        self.mapping.write_bytes(encode(bindings=[BINDING]))
        self.snapshot = self.directory / "history.json"
        self.clock = patch.object(q.time, "time_ns", return_value=NOW * 10**6)
        self.now = self.clock.start()
        self.addCleanup(self.clock.stop)
        transport = patch.object(q.http.client, "HTTPConnection")
        self.connection = transport.start()
        self.addCleanup(transport.stop)
        self.conn = self.connection.return_value
        self.http = self.conn.getresponse.return_value
        self.http.status = 200
        self.http.getheader.side_effect = lambda name, default: self.mime if name == "Content-Type" else default
        self.mime = "application/json"
        self.reader = q.Reader("synthetic-read-only")

    def sync(self, *responses, **flags):
        self.http.read.side_effect = responses
        return q.sync(self.directory, self.reader, **flags)

    def test_pagination_overlaps_restarts_and_projection(self):
        self.mapping.write_bytes(encode(bindings=[BINDING, dict(BINDING, pool_id="K")]))
        old = dict(ROW, probe_id="p0", score=0.8, pelican=True,
                   observed_at=q.rfc3339(NOW - 900_000), valid_until=(NOW - 600_000) // 1000)
        stats = self.sync(encode(channels=[REMOTE]), encode(scores=[ROW]),
                          encode(items=[ROW], next_cursor="t&x=1"), encode(items=[old, ROW]), days=1)
        self.assertEqual((stats["inserted"], stats["duplicates"], stats["events"]), (2, 2, 4))
        data = json.loads(self.snapshot.read_bytes())
        self.assertEqual([(e["pool_id"], e["x"]) for e in data["events"]],
                         [("F", 80), ("K", 80), ("F", 0), ("K", 0)])
        self.assertEqual(data["events"][0]["observed_ms"], NOW - 900_000)
        for call in self.connection.call_args_list:
            self.assertEqual(call.args, ("127.0.0.1", 4186))
        requests = self.conn.request.call_args_list
        self.assertEqual(requests[1].args, ("POST", "/v2/quality/batch"))
        self.assertEqual(requests[1].kwargs["body"], b"{}")
        self.assertIn("cursor=t%26x%3D1", requests[3].args[1])
        self.assertTrue(all(c.args[0] == "GET" for c in (requests[0], requests[2], requests[3])))
        self.now.return_value = (NOW + 60_000) * 10**6
        again = self.sync(encode(channels=[REMOTE]), encode(scores=[ROW]), encode(items=[ROW]), days=1)
        self.assertEqual((again["inserted"], again["events"]), (0, 4))
        self.assertEqual(json.loads(self.snapshot.read_bytes())["events"], data["events"])
        for value in (b"must-never-appear", b"synthetic-read-only", b"remote-2", b"remote_channel_id"):
            self.assertNotIn(value, self.snapshot.read_bytes())
        if os.name == "posix":
            self.assertEqual(self.snapshot.stat().st_mode & 0o777, 0o600)

    def test_isolated_model_identity_revision_and_half_open_binding(self):
        changed = dict(REMOTE, credential_revision="remote-3")
        new = dict(ROW, **changed, observed_at=NOW - 20_000)
        self.mapping.write_bytes(encode(bindings=[
            dict(BINDING, until_ms=NOW - 20_000),
            dict(BINDING, from_ms=NOW - 20_000, remote_revision="remote-3", credential_revision="local-4")]))
        self.sync(encode(channels=[REMOTE, changed]), encode(scores=[]),
                  encode(items=[ROW, dict(ROW, observed_at=NOW - 20_000, probe_id="excluded")]),
                  encode(items=[new]), days=1)
        events = json.loads(self.snapshot.read_bytes())["events"]
        self.assertEqual([(e["probe_id"], e["credential_revision"]) for e in events],
                         [("p1", "local-3"), ("p1", "local-4")])
        self.now.return_value = (NOW + 60_000) * 10**6
        self.sync(encode(channels=[]), encode(scores=[]), days=1)
        self.assertEqual(json.loads(self.snapshot.read_bytes())["events"][-1]["until_ms"], NOW)
        self.mapping.write_bytes(encode(bindings=[]))
        stats = self.sync(encode(channels=[changed]), encode(scores=[]), encode(items=[]), days=1)
        self.assertEqual((stats["unmapped"], stats["events"]), (1, 0))

    def test_remote_account_cannot_be_silently_reassigned(self):
        channels = encode(channels=[dict(REMOTE, account_id=73)])
        with self.assertRaisesRegex(q.Invalid, "account_mismatch"):
            self.sync(channels, days=1)
        self.mapping.write_bytes(encode(bindings=[dict(BINDING, remote_account_id="73")]))
        stats = self.sync(channels, encode(scores=[]), encode(items=[dict(ROW, account_id=73)]), days=1)
        self.assertEqual(1, stats["events"])
        before = self.snapshot.read_bytes()
        with self.assertRaisesRegex(q.Invalid, "account_mismatch"):
            self.sync(channels, encode(scores=[]), encode(items=[dict(ROW, account_id=74)]), days=1)
        self.assertEqual(before, self.snapshot.read_bytes())

    def test_late_gap_repair_and_day_window_split(self):
        first, middle, last = [dict(ROW, probe_id="r" + str(i), observed_at=NOW - 3_600_000 + i * 300_000)
                               for i in range(3)]
        self.sync(encode(channels=[REMOTE]), encode(scores=[]),
                  encode(items=[]), encode(items=[last, first]), days=2)
        self.now.return_value = (NOW + 60_000) * 10**6
        result = self.sync(encode(channels=[REMOTE]), encode(scores=[]),
                           encode(items=[middle]), encode(items=[]), days=2)
        self.assertEqual((1, 3), (result["inserted"], result["events"]))
        self.assertEqual(["r0", "r1", "r2"], [e["probe_id"] for e in json.loads(self.snapshot.read_bytes())["events"]])
        self.now.return_value = (NOW + 120_000) * 10**6
        again = self.sync(encode(channels=[REMOTE]), encode(scores=[]), encode(items=[]), days=2)
        self.assertEqual(again["inserted"], 0)

    def test_reject_ambiguous_identity_invalid_scope_and_unsafe_paths_before_requests(self):
        for row in [BINDING, dict(BINDING, channel_id=44), dict(BINDING, binding_version="0"),
                    dict(BINDING, actual_model="*"), dict(BINDING, pool_id="X"), dict(BINDING, channel_id=True),
                    dict(BINDING, until_ms=BINDING["from_ms"]), dict(BINDING, private_key="ignored"),
                    dict(BINDING, pool_id="K", remote_revision="mismatch")]:
            self.mapping.write_bytes(encode(bindings=[BINDING, row]))
            with self.subTest(row=row), self.assertRaises(q.Invalid):
                self.sync()
        with self.assertRaises(q.Invalid):
            q.sync(Path(__file__).resolve().parent, self.reader)
        for value in ["", "secret\r\nmessage", "a b"]:
            with self.assertRaises(q.Invalid):
                q.Reader(value)
        for operation, probe in [("images", "../secret"), ("probes", "a?b"), ("http://other", None)]:
            with self.assertRaises(q.Invalid):
                self.reader.request(operation, probe=probe)
        self.connection.assert_not_called()

    def test_expired_history_uses_event_time_and_invalid_samples_are_gaps(self):
        for score, x in [(0, 0), (0.2, 20), (0.8, 80), (1.0, 100)]:
            row = dict(ROW, score=score, pelican=x in (80, 100), fingerprint=x in (20, 100),
                       observed_at=NOW - 120_000, valid_until=NOW - 10_000)
            fact = q.observation(q.decode(encode(**row)), q.identity(REMOTE), NOW - q.DAY, NOW, NOW)
            self.assertEqual(fact["x"], x)
            self.assertNotIn("body", fact)
        for change in [dict(valid_until=NOW - 60_000), dict(valid_until=None), dict(status="missing"),
                       dict(score=True), dict(score=decimal.Decimal("0.200000000000000001")), dict(score="0.8"),
                       dict(score=None), dict(score=2), dict(pelican=True), dict(fingerprint=0)]:
            fact = q.observation(dict(ROW, **change), q.identity(REMOTE), NOW - q.DAY, NOW, NOW)
            self.assertEqual(fact["status"], "unknown")
            self.assertNotIn("x", fact)

    def test_failure_keeps_snapshot_watermark_and_first_seen(self):
        self.sync(encode(channels=[REMOTE]), encode(scores=[]), encode(items=[ROW]), days=1)
        first = self.snapshot.read_bytes()
        self.now.return_value = (NOW + 60_000) * 10**6
        for pages in [
                [encode(items=[dict(ROW, score=1, pelican=True, fingerprint=True)])],
                [encode(items=[dict(ROW, credential_revision="other")])],
                [encode(items=[dict(ROW, probe_id="bad/id")])],
                [encode(items=[dict(ROW, available_at=NOW + 61000)])],
                [encode(items=[dict(ROW, observed_at=NOW + 60000)])],
                [encode(items=[dict(ROW, probe_id="rolled-back")], next_cursor="a"),
                 encode(items=[], next_cursor="a")],
                [encode(items=[], has_more=True)], [encode(items=[], partial=True)],
                [b'{"schema_version":1,"items":[]}'], [b'{"schema_version":2,"items":[],"items":[]}']]:
            with self.subTest(pages=pages), self.assertRaises(q.Invalid):
                self.sync(encode(channels=[REMOTE]), encode(scores=[]), *pages, days=1)
            self.assertEqual(first, self.snapshot.read_bytes())
        with contextlib.closing(sqlite3.connect(self.directory / "history.sqlite")) as db:
            self.assertEqual(db.execute("SELECT stop FROM coverage").fetchone()[0], NOW)
            self.assertEqual(db.execute("SELECT count(*) FROM evidence").fetchone()[0], 1)
            db.execute("BEGIN IMMEDIATE")
            with self.assertRaises(sqlite3.OperationalError):
                self.sync(days=1)
        self.http.status = 302
        self.conn.reset_mock()
        with self.assertRaises(q.Invalid):
            self.sync(days=1)
        self.assertEqual(self.conn.request.call_count, 1)
        self.assertEqual(first, self.snapshot.read_bytes())
        self.http.status = 200
        with self.assertRaises(TimeoutError):
            self.sync(TimeoutError("private-transport"), days=1)
        self.assertEqual(first, self.snapshot.read_bytes())

    def test_trial_detail_and_png_remain_outside_snapshot(self):
        self.mime = "image/png"
        self.http.read.side_effect = [PNG, PNG[:-1], PNG[:-12] + b"broken-image"]
        self.reader.request("images", probe="p1")
        for _ in range(2):
            with self.assertRaises(q.Invalid):
                self.reader.request("images", probe="p1")
        self.mime = "application/json"
        detail = encode(**ROW, has_image=False, missing_image_reason="not-for-export")
        trial = encode(completed=1, total=10, estimated_cost=0.25, confirmed_cost=0)
        stats = self.sync(encode(channels=[REMOTE]), encode(scores=[ROW]),
                          encode(items=[ROW]), detail, trial, days=1, check=True)
        self.assertEqual((stats["verified"], stats["missing"], stats["images"]), (1, 1, 0))
        self.assertNotIn("not-for-export", self.snapshot.read_text())
        self.assertNotIn("estimated_cost", self.snapshot.read_text())
        with self.assertRaises(q.Invalid):
            self.sync(encode(channels=[REMOTE]), encode(scores=[ROW]), encode(items=[ROW]),
                      detail, encode(completed=0, total=0, estimated_cost=-1, confirmed_cost=0), days=1, check=True)


if __name__ == "__main__":
    unittest.main()
