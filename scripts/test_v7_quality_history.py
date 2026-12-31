"""Synthetic V2 envelopes only. Every transport call is replaced in memory."""
import base64
import contextlib
import io
import decimal
import importlib.util
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import unittest
from urllib.parse import parse_qs, urlsplit
from unittest.mock import Mock, patch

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

    @unittest.skipUnless(os.name == "posix", "Linux tunnel owner check")
    def test_forward_waits_for_peer_owner_and_never_sends_to_unverified_socket(self):
        def peer(uid):
            return io.StringIO(f"  0: 0100007F:105A 0100007F:ABCD 01 0 0 0 {uid}\n")
        self.conn.sock.getsockname.return_value = ("127.0.0.1", 0xabcd)
        self.http.read.return_value = encode(channels=[CATALOG])
        with patch.dict(os.environ, QUALITY_TUNNEL_USER="test-forward"), \
                patch("pwd.getpwnam", return_value=Mock(pw_uid=222)), patch.object(q.time, "sleep"):
            with patch("builtins.open", side_effect=[peer(0), peer(222)]):
                self.assertEqual(self.reader.request("channels")["channels"], [CATALOG])
            self.conn.request.reset_mock()
            with patch("builtins.open", side_effect=lambda *_a, **_kw: peer(333)):
                with self.assertRaisesRegex(q.Invalid, "unverified_forward"):
                    self.reader.request("channels")
                self.conn.request.assert_not_called()

    def test_nested_fingerprint_time_and_watch_transition_on_real_wire_shape(self):
        dual = dict(ROW, state="done", detail=dict(scope="both", policy="continuous",
                    created=NOW-120_000, finished=NOW-55_000, fp={"observed": NOW-115_000}))
        fact = q.observation(dual, q.identity(REMOTE), NOW-q.DAY, NOW, NOW, replay=True)
        self.assertEqual((fact.get("fp_ms"), fact["observed_ms"], fact["available_ms"]),
                         (NOW-115_000, NOW-60_000, NOW-55_000))
        for i, mode in enumerate(("watch", "normal", "normal")):
            self.now.return_value = (NOW+i*60_000)*10**6
            self.sync(encode(channels=[CATALOG]), encode(scores=[dict(ROW, mode=mode, alert=False)]),
                      encode(items=[dual]), replay=True, days=1)
        events = json.loads((self.directory / "replay.json").read_bytes())["events"]
        self.assertEqual([e.get("watch") for e in events if e["scope"] == "state"], [True, False])
        self.assertEqual(len([e for e in events if e["scope"] == "both"]), 1)

    def test_gateway_exchange_reuses_snapshot_without_lab_id_or_extra_polls(self):
        self.mapping.unlink()
        dest = self.directory / "feed"
        dest.mkdir()
        dest.chmod(0o750)
        row = dict(ROW, valid_until="2025-08-12T12:10:00+00:00",
                   pelican="alert", fingerprint="pass", policy_version="pelican-final-v2",
                   rate=1.29, billing=dict(status="ok", effective_rate_multiplier=1.29,
                                           valid_until="2025-08-12T12:10:00+00:00"))
        with patch.dict(os.environ, QUALITY_GATEWAY_DIR=str(dest)):
            self.sync(encode(channels=[dict(CATALOG, name="public")]), encode(scores=[row]),
                      encode(items=[ROW]), replay=True, cohort=True, days=1)
        self.assertEqual(self.conn.request.call_count, 3)
        gateway = dest / "gateway.json"
        self.assertEqual(gateway.stat().st_mode & 0o777, 0o640)
        self.assertNotIn("must-never-appear", gateway.read_text())
        self.assertNotIn("DMIT-", gateway.read_text())
        data = json.loads(gateway.read_bytes())
        self.assertTrue(data["remote_feed"])
        stream, = data["streams"]
        self.assertEqual(stream["credential_revision"], "remote-2")
        self.assertEqual(stream["latest"]["score"], 0)
        self.assertEqual(stream["latest"]["rate"], 1.29)
        self.assertEqual(json.loads((dest / "summary.json").read_bytes())["scores"], [stream["latest"]])
        self.assertNotIn("pool_id", stream["events"][0])
        self.assertNotIn("credential_revision", stream["events"][0])

    def test_cohort_is_separate_from_real_bindings_and_closes_rotated_revision(self):
        with self.assertRaises(q.Invalid):
            self.sync(replay=True, cohort=True, days=1)
        self.mapping.unlink()
        self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[ROW]),
                  replay=True, cohort=True, days=1)
        snapshot = self.directory / "replay.json"
        old = json.loads(snapshot.read_bytes())
        self.assertEqual(old["unmapped"], 1)
        self.assertTrue(old["monitor_cohort"])
        self.assertEqual(len(old["bindings"]), 1)
        binding, = old["bindings"]
        self.assertEqual(binding["pool_id"], "monitor")
        self.assertRegex(binding["account_id"], r"^DMIT-891-[a-f0-9]{6}$")
        self.assertNotIn(b"remote-2", snapshot.read_bytes())
        self.assertNotEqual(binding["channel_id"], REMOTE["channel_id"])
        for i in range(1, 11):
            self.now.return_value = (NOW+i*60_000)*10**6
            info = self.sync(encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[ROW]),
                             replay=True, cohort=True, days=1)
            self.assertEqual((info["inserted"], info["events"]), (0, 1))
        changed = dict(CATALOG, credential_revision="replacement")
        new = dict(ROW, credential_revision="replacement", observed_at=NOW+620_000)
        self.now.return_value = (NOW+660_000)*10**6
        self.sync(encode(channels=[changed]), encode(scores=[new]), encode(items=[new]),
                  replay=True, cohort=True, days=1)
        data = json.loads(snapshot.read_bytes())
        first, second = data["events"]
        self.assertEqual(first["until_ms"], NOW+600_001)
        self.assertEqual(second["from_ms"], first["until_ms"])
        self.assertNotEqual(first["credential_revision"], second["credential_revision"])
        self.assertEqual(len(data["bindings"]), 2)
        self.mapping.write_bytes(encode(bindings=[BINDING]))
        with self.assertRaises(q.Invalid):
            self.sync(replay=True, days=1)
        self.assertEqual(data, json.loads(snapshot.read_bytes()))

    @unittest.skipUnless(hasattr(os, "sendfile") and os.sys.platform.startswith("linux"), "Linux snapshot reuse")
    def test_idle_sync_reuses_events_but_rechecks_roster_retention_and_file_identity(self):
        self.mapping.unlink()
        snapshot = self.directory / "replay.json"
        def run(at, items, **fields):
            self.now.return_value = at * 10**6
            return self.sync(encode(channels=[CATALOG]), encode(scores=[dict(ROW, **fields)]),
                             encode(items=items), replay=True, cohort=True, days=1)
        run(NOW, [ROW])
        first = json.loads(snapshot.read_bytes())
        with patch.object(q, "event_stream", side_effect=lambda *_: iter(())):
            repeated = run(NOW + 60_000, [ROW])
        second = json.loads(snapshot.read_bytes())
        self.assertEqual(first["events"], second["events"])
        self.assertEqual((repeated["inserted"], repeated["duplicates"], repeated["reused"]), (0, 1, 1))
        self.assertGreater(second["synced_ms"], first["synced_ms"])
        snapshot.write_bytes(b"damaged")
        repaired = run(NOW + 120_000, [])
        self.assertEqual((repaired["reused"], repaired["events"]), (0, 1))
        self.assertEqual(json.loads(snapshot.read_bytes())["events"], first["events"])
        with patch.object(q.os, "sendfile", side_effect=OSError("not supported")):
            fallback = run(NOW + 180_000, [])
        self.assertEqual((fallback["reused"], fallback["events"]), (0, 1))
        changed = run(NOW + 240_000, [], alert=True)
        self.assertEqual((changed["reused"], changed["events"]), (0, 2))
        expired = run(NOW + q.DAY, [], alert=True)
        self.assertEqual((expired["reused"], expired["events"]), (0, 1))
        self.assertEqual([r["scope"] for r in json.loads(snapshot.read_bytes())["events"]], ["state"])

    def test_alert_mode_is_not_an_all_clear_even_when_the_flag_is_absent_or_conflicting(self):
        for record in ({"mode": "alert"}, {"mode": "alert", "alert": False}):
            self.assertIs(q.replay_flags(record).get("alert"), True)
        self.assertNotIn("alert", q.replay_flags({"mode": "normal"}))
        self.assertEqual(q.replay_flags({}), {})

    def test_failed_snapshot_rename_preserves_last_published_generation_and_recovers(self):
        page = (encode(channels=[CATALOG]), encode(scores=[ROW]), encode(items=[ROW]))
        self.sync(*page, replay=True, days=1)
        before = (self.directory / "replay.json").read_bytes()
        def publication():
            with contextlib.closing(sqlite3.connect(self.directory / "replay.sqlite")) as db:
                return db.execute("SELECT synced,generation FROM publication WHERE id=1").fetchone()
        stamp = publication()
        self.now.return_value = (NOW+60_000)*10**6
        with patch.object(q.os, "replace", side_effect=OSError()), self.assertRaises(OSError):
            self.sync(*page, replay=True, days=1)
        self.assertEqual((self.directory / "replay.json").read_bytes(), before)
        self.assertEqual(publication(), stamp)
        self.assertFalse(list(self.directory.glob(".history-*")))
        info = self.sync(*page, replay=True, days=1)
        self.assertEqual(info["events"], 1)
        self.assertEqual(publication(), (info["synced_ms"], stamp[1]+1))

    def test_extend_replay_horizon_only_fetches_missing_prefix_and_overlap(self):
        replies = [encode(channels=[CATALOG]), encode(scores=[ROW])]
        self.sync(*replies, encode(items=[ROW]), replay=True, days=1)
        self.conn.reset_mock()
        self.now.return_value = (NOW+60_000)*10**6
        self.sync(*replies, encode(items=[]), encode(items=[]), encode(items=[ROW]), replay=True, days=3)
        windows = [parse_qs(urlsplit(c.args[1]).query) for c in self.conn.request.call_args_list[2:]]
        edges = [(q.milliseconds(w["from"][0]), q.milliseconds(w["to"][0])) for w in windows]
        self.assertEqual(edges[0][0], NOW+60001-3*q.DAY)
        self.assertEqual(edges[1][1], NOW+1-q.DAY)
        self.assertEqual(edges[-1], (NOW+1-q.OVERLAP, NOW+60001))

    def test_replay_independent_jobs_and_timestamped_batch_flags(self):
        sample = json.loads((Path(__file__).parent / "testdata" / "dmit_quality_sample.json").read_bytes())
        now = q.milliseconds(sample["as_of"])
        self.now.return_value = now * 10**6
        row = dict(sample["batch_response"]["scores"][0], **REMOTE, alert=True, mode="review")
        dual = dict(REMOTE, probe_id=row["probe_id"], state="done", score=1, pelican="pass",
                    fingerprint="alert", observed_at=row["observed_at"], valid_until=row["valid_until"],
                    detail=dict(scope="both", policy="continuous", finished=now - 1_250_000))
        fp = dict(REMOTE, probe_id=row["fingerprint_probe_id"], state="done", fingerprint="pass",
                  observed_at=None, score=None, detail=dict(scope="fp", finished=now - 60_000))
        catalog = encode(channels=[CATALOG])
        snapshot = self.directory / "replay.json"
        self.snapshot.write_bytes(b"untouched")
        self.sync(catalog, encode(scores=[row]), encode(items=[fp, dual]), replay=True, days=1)
        data = json.loads(snapshot.read_bytes())
        self.assertEqual(data["schema_version"], 3)
        first, second, state = data["events"]
        self.assertEqual((first["scope"], first["x"], first["fingerprint"], first["policy_version"]),
                         ("both", 100, False, "pelican-final-v2"))
        self.assertEqual(first["valid_until_ms"], q.milliseconds(row["valid_until"]))
        self.assertEqual((second["scope"], second["probe_id"], second["fingerprint"]),
                         ("fp", fp["probe_id"], True))
        self.assertNotIn("x", second)
        self.assertNotIn("alert", first)
        self.assertEqual((state["scope"], state["observed_ms"], state["for_probe_id"],
                          state["review"], state["alert"]), ("state", now, dual["probe_id"], True, True))
        self.now.return_value = (now + 60_000) * 10**6
        self.sync(catalog, encode(scores=[row]), encode(items=[fp]), replay=True, days=1)
        self.assertEqual(json.loads(snapshot.read_bytes())["events"], data["events"])
        self.now.return_value = (now + 120_000) * 10**6
        cleared = dict(row, alert=False, mode="normal")
        self.sync(catalog, encode(scores=[cleared]), encode(items=[]), replay=True, days=1)
        later = json.loads(snapshot.read_bytes())["events"]
        self.assertEqual(later[:-1], data["events"])
        self.assertEqual((later[-1]["alert"], later[-1]["review"], later[-1]["observed_ms"]),
                         (False, False, now + 120_000))
        self.assertNotIn("x", later[-1])
        self.assertEqual(self.snapshot.read_bytes(), b"untouched")
        self.assertFalse((self.directory / "history.sqlite").exists())
        self.assertTrue((self.directory / "replay.sqlite").exists())
        self.assertNotIn(b"billing", snapshot.read_bytes())

    def test_replay_independent_zero_legacy_expiry_and_retest(self):
        zero = dict(ROW, policy_version="pelican-final-v2", fingerprint="pass", mode="alert",
                    alert=True, status="ok", pelican="alert", observed_at=NOW - 360_000)
        retest = dict(zero, probe_id=PROBE_IDS[1], observed_at=NOW - 60_000)
        legacy = dict(ROW, score=0.8, observed_at=NOW - 3_600_000, valid_until=NOW - 900_000,
                      probe_id=PROBE_IDS[2], pelican="pass", policy_version="pelican80-fp20-v1")
        self.sync(encode(channels=[CATALOG]), encode(scores=[retest]), encode(items=[retest, zero, legacy]),
                  replay=True, days=1)
        events = json.loads((self.directory / "replay.json").read_bytes())["events"]
        self.assertEqual([e.get("x") for e in events], [80, 0, 0, None])
        self.assertTrue(events[1]["alert"])
        self.assertTrue(events[1]["fingerprint"])
        self.assertEqual(events[2]["observed_ms"] - events[1]["observed_ms"], 300_000)
        for extra in (dict(status="stale"), dict(score=None), dict(score=True), dict(score=0.2),
                      dict(valid_until=zero["observed_at"]), dict(pelican="pass"), dict(pelican="unknown"),
                      dict(pelican=None), dict(policy_version="not-supported")):
            fact = q.observation(q.decode(encode(**dict(zero, **extra))), q.identity(REMOTE),
                                 NOW - q.DAY, NOW, NOW, replay=True)
            self.assertNotIn("x", fact)
            self.assertEqual(fact["status"], "stale" if extra.get("status") == "stale" else "unknown")

    def test_replay_preserves_component_times_and_rejects_unrelated_fp(self):
        dual = dict(ROW, policy_version="pelican-final-v2", pelican_at=NOW-50_000,
                    fingerprint_at=NOW-65_000, fingerprint_probe_id=ROW["probe_id"])
        fact = q.observation(dual, q.identity(REMOTE), NOW-q.DAY, NOW, NOW, replay=True)
        self.assertEqual((fact["observed_ms"], fact["fp_ms"]), (NOW-50_000, NOW-65_000))
        dual.update(fingerprint_probe_id=PROBE_IDS[1], fingerprint_at=NOW-5_000)
        other = q.observation(dual, q.identity(REMOTE), NOW-q.DAY, NOW, NOW, replay=True)
        self.assertNotIn("fp_ms", other)
        self.assertNotIn("fingerprint", other)
        self.assertEqual(other["x"], 0)

    def test_replay_night_and_regular_intervals_do_not_trigger_gap_reads(self):
        now = q.milliseconds("2026-12-30T10:22:00+08:00")
        self.now.return_value = now * 10**6
        times = ["01:50", "09:00", "09:10", "09:20", "09:30"]
        jobs = []
        for i, clock in enumerate(times):
            at = q.milliseconds(f"2026-12-30T{clock}:00+08:00")
            jobs.append(dict(ROW, observed_at=at, valid_until=at+2_700_000, probe_id=PROBE_IDS[i],
                             detail=dict(scope="fp" if i in (2, 3) else "both")))
        row = dict(jobs[-1], mode="review", alert=True)
        catalog = encode(channels=[CATALOG])
        self.sync(catalog, encode(scores=[row]), encode(items=jobs), replay=True, days=1)
        self.now.return_value = (now + 60_000) * 10**6
        self.conn.reset_mock()
        stats = self.sync(catalog, encode(scores=[row]), encode(items=[]), replay=True, days=1)
        self.assertEqual((stats["inserted"], self.conn.request.call_count), (0, 3))
        self.now.return_value = (now + 120_000) * 10**6
        updated = dict(row, probe_id=PROBE_IDS[5], observed_at=now + 90_000, valid_until=now + 900_000)
        self.sync(catalog, encode(scores=[updated]), encode(items=[updated]), replay=True, days=1)
        states = [e for e in json.loads((self.directory / "replay.json").read_bytes())["events"]
                  if e["scope"] == "state"]
        self.assertEqual([e["for_probe_id"] for e in states], [row["probe_id"], updated["probe_id"]])

    def test_replay_retries_roster_mismatch_once_and_never_reuses_old_revision(self):
        catalog = encode(channels=[CATALOG])
        latest = encode(channels=[dict(CATALOG, credential_revision="new")])
        batch = encode(scores=[dict(ROW, credential_revision="new")])
        info = self.sync(catalog, batch, latest, batch, replay=True, days=1)
        self.assertEqual(info.get('roster_retry'), 1)
        snapshot = self.directory / "replay.json"
        old = snapshot.read_bytes()
        self.assertEqual(json.loads(old)["events"], [])
        self.assertEqual(self.conn.request.call_count, 4)
        self.conn.reset_mock()
        with self.assertRaisesRegex(q.Invalid, "invalid_batch"):
            self.sync(catalog, batch, catalog, batch, replay=True, days=1)
        self.assertEqual(self.conn.request.call_count, 4)
        self.assertEqual(snapshot.read_bytes(), old)
        self.conn.reset_mock()
        self.http.status = 409
        with self.assertRaisesRegex(q.Invalid, "revision_conflict"):
            self.sync(replay=True, days=1)
        self.assertEqual(self.conn.request.call_count, 2)
        self.assertEqual(snapshot.read_bytes(), old)

    def test_replay_refresh_rolls_back_partial_pages_and_closes_old_stream(self):
        new = dict(ROW, credential_revision="new")
        self.mapping.write_bytes(encode(bindings=[
            dict(BINDING, until_ms=NOW + 30_000),
            dict(BINDING, from_ms=NOW + 30_000, remote_revision="new", credential_revision="local-4")]))
        old_roster = [encode(channels=[CATALOG]), encode(scores=[dict(ROW, alert=True, mode="review")])]
        self.sync(*old_roster, encode(items=[ROW]), replay=True, days=1)
        self.now.return_value = (NOW + 120_000) * 10**6
        new.update(observed_at=NOW + 80_000)
        rogue = dict(ROW, probe_id=PROBE_IDS[2], observed_at=NOW + 15_000)
        missed = dict(REMOTE, credential_revision="new", probe_id=PROBE_IDS[4], state="interrupted",
                      detail=dict(created=NOW + 65_000))
        stats = self.sync(*old_roster, encode(items=[rogue, new]),
                          encode(channels=[dict(CATALOG, credential_revision="new")]),
                          encode(scores=[dict(new, alert=False, mode="normal")]),
                          encode(items=[new, missed]), replay=True, days=1)
        self.assertEqual(stats["unobserved"], 1)
        data = json.loads((self.directory / "replay.json").read_bytes())
        first, old_state, last, new_state = data["events"]
        self.assertEqual((first["credential_revision"], last["credential_revision"]), ("local-3", "local-4"))
        self.assertLessEqual(first["until_ms"], last["from_ms"])
        self.assertTrue(old_state["alert"])
        self.assertFalse(new_state["alert"])
        with contextlib.closing(sqlite3.connect(self.directory / "replay.sqlite")) as db:
            self.assertIsNone(db.execute("SELECT 1 FROM evidence WHERE probe=?", (rogue["probe_id"],)).fetchone())
        self.conn.reset_mock()
        with self.assertRaisesRegex(q.Invalid, "replay_does_not_read_images_or_trial"):
            self.sync(check=True, replay=True)
        self.conn.request.assert_not_called()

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
