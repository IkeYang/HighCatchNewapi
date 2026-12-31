#!/usr/bin/env python3
"""Private, read-only DMIT monitor for the V7 desk. See QUALITY_HISTORY.md."""
import argparse
import contextlib
import datetime as dt
from http.server import BaseHTTPRequestHandler
import json
import os
from pathlib import Path
import re
import signal
import socket
import socketserver
import stat
import threading
import time

import dmit_quality as quality
from v7_quality_history import PROBE, read_credential, require

SAMPLE = Path(__file__).with_name("testdata") / "dmit_quality_sample.json"
POLICIES = ("pelican-final-v2", "pelican80-fp20-v1", "continuous")
OUTCOMES = ("pass", "alert", "unknown")


def choice(value, allowed, fallback=None):
    return value if value in allowed else fallback


def iso(value):
    try:
        if type(value) is int:
            value = dt.datetime.fromtimestamp(value / 1000, tz=quality.UTC)
        else:
            value = quality.timestamp(value)
        return value.astimezone(quality.BEIJING).isoformat(timespec="milliseconds")
    except (TypeError, ValueError, OverflowError, OSError):
        return None


def rate_change(event, now):
    if not isinstance(event, dict) or not all(
            quality.number(event.get(k)) and event[k] >= 0 for k in ("from", "to")):
        return None
    stamp = iso(event.get("observed_at"))
    if not stamp or not now - dt.timedelta(days=1) <= quality.timestamp(stamp) <= now:
        return None
    return {"from": event["from"], "to": event["to"], "observed_at": stamp,
            "direction": choice(event.get("direction"), ("up", "down"))}


def public_row(row, now):
    # Never serialize entire upstream objects (including active, billing, or detail).
    require(isinstance(row["name"], str) and len(row["name"]) <= 512
            and len(row["actual_model"]) <= 512, "invalid_name")
    window = row.get("in_monitoring_window")
    out = {key: row[key] for key in ("channel_id", "name", "actual_model", "score", "rate")}
    out.update(status=choice(row.get("status"), ("ok", "missing", "stale"), "unknown"),
               mode=choice(row.get("mode"), ("normal", "alert", "review", "watch"), "unknown"),
               policy_version=choice(row.get("policy_version"), POLICIES),
               active=bool(row.get("active")), alert=row.get("alert") is True or row.get("mode") == "alert",
               in_monitoring_window=window if type(window) is bool else None,
               rate_change=rate_change(row.get("rate_change"), now),
               rate_valid_until=iso(row["billing"]["valid_until"]) if row["rate"] is not None else None)
    for key in ("valid_until", "fingerprint_at", "pelican_at", "next_fingerprint_at", "next_pelican_at"):
        out[key] = iso(row.get(key))
    for key in ("fingerprint", "pelican"):
        out[key] = choice(row.get(key), OUTCOMES, "unknown")
    for key in ("probe_id", "fingerprint_probe_id"):
        probe = row.get(key)
        out[key] = probe if isinstance(probe, str) and PROBE.fullmatch(probe) else None
    return out


def priority(row):
    if row["mode"] == "review":
        return 0
    if row["alert"] or row["mode"] == "alert" or row["score"] == 0:
        return 1
    if row["mode"] == "watch" or row["fingerprint"] == "alert" or row["score"] is None:
        return 2
    return 3


def monitor_summary(token, sample=None):
    summary = quality.summary(token, sample=sample)
    now = quality.timestamp(summary["as_of"])
    rows = [public_row(row, now) for row in summary["scores"]]
    rows.sort(key=lambda r: (priority(r), r["name"], r["channel_id"], r["actual_model"]))
    summary["scores"] = rows
    if type(summary["in_monitoring_window"]) is not bool:
        summary["in_monitoring_window"] = None
    return summary


def current_probe(token, probe, image):
    # Re-check current membership before exposing any detail or PNG. A browser
    # cannot use a guessed UUID to query old or unrelated credentials.
    deadline = time.monotonic() + 12
    _, rows = quality.snapshot(token, deadline=deadline)
    matches = [row for row in rows if probe in (row.get("probe_id"), row.get("fingerprint_probe_id"))]
    if len(matches) != 1:
        raise quality.SourceError(409)
    row = matches[0]
    dual = probe == row.get("probe_id")
    if image and not dual:
        raise quality.SourceError(404)
    job = quality.fetch(token, "probes/" + probe, deadline=deadline)
    detail = job["detail"]
    fields = ("probe_id", "channel_id", "actual_model", "credential_revision")
    for key, alias, expected in zip(fields, ("id", "cid", "model", "rev"), (probe, *quality.row_key(row))):
        values = [obj[k] for obj, k in ((job, key), (detail, alias)) if k in obj]
        if not values or any(type(v) is not type(expected) or v != expected for v in values):
            raise quality.SourceError(409)
    scope = detail.get("scope") or ("both" if dual else "fp")
    require(scope in ("fp", "both"), "wrong_scope")
    has_image = dual and scope == "both" and (detail.get("art") or {}).get("image") is True
    if image:
        if not has_image:
            raise quality.SourceError(404)
        return quality.fetch(token, "images/" + probe, deadline=deadline)
    # A later standalone fingerprint must not be shown as the fingerprint of an
    # older dual test. Only use fallbacks belonging to this exact probe.
    fp = row.get("fingerprint") if probe == row.get("fingerprint_probe_id") else None
    pelican = job.get("pelican", row.get("pelican") if dual else None)
    return {
        "probe_id": probe, "scope": scope, "image": has_image,
        "state": choice(job.get("state"), ("queued", "running", "done", "interrupted", "skipped"), "unknown"),
        "source": choice(job.get("source"), ("auto", "manual", "api"), "unknown"),
        "created": iso(detail.get("created")), "finished": iso(detail.get("finished")),
        "policy_version": choice(job.get("policy_version") or detail.get("policy"), POLICIES),
        "pelican": choice(pelican, OUTCOMES) if scope == "both" else None,
        "fingerprint": choice(job.get("fingerprint", fp), OUTCOMES),
    }


