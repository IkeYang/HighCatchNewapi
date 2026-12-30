"""Offline contract tests. Only the supplied sample and synthetic responses."""
import base64
import copy
import http.client
import json
import socket
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import dmit_quality as q
import v7_quality_monitor as monitor

PNG = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")


class MonitorTests(unittest.TestCase):
    def setUp(self):
        self.sample = json.loads(monitor.SAMPLE.read_text(encoding="utf-8"))
        self.catalog = self.sample["channels_response"]
        self.batch = self.sample["batch_response"]
        self.row = self.batch["scores"][0]
        self.dual = self.row["probe_id"]
        self.fp = self.row["fingerprint_probe_id"]

    def test_demo_is_frozen_explicitly_offline_and_never_fetches(self):
        with patch.object(q, "fetch") as fetch:
            data = monitor.read("/summary", None, self.sample)
            self.assertTrue(data["demo"])
            self.assertFalse(data["connected"])
            row = data["scores"][0]
            self.assertEqual(row["rate"], 0.12)
            self.assertEqual(row["rate_change"]["from"], 0.15)
            self.assertEqual(row["pelican_at"][11:16], "10:01")
            self.assertEqual(row["fingerprint_at"][11:16], "10:21")
            self.assertNotEqual(row["probe_id"], row["fingerprint_probe_id"])
            for path in ("/costs", "/images/" + self.dual, "/probes/" + self.fp):
                with self.assertRaises(q.SourceError):
                    monitor.read(path, None, self.sample)
            fetch.assert_not_called()

    def test_zero_missing_expiry_legacy_and_fingerprint_cannot_replace_dual(self):
        for fields, expected in [
            ({"score": 0, "pelican": "alert", "fingerprint": "pass"}, 0),
            ({"fingerprint": "alert"}, 1),
            ({"score": None}, None),
            ({"score": False}, None),
            ({"score": "1"}, None),
            ({"score": float("nan")}, None),
            ({"status": "missing"}, None),
            ({"status": "stale"}, None),
            ({"valid_until": self.sample["as_of"]}, None),
            ({"valid_until": "2026-12-31T00:00:00"}, None),
            ({"policy_version": "pelican80-fp20-v1", "score": 0.8}, 0.8),
        ]:
            with self.subTest(fields=fields):
                self.batch["scores"] = [dict(self.row, **fields)]
                data = monitor.monitor_summary(None, self.sample)
                self.assertEqual(data["valid_scores"], int(expected is not None))
                self.assertEqual(data["scores"][0]["score"], expected)

    def test_alert_mode_cannot_disappear_from_the_summary_count(self):
        self.row.update(mode="alert", alert=False)
        data = monitor.monitor_summary(None, self.sample)
        self.assertEqual(data["open_alerts"], 1)
        self.assertIs(data["scores"][0]["alert"], True)
        self.assertNotIn("credential_revision", data["scores"][0])

    def test_night_and_open_alert_override_a_pass_without_lowering_it(self):
        fields = dict(alert=True, in_monitoring_window=False, active={"secret": "private"})
        self.row.update(fields)
        data = monitor.monitor_summary(None, self.sample)
        self.assertFalse(data["in_monitoring_window"])
        self.assertEqual((data["open_alerts"], data["in_progress"], data["valid_scores"]), (1, 1, 1))
        self.assertTrue(data["scores"][0]["alert"])
        self.assertNotIn("private", json.dumps(data))
        self.row["status"] = "stale"
        data = monitor.monitor_summary(None, self.sample)
        self.assertEqual((data["open_alerts"], data["valid_scores"]), (1, 0))

    def test_priority_and_field_allowlist(self):
        models = ["ok", "watch", "review", "alert", "missing"]
        self.catalog["channels"][0]["actual_models"] = models
        self.batch["scores"] = [
            dict(self.row, actual_model=m, mode=m, status="missing" if m == "missing" else "ok",
                 alert=m == "alert", reason="private", api_key="private") for m in models]
        data = monitor.monitor_summary(None, self.sample)
        self.assertEqual([r["actual_model"] for r in data["scores"]],
                         ["review", "alert", "missing", "watch", "ok"])
        self.assertEqual((data["channels"], data["combinations"], data["valid_scores"]), (1, 5, 4))
        for key in ("private", "credential_revision", "billing"):
            self.assertNotIn(key, json.dumps(data))

    def test_multiplier_expiry_and_disagreement_are_independent_of_score(self):
        for fields in ({"valid_until": self.sample["as_of"]}, {"status": "missing"}, {"source": "inferred"},
                       {"effective_rate_multiplier": 0.3}, {"effective_rate_multiplier": False}):
            with self.subTest(fields=fields):
                self.batch["scores"] = [dict(self.row, billing=dict(self.row["billing"], **fields))]
                row = monitor.monitor_summary(None, self.sample)["scores"][0]
                self.assertIsNone(row["rate"])
                self.assertEqual(row["score"], 1)

    def test_identity_refreshes_once_on_409_or_mid_read_revision_change(self):
        updated = copy.deepcopy(self.catalog)
        updated["channels"][0].update(credential_revision="new", name="New channel")
        rows = dict(self.batch, scores=[dict(self.row, credential_revision="new", score=0, pelican="alert")])
        for changed in (rows, q.SourceError(409)):
            with patch.object(q, "fetch", side_effect=[self.catalog, changed, updated, rows]) as fetch:
                data = monitor.monitor_summary(None)
                self.assertEqual(data["scores"][0]["name"], "New channel")
                self.assertEqual([call.args[1] for call in fetch.call_args_list],
                                 ["channels", "batch", "channels", "batch"])
        for wrong in (rows, dict(self.batch, scores=[self.row, self.row]),
                      dict(self.batch, scores=[dict(self.row, actual_model="other")])):
            with patch.object(q, "fetch", side_effect=[self.catalog, wrong] * 2):
                with self.assertRaises(q.SourceError) as caught:
                    monitor.monitor_summary(None)
                self.assertEqual(caught.exception.status, 409)

    def test_detail_scope_and_image_gate(self):
        job = dict(probe_id=self.fp, channel_id=self.row["channel_id"], state="done", source="auto", score=1,
                   actual_model=self.row["actual_model"], credential_revision=self.row["credential_revision"],
                   detail=dict(scope="fp", art={"image": True}, private="never-return"))
        with patch.object(q, "fetch", side_effect=[self.catalog, self.batch, job]) as fetch:
            detail = monitor.read("/probes/" + self.fp, None, None)
            self.assertEqual(fetch.call_args.args[1], "probes/" + self.fp)
            self.assertFalse(detail["image"])
            self.assertIsNone(detail["pelican"])
            self.assertNotIn("score", detail)
            self.assertNotIn("never-return", json.dumps(detail))
        with patch.object(q, "fetch", side_effect=[self.catalog, self.batch]) as fetch:
            with self.assertRaises(q.SourceError):
                monitor.read("/images/" + self.fp, None, None)
            self.assertEqual(fetch.call_count, 2)
        job["probe_id"] = self.dual
        job["detail"]["scope"] = "both"
        with patch.object(q, "fetch", side_effect=[self.catalog, self.batch, job]) as fetch:
            detail = monitor.read("/probes/" + self.dual, None, None)
            self.assertEqual(fetch.call_args.args[1], "probes/" + self.dual)
            self.assertIsNone(detail["fingerprint"])
        for response in (PNG, q.SourceError(404)):
            with patch.object(q, "fetch", side_effect=[self.catalog, self.batch, job, response]) as fetch:
                if response == PNG:
                    self.assertEqual(monitor.read("/images/" + self.dual, None, None), PNG)
                else:
                    with self.assertRaises(q.SourceError) as caught:
                        monitor.read("/images/" + self.dual, None, None)
                    self.assertEqual(caught.exception.status, 404)
                    self.assertEqual(detail["pelican"], "pass")
                self.assertEqual(fetch.call_args.args[1], "images/" + self.dual)
        incomplete = dict(job)
        del incomplete["credential_revision"]
        changed = dict(job, detail=dict(job["detail"], rev="old"))
        for invalid in (incomplete, changed):
            with patch.object(q, "fetch", side_effect=[self.catalog, self.batch, invalid]):
                with self.assertRaises(q.SourceError) as caught:
                    monitor.read("/images/" + self.dual, None, None)
                self.assertEqual(caught.exception.status, 409)

    def test_slow_summary_cannot_return_past_the_round_deadline(self):
        # An idle timeout alone cannot stop a slow sequence of small chunks.
        now = [100.0]
        with patch.object(q.time, "monotonic", side_effect=lambda: now[0]), \
                patch.object(q.http.client, "HTTPConnection") as connection:
            conn = connection.return_value
            response = conn.getresponse.return_value
            response.status = 200
            response.headers.get_content_type.return_value = "application/json"
            response.getheader.return_value = "identity"

            def late(_):
                now[0] = 113.0
                return json.dumps(self.catalog).encode()

            response.read.side_effect = late
            with self.assertRaises(ValueError):
                q.fetch("synthetic-fixture", "channels", deadline=112)
            conn.close.assert_called_once()

    def test_detail_roster_retry_and_image_share_one_deadline(self):
        job = dict(probe_id=self.dual, channel_id=self.row["channel_id"], state="done",
                   actual_model=self.row["actual_model"], credential_revision=self.row["credential_revision"],
                   detail=dict(scope="both", art={"image": True}))
        replies = [self.catalog, q.SourceError(409), self.catalog, self.batch, job, PNG]
        with patch.object(q, "fetch", side_effect=replies) as request:
            self.assertEqual(monitor.read("/images/" + self.dual, None, None), PNG)
            self.assertEqual(request.call_count, 6)
            deadlines = [c.kwargs.get("deadline") for c in request.call_args_list]
            self.assertTrue(all(isinstance(limit, (float, int)) for limit in deadlines))
            self.assertEqual(len(set(deadlines)), 1)

    def test_transport_has_fixed_destination_methods_and_no_redirects(self):
        with patch.object(q.http.client, "HTTPConnection") as connection:
            conn = connection.return_value
            response = conn.getresponse.return_value
            response.status = 200
            response.headers.get_content_type.return_value = "application/json"
            response.getheader.return_value = "identity"
            response.read.side_effect = [json.dumps(x).encode() for x in (self.catalog, self.batch)]
            monitor.monitor_summary("synthetic-fixture")
            self.assertEqual([call.args for call in connection.call_args_list], [("127.0.0.1", 4186)] * 2)
            first, second = conn.request.call_args_list
            self.assertEqual(first.args, ("GET", "/v2/quality/channels"))
            self.assertEqual(second.args, ("POST", "/v2/quality/batch"))
            self.assertEqual(second.kwargs["body"], b"{}")
            self.assertNotIn("Origin", second.kwargs["headers"])
            for route in ("probes", "control", "overview", "trial", "../batch", "channels/add", "channels/remove"):
                with self.assertRaises(ValueError):
                    q.fetch("synthetic-fixture", route)
            self.assertEqual(connection.call_count, 2)
            response.status = 302
            with self.assertRaises(q.SourceError):
                monitor.monitor_summary("synthetic-fixture")
            self.assertEqual(connection.call_count, 3)

    def test_image_transport_checks_png_type_and_integrity(self):
        with patch.object(q.http.client, "HTTPConnection") as connection:
            response = connection.return_value.getresponse.return_value
            response.status = 200
            response.headers.get_content_type.return_value = "image/png"
            response.getheader.return_value = "identity"
            response.read.side_effect = [PNG, PNG[:-1], b"<svg/>"]
            self.assertEqual(q.fetch("synthetic-fixture", "images/" + self.dual), PNG)
            for _ in range(2):
                with self.assertRaises(ValueError):
                    q.fetch("synthetic-fixture", "images/" + self.dual)
            response.headers.get_content_type.return_value = "text/html"
            with self.assertRaises(ValueError):
                q.fetch("synthetic-fixture", "images/" + self.dual)

    def test_direct_costs_dont_mix_measured_and_estimated_or_count_pending(self):
        def item(state, **cost):
            return dict(state=state, detail={"cost": cost})
        data = q.amounts([item("done", measured=0.1, estimated=0.2, judge=0.03),
                          item("done", measured=0, estimated=1, judge=0),
                          item("done", estimated=0.05, judge=0), item("running"),
                          item("queued"), item("skipped"), item("interrupted")])
        self.assertEqual((data["upstream_verified"], data["upstream_estimate_only"],
                          data["judge_estimate_cny"], data["known_estimate_cny"]), (0.1, 0.05, 0.03, 0.18))
        self.assertEqual((data["incomplete_rounds"], data["pending"]), (1, 2))
        self.assertIsNone(q.amounts([])["known_estimate_cny"])

    def test_today_history_split_uses_beijing_day_and_rejects_duplicates(self):
        job = {"state": "done", "probe_id": self.fp, "detail": {"cost": {"measured": 0, "judge": 0}}}
        with patch.object(q, "fetch", side_effect=[{"items": [{}] * 1500}, {"items": [job]}, {"items": []}]) as f:
            costs = q.costs(None)
            self.assertEqual(costs["total"]["known_estimate_cny"], 0)
            full, left, right = f.call_args_list
            self.assertTrue(full.kwargs["from"].endswith("T00:00:00.000+08:00"))
            self.assertEqual(left.kwargs["to"], right.kwargs["from"])
        with patch.object(q, "fetch", return_value={"items": [job, job]}):
            with self.assertRaises(ValueError):
                q.costs(None)

    def test_http_handler_sanitizes_failures_and_does_not_reuse_a_batch(self):
        # A socket pair exercises real HTTP parsing and response framing without
        # listening on a port or requiring any credentials.
        server = SimpleNamespace(sample=self.sample, credential=None)
        def request():
            client, peer = socket.socketpair()
            with client, peer:
                client.settimeout(3)
                client.sendall(b"GET /summary HTTP/1.0\r\nHost: monitor\r\n\r\n")
                monitor.Handler(peer, "", server)
                response = http.client.HTTPResponse(client)
                response.begin()
                self.assertIn("no-store", response.getheader("Cache-Control"))
                return response.status, response.read()
        status, body = request()
        self.assertEqual(status, 200)
        self.assertTrue(json.loads(body)["demo"])
        server.credential = 'synthetic-"echo'
        self.catalog["channels"][0]["name"] = server.credential
        self.assertEqual(request(), (502, b""))
        server.sample = None
        for error, expected in [(q.SourceError(401), 403), (q.SourceError(503), 502),
                                (q.SourceError(409), 409), (TimeoutError("private"), 502)]:
            with patch.object(q, "fetch", side_effect=error):
                self.assertEqual(request(), (expected, b""))


if __name__ == "__main__":
    unittest.main()
