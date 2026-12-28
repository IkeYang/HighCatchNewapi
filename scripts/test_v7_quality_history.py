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
from urllib.parse import parse_qs, urlsplit
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("reader", Path(__file__).with_name("v7_quality_history.py"))
q = importlib.util.module_from_spec(spec)
spec.loader.exec_module(q)

NOW = 1_755_000_000_000
REMOTE = dict(channel_id=891, actual_model="actual", credential_revision="remote-2")
CATALOG = dict(channel_id=891, actual_models=["actual"], credential_revision="remote-2")
PROBE_IDS = ["00000000-0000-4000-8000-00000000000" + str(i) for i in range(1, 10)]
BINDING = dict(channel_id=12, pool_id="F", model="alias", actual_model="actual",
               credential_revision="local-3", account_id="acct-42", binding_version="1",
               from_ms=NOW - q.DAY, until_ms=0, remote_channel_id=891, remote_revision="remote-2")
ROW = dict(REMOTE, probe_id=PROBE_IDS[0], score=0, status="ok", observed_at=NOW - 60_000,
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

    def test_official_history_query_overlap_restart_and_projection(self):
        self.mapping.write_bytes(encode(bindings=[BINDING, dict(BINDING, pool_id="K")]))
        old = dict(ROW, probe_id=PROBE_IDS[1], score=0.8, pelican=True,
                   observed_at=q.rfc3339(NOW - 900_000), valid_until=(NOW - 600_000) // 1000)
        stats = self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[old, ROW]), days=1)
        self.assertEqual((stats["inserted"], stats["duplicates"], stats["events"]), (2, 1, 4))
        data = json.loads(self.snapshot.read_bytes())
        self.assertEqual([(e["pool_id"], e["x"]) for e in data["events"]],
                         [("F", 80), ("K", 80), ("F", 0), ("K", 0)])
        self.assertEqual(data["events"][0]["observed_ms"], NOW - 900_000)
        for call in self.connection.call_args_list:
            self.assertEqual(call.args, ("127.0.0.1", 4186))
        requests = self.conn.request.call_args_list
        self.assertEqual(requests[1].args, ("POST", "/v2/quality/batch"))
        self.assertEqual(requests[1].kwargs["body"], b"{}")
        query = parse_qs(urlsplit(requests[2].args[1]).query)
        self.assertEqual(set(query), {"channel_id", "actual_model", "credential_revision", "from", "to", "limit"})
        self.assertEqual(query["limit"], ["1500"])
        self.assertTrue(all(c.args[0] == "GET" for c in (requests[0], requests[2])))
        self.now.return_value = (NOW + 60_000) * 10**6
        again = self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[ROW]), days=1)
        self.assertEqual((again["inserted"], again["events"]), (0, 4))
        self.assertEqual(json.loads(self.snapshot.read_bytes())["events"], data["events"])
        for value in (b"must-never-appear", b"synthetic-read-only", b"remote-2", b"remote_channel_id"):
            self.assertNotIn(value, self.snapshot.read_bytes())
        if os.name == "posix":
            self.assertEqual(self.snapshot.stat().st_mode & 0o777, 0o600)

    def test_isolated_model_identity_revision_and_half_open_binding(self):
        changed = dict(REMOTE, credential_revision="remote-3")
        changed_catalog = dict(CATALOG, credential_revision="remote-3")
        new = dict(ROW, **changed, observed_at=NOW - 20_000)
        self.mapping.write_bytes(encode(bindings=[
            dict(BINDING, until_ms=NOW - 20_000),
            dict(BINDING, from_ms=NOW - 20_000, remote_revision="remote-3", credential_revision="local-4")]))
        current_new = dict(new)
        self.sync(encode(channels=[CATALOG, changed_catalog]), encode(scores=[ROW, current_new]),
                  encode(items=[ROW, dict(ROW, observed_at=NOW - 20_000, probe_id=PROBE_IDS[3])]),
                  encode(items=[new]), days=1)
        events = json.loads(self.snapshot.read_bytes())["events"]
        self.assertEqual([(e["probe_id"], e["credential_revision"]) for e in events],
                         [(PROBE_IDS[0], "local-3"), (PROBE_IDS[0], "local-4")])
        self.now.return_value = (NOW + 60_000) * 10**6
        self.sync(encode(channels=[]), encode(scores=[]), days=1)
        self.assertEqual(json.loads(self.snapshot.read_bytes())["events"][-1]["until_ms"], NOW)
        self.mapping.write_bytes(encode(bindings=[]))
        stats = self.sync(encode(channels=[changed_catalog]), encode(scores=[current_new]), encode(items=[]), days=1)
        self.assertEqual((stats["unmapped"], stats["events"]), (1, 0))

    def test_remote_account_cannot_be_silently_reassigned(self):
        channels = encode(channels=[dict(CATALOG, account_id=73)])
        with self.assertRaisesRegex(q.Invalid, "account_mismatch"):
            self.sync(channels, days=1)
        self.mapping.write_bytes(encode(bindings=[dict(BINDING, remote_account_id="73")]))
        stats = self.sync(channels, encode(scores=[dict(ROW, account_id=73)]), encode(items=[dict(ROW, account_id=73)]), days=1)
        self.assertEqual(1, stats["events"])
        before = self.snapshot.read_bytes()
        with self.assertRaisesRegex(q.Invalid, "account_mismatch"):
            self.sync(channels, encode(scores=[dict(ROW, account_id=74)]), encode(items=[dict(ROW, account_id=74)]), days=1)
        self.assertEqual(before, self.snapshot.read_bytes())

    def test_late_gap_repair_and_day_window_split(self):
        first, middle, last = [dict(ROW, probe_id=PROBE_IDS[3 + i], observed_at=NOW - 3_600_000 + i * 300_000)
                               for i in range(3)]
        # A slow job was created before the previous result was observed.
        middle["detail"] = dict(created=first["observed_at"] - 1000)
        self.sync(encode(channels=[CATALOG]), encode(scores=[first]),
                  encode(items=[]), encode(items=[last, first]), days=2)
        self.now.return_value = (NOW + 60_000) * 10**6
        result = self.sync(encode(channels=[CATALOG]), encode(scores=[first]),
                           encode(items=[middle]), encode(items=[]), days=2)
        self.assertEqual((1, 3), (result["inserted"], result["events"]))
        self.assertEqual(PROBE_IDS[3:6], [e["probe_id"] for e in json.loads(self.snapshot.read_bytes())["events"]])
        self.now.return_value = (NOW + 120_000) * 10**6
        again = self.sync(encode(channels=[CATALOG]), encode(scores=[first]), encode(items=[]), days=2)
        self.assertEqual(again["inserted"], 0)

    def test_gap_uses_creation_time_even_when_observations_are_close(self):
        rows = [dict(ROW, probe_id=PROBE_IDS[i], observed_at=NOW - 2_400_000 + i * 120_000,
                     detail=dict(created=NOW - 4_000_000 + i * 300_000)) for i in range(3)]
        batch = encode(scores=[dict(ROW, status="unknown", score=None)])
        self.sync(encode(channels=[CATALOG]), batch, encode(items=[rows[0], rows[2]]), days=1)
        self.now.return_value = (NOW + 60_000) * 10**6
        stats = self.sync(encode(channels=[CATALOG]), batch, encode(items=[rows[1]]), encode(items=[]), days=1)
        self.assertEqual((1, 3), (stats["inserted"], stats["events"]))
        self.assertEqual(PROBE_IDS[:3], [e["probe_id"] for e in json.loads(self.snapshot.read_bytes())["events"]])

    def test_existing_cache_keeps_first_seen_on_upgrade_and_restart(self):
        stream = json.dumps([*q.identity(REMOTE), None], separators=(",", ":"))
        fact = q.observation(ROW, q.identity(REMOTE), NOW - q.DAY, NOW, NOW)
        seen = NOW - 10_000
        with contextlib.closing(sqlite3.connect(self.directory / "history.sqlite")) as db:
            db.execute("""CREATE TABLE evidence (stream TEXT, probe TEXT, observed INTEGER, seen INTEGER,
                          body TEXT, PRIMARY KEY(stream,probe))""")
            db.execute("INSERT INTO evidence VALUES(?,?,?,?,?)",
                       (stream, ROW["probe_id"], ROW["observed_at"], seen,
                        json.dumps(fact, sort_keys=True, separators=(",", ":"))))
            db.commit()
        job = dict(ROW, detail=dict(created=NOW - 120_000))
        for _ in range(2):
            stats = self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[job]), days=1)
            self.assertEqual(stats["inserted"], 0)
            event, = json.loads(self.snapshot.read_bytes())["events"]
            self.assertEqual(event["seen_ms"], seen)
            self.assertNotIn("created", event)

    def test_network_budget_aborts_without_advancing_snapshot_or_watermark(self):
        pages = [encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[ROW])]
        self.sync(*pages, days=1)
        old = self.snapshot.read_bytes()
        self.now.return_value = (NOW + 60_000) * 10**6
        self.conn.reset_mock()
        with patch.object(q.time, "monotonic", return_value=0) as clock:
            def advance_clock(*args, **kwargs):
                clock.return_value += 25
                return pages[self.conn.request.call_count - 1]
            self.http.read.side_effect = advance_clock
            with self.assertRaisesRegex(q.Invalid, "sync_timeout"):
                q.sync(self.directory, self.reader, days=1)
        self.assertEqual(self.conn.request.call_count, 2)
        self.assertEqual(self.snapshot.read_bytes(), old)
        with contextlib.closing(sqlite3.connect(self.directory / "history.sqlite")) as db:
            self.assertEqual(db.execute("SELECT stop FROM coverage").fetchone()[0], NOW)
        self.assertEqual(self.sync(*pages, days=1)["events"], 1)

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
        self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[ROW]), days=1)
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
                self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]), *pages, days=1)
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

    def test_dmit_completed_job_and_stale_batch_do_not_conflict(self):
        detail = dict(created=NOW - 120_000, finished=NOW - 55_000, art={"image": False},
                      cid=891, rev="remote-2", model="actual", id=ROW["probe_id"])
        stale = dict(ROW, status="stale", score=None, pelican="alert", fingerprint="alert")
        done = dict(stale, state="done", score=0, detail=detail)
        del done["status"]
        skipped = dict(done, state="skipped", observed_at=None, score=None, probe_id=PROBE_IDS[1],
                       detail=dict(created=NOW - 30_000, id=PROBE_IDS[1]))
        trial = encode(planned=8, uncompleted=2, scheduled={"rounds": 6},
                       all={"measured": 0, "estimated": 0.4, "judge": 0.1, "rounds": 7, "verified": 4})
        stats = self.sync(encode(channels=[CATALOG]), encode(scores=[stale]),
                          encode(items=[done, skipped]), encode(**done), trial, days=1, check=True)
        self.assertEqual((stats["inserted"], stats["skipped"], stats["completed"]), (1, 1, 6))
        event, = json.loads(self.snapshot.read_bytes())["events"]
        self.assertEqual((event["x"], event["available_ms"], event["pelican"]), (0, NOW - 55_000, False))
        self.assertEqual(stats["missing"], 1)

    def test_dmit_identity_window_and_component_consistency(self):
        row = dict(ROW, state="done", pelican="alert", fingerprint="pass", score=decimal.Decimal("0.2"),
                   detail=dict(created=NOW-400_000, finished=NOW-55_000))
        del row["status"]
        def parse(r):
            return q.observation(r, q.identity(REMOTE), NOW-500_000, NOW-200_000, NOW)
        self.assertEqual(parse(row)["x"], 20)
        for update in (dict(state="interrupted"), dict(status="stale"), dict(pelican="unknown"),
                       dict(fingerprint="alert"), dict(score=None), dict(score=False)):
            self.assertNotIn("x", parse(dict(row, **update)))
        for update in (dict(rev="other"), dict(cid=89), dict(model="other"), dict(id=PROBE_IDS[1]),
                       dict(created=NOW), dict(finished=NOW-80_000)):
            with self.assertRaises(q.Invalid):
                parse(dict(row, detail=dict(row["detail"], **update)))

    def test_dmit_batch_validates_finished_job_before_consumption(self):
        live = dict(ROW, pelican="alert", fingerprint="alert")
        job = dict(live, state="done", detail=dict(created=NOW-300_000, finished=NOW-10_000))
        del job["status"]
        result = self.sync(encode(channels=[CATALOG]), encode(scores=[live]), encode(items=[]),
                           encode(**job), days=1)
        self.assertEqual(1, result["inserted"])
        self.assertEqual(NOW-10_000, json.loads(self.snapshot.read_bytes())["events"][0]["available_ms"])
        with self.assertRaisesRegex(q.Invalid, "conflicting_probe"):
            self.sync(encode(channels=[CATALOG]), encode(scores=[dict(live, score=1, pelican="pass",
                      fingerprint="pass")]), encode(items=[job]), days=1)

    def test_closed_binding_backfill_cannot_reactivate_a_retired_credential(self):
        self.mapping.write_bytes(encode(bindings=[dict(BINDING, until_ms=NOW - 1)]))
        result = self.sync(encode(channels=[]), encode(scores=[]), encode(items=[ROW]), days=1, backfill=True)
        self.assertEqual((result["inserted"], result["events"]), (1, 1))
        self.mapping.write_bytes(encode(bindings=[BINDING]))
        self.sync(encode(channels=[]), encode(scores=[]), days=1)
        self.assertEqual(json.loads(self.snapshot.read_bytes())["events"][0]["until_ms"], NOW - 1)

    def test_pending_job_revisited_and_failed_image_does_not_export_reason(self):
        job = dict(ROW, state="running", observed_at=None, score=None, detail=dict(created=NOW-1_800_000))
        del job["status"]
        unknown = dict(ROW, status="unknown", score=None)
        stats = self.sync(encode(channels=[CATALOG]), encode(scores=[unknown]), encode(items=[job]), days=1)
        self.assertEqual((stats["pending"], stats["events"]), (1, 0))
        self.now.return_value = (NOW + 60_000) * 10**6
        job.update(state="done", observed_at=NOW-1_000, valid_until=None, pelican="unknown", fingerprint="pass")
        job["detail"].update(finished=NOW, art=dict(status="unknown", error="private-upstream-error"))
        trial = encode(planned=1, uncompleted=0, scheduled={"rounds": 1},
                       all={"measured": 0, "estimated": 0, "judge": 0})
        stats = self.sync(encode(channels=[CATALOG]), encode(scores=[unknown]), encode(items=[job]),
                          encode(items=[]), encode(**job), trial, days=1, check=True)
        self.assertEqual(stats["missing_reason_known"], 1)
        self.assertNotIn("private-upstream-error", self.snapshot.read_text())
        self.assertEqual(json.loads(self.snapshot.read_bytes())["events"][0]["status"], "unknown")

    def test_old_pending_does_not_pin_coverage_or_disappear_on_empty_retry(self):
        created = NOW - 7 * q.DAY + 3_600_000
        job = dict(REMOTE, probe_id=PROBE_IDS[1], state="queued", detail=dict(created=created))
        pages = [encode(channels=[CATALOG]), encode(scores=[dict(ROW, status="unknown", score=None)])]
        empty = encode(items=[])
        self.sync(*pages, encode(items=[job]), *([empty] * 6))
        self.now.return_value = (NOW + 60_000) * 10**6
        self.conn.reset_mock()
        self.sync(*pages, empty, empty)
        windows = [parse_qs(urlsplit(call.args[1]).query) for call in self.conn.request.call_args_list[2:]]
        self.assertEqual([(q.milliseconds(w["from"][0]), q.milliseconds(w["to"][0])) for w in windows],
                         [(created, created + 300_000), (NOW - 900_000, NOW + 60_000)])
        self.now.return_value = (NOW + 120_000) * 10**6
        self.sync(*pages, empty)
        self.now.return_value = (NOW + 960_000) * 10**6
        job.update(state="done", observed_at=NOW + 120_000, valid_until=NOW + 600_000,
                   score=0, pelican=False, fingerprint=False)
        result = self.sync(*pages, encode(items=[job]), empty)
        self.assertEqual((result["inserted"], result["events"]), (1, 1))
        self.now.return_value = (NOW + 1_920_000) * 10**6
        self.assertEqual(self.sync(*pages, empty)["events"], 1)

    def test_trial_detail_and_png_remain_outside_snapshot(self):
        self.mime = "image/png"
        self.http.read.side_effect = [PNG, PNG[:-1], PNG[:-12] + b"broken-image"]
        self.reader.request("images", probe=PROBE_IDS[0])
        for _ in range(2):
            with self.assertRaises(q.Invalid):
                self.reader.request("images", probe=PROBE_IDS[0])
        self.mime = "application/json"
        detail = encode(**ROW, art={"image": False, "missing_image_reason": "not-for-export"})
        trial = encode(completed=1, total=10, estimated_cost=0.25, confirmed_cost=0)
        stats = self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]),
                          encode(items=[ROW]), detail, trial, days=1, check=True)
        self.assertEqual((stats["verified"], stats["missing"], stats["images"]), (1, 1, 0))
        self.assertNotIn("not-for-export", self.snapshot.read_text())
        self.assertNotIn("estimated_cost", self.snapshot.read_text())
        with self.assertRaises(q.Invalid):
            self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[ROW]),
                      detail, encode(completed=0, total=0, estimated_cost=-1, confirmed_cost=0), days=1, check=True)


if __name__ == "__main__":
    unittest.main()