def read(path, token, sample):
    if path == "/summary":
        folder = os.getenv("QUALITY_GATEWAY_DIR")
        if folder and sample is None:
            # Never fall back to another batch request per browser.
            path = Path(folder) / "summary.json"
            require(not path.is_symlink() and path.stat().st_size <= 4 << 20, "bad_snapshot")
            data = json.loads(path.read_bytes())
            now = dt.datetime.now(quality.UTC)
            age = (now - quality.timestamp(data["as_of"])).total_seconds()
            data["connected"] = 0 <= age <= 180
            for row in data["scores"]:
                if not quality.valid(row, now):
                    row["score"] = None
                    if row["status"] == "ok":
                        row["status"] = "stale"
                if row.get("rate") is not None and quality.timestamp(row["rate_valid_until"]) <= now:
                    row["rate"] = None
            data["valid_scores"] = sum(r["score"] is not None for r in data["scores"])
            data["unavailable_or_expired"] = len(data["scores"]) - data["valid_scores"]
            return data
        return monitor_summary(token, sample)
    if sample is None:
        if path == "/costs":
            return quality.costs(token)
        match = re.fullmatch(r"/(probes|images)/(" + PROBE.pattern + ")", path)
        if match:
            return current_probe(token, match[2], match[1] == "images")
    raise quality.SourceError(404)


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass  # No request or upstream text in logs.

    def do_GET(self):
        try:
            result = read(self.path, self.server.credential, self.server.sample)
            if isinstance(result, bytes):
                content, body = "image/png", result
            else:
                content = "application/json"
                body = json.dumps(result, allow_nan=False, ensure_ascii=False).encode()
            if self.server.credential:
                escaped = json.dumps(self.server.credential)[1:-1].encode()
                require(self.server.credential.encode() not in body and escaped not in body, "invalid_response")
        except quality.SourceError as exc:
            status = {401: 403, 403: 403, 404: 404, 409: 409}.get(exc.status, 502)
            self.respond(status)
        except Exception:
            # Do not echo any credential, exception detail, or untrusted source data.
            self.respond(502)
        else:
            self.respond(200, content, body)

    def respond(self, status, content="application/json", body=b""):
        self.send_response(status)
        self.send_header("Content-Type", content)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "private, no-store")
        self.end_headers()
        self.wfile.write(body)


class MonitorServer(socketserver.ThreadingMixIn, getattr(socketserver, "UnixStreamServer", socketserver.TCPServer)):
    daemon_threads = True

    def __init__(self, path, credential, sample):
        self.credential = credential
        self.sample = sample
        self.slots = threading.BoundedSemaphore(4)
        if not hasattr(socketserver, "UnixStreamServer"):
            raise RuntimeError("Unix sockets required")
        super().__init__(str(path), Handler, bind_and_activate=path is not None)
        if path is None:
            self.socket.close()
            self.socket = socket.socket(fileno=3)
            require(self.socket.family == socket.AF_UNIX and self.socket.type == socket.SOCK_STREAM
                    and self.socket.getsockopt(socket.SOL_SOCKET, socket.SO_ACCEPTCONN), "invalid_listener")

    def process_request(self, request, client_address):
        if not self.slots.acquire(blocking=False):
            self.shutdown_request(request)
            return
        request.settimeout(15)
        super().process_request(request, client_address)

    def process_request_thread(self, request, client_address):
        try:
            super().process_request_thread(request, client_address)
        finally:
            self.slots.release()

    def handle_error(self, *_):
        pass  # A closed browser connection must not generate a traceback.


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--demo", action="store_true", help="仅使用随包冻结样例，禁用外部读取")
    parser.add_argument("--socket", type=Path, help="私有目录内的绝对路径")
    parser.add_argument("--systemd", action="store_true", help="Receive a single private Unix listener from systemd")
    args = parser.parse_args()
    sample, credential = None, None
    if args.demo:
        sample = json.loads(SAMPLE.read_text(encoding="utf-8"))
        if args.socket is None:
            print("离线演示 · 虚构数据")
            print(json.dumps(monitor_summary(None, sample), ensure_ascii=False, indent=2))
            return
    else:
        credential = read_credential()
        if not re.fullmatch(r"[!-~]{1,4096}", credential or ""):
            parser.error("请单独向读取进程安全注入只读凭据。")
    path = args.socket
    if args.systemd:
        if (path or args.demo or os.getenv("LISTEN_FDS") != "1"
                or os.getenv("LISTEN_PID") != str(os.getpid())):
            parser.error("需要唯一的 systemd 私有套接字")
        with MonitorServer(None, credential, None) as server:
            server.serve_forever()
        return
    if not path or not path.is_absolute() or not path.parent.is_dir():
        parser.error("请指定已创建的私有目录内的套接字绝对路径。")
    directory = path.parent.stat()
    if (directory.st_uid != os.getuid() or stat.S_IMODE(directory.st_mode) != 0o700
            or os.path.lexists(path)):
        parser.error("请检查目录归属、0700 权限及套接字是否已存在。")
    os.umask(0o177)
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    with MonitorServer(path, credential, sample) as server:
        try:
            with contextlib.suppress(KeyboardInterrupt):
                server.serve_forever()
        finally:
            path.unlink(missing_ok=True)


if __name__ == "__main__":
    main()
