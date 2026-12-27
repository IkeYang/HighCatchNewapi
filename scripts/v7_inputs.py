#!/usr/bin/env python3
"""V7 scheduled inputs. Never issue a completion or write to the source DB."""
import datetime
import hashlib
import http.client
import ipaddress
import json
import math
import os
import re
import socket
import sqlite3
import ssl
import sys
import tempfile
import time
from pathlib import Path
from urllib.parse import urlsplit
import importlib.util

# This is the same endpoint builder, key lookup, fallback verifier and atomic
# 0600 snapshot writer as HighCatch. Keep the installed module root-owned.
spec = importlib.util.spec_from_file_location("highcatch_billing", Path(__file__).with_name("upstream_billing_sync.py"))
billing = importlib.util.module_from_spec(spec)
spec.loader.exec_module(billing)


def healthy():
    if Path("/proc/meminfo").is_file():
        available = int(Path("/proc/meminfo").read_text().split("MemAvailable:")[1].split()[0])
        if available < 4 * 1024 * 1024 or os.getloadavg()[0] > .75 * (os.cpu_count() or 1):
            return False
    return True


def fetch(url, token, payload=None):
    # Pin the validated destination for this TCP connection, with original TLS SNI.
    # Never follow redirects or forward credentials through a proxy.
    u = urlsplit(url)
    if (u.scheme != "https" or not u.hostname or u.username is not None or u.password is not None
            or u.port not in (None, 443) or u.fragment or u.query or len(url) > 2048):
        raise ValueError("invalid_url")
    addresses = socket.getaddrinfo(u.hostname, 443, type=socket.SOCK_STREAM)
    if not addresses or any(not ipaddress.ip_address(a[4][0]).is_global for a in addresses):
        raise ValueError("private_target")
    conn = http.client.HTTPSConnection(u.hostname, 443, timeout=6, context=ssl.create_default_context())
    target = sorted(addresses, key=lambda addr: addr[0] != socket.AF_INET)[0][4][0]
    conn._create_connection = lambda address, timeout, source: socket.create_connection((target, 443), timeout, source)
    headers = {"Accept": "application/json", "User-Agent": "NewAPI-upstream-billing-sync/1.0"}
    if not token or not token.strip() or any(ord(c) <= 32 for c in token):
        raise ValueError("missing_credential")
    headers["Authorization"] = "Bearer " + token
    raw = None
    if payload is not None:
        headers["Content-Type"] = "application/json"
        raw = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    try:
        conn.request("GET" if raw is None else "POST", u.path or "/", body=raw, headers=headers)
        response = conn.getresponse()
        if response.status != 200:
            return response.status, None
        cap = billing.MAX_BODY if raw is None else 1048576
        data = response.read(cap + 1)
        if len(data) > cap:
            raise ValueError("oversize")
        return 200, json.loads(data.decode("utf-8"))
    finally:
        conn.close()


def quote(row, cached):
    now = int(time.time())
    base = row["base_url"].strip().rstrip("/")
    fp = hashlib.sha256((base + "\0" + row["key"]).encode("utf-8")).hexdigest()
    record = {"channel_id": row["id"], "channel_name": row["name"], "host": billing.host_of(base),
              "credential_fingerprint": fp, "checked_at": now, "status": "failed", "error": "unavailable"}
    if fp not in cached:
        if not healthy():
            cached[fp] = (0, None)
        else:
            try:
                status, body = fetch(billing.endpoint(base), row["key"])
                if not isinstance(body, dict) or body.get("object") != "sub2api.key_billing":
                    body = None
                cached[fp] = (status, body)
            except (OSError, ValueError, TypeError, http.client.HTTPException):
                cached[fp] = (0, None)
    status, data = cached[fp]
    record["http_status"] = status
    rate = (data or {}).get("effective_rate_multiplier")
    if type(rate) in (float, int) and 0 < rate <= 100 and math.isfinite(rate):
        record.pop("error")
        record.update(status="ok", billing_source="upstream_api", fresh_until=now + 3600,
                      billing={"effective_rate_multiplier": rate})
        return record
    # Keep a name-derived hint out of the native routing cache as well.
    fallback = billing.fallback_from_name(dict(record), row["name"])
    if fallback.get("billing_source") == "verified_export_and_bill_fallback":
        fallback.pop("fallback_evidence", None)
        return fallback
    return record


def rates():
    if not healthy():
        return {"deferred": True}
    rows = billing.channels()
    if len(rows) > 128:
        raise ValueError("oversize")
    shared, result = {}, []
    for row in rows:
        if not row["base_url"] or not row["key"]:
            continue
        try:
            result.append(quote(row, shared))
        except (ValueError, TypeError, UnicodeError, OverflowError):
            continue
    billing.write_snapshot(result)
    return {"checked": len(rows), "unique_requests": len(shared),
            "available": sum(x["status"] == "ok" for x in result),
            "manual_needed": sum(x["status"] != "ok" for x in result)}


def timestamp(raw):
    if type(raw) is int:
        return raw
    date = datetime.datetime.fromisoformat(str(raw).replace("Z", "+00:00"))
    if date.tzinfo is None:
        raise ValueError("timezone_required")
    return int(date.timestamp())


def checked_scores(data, catalog, now):
    scores = data.get("scores") if isinstance(data, dict) else None
    if not isinstance(scores, list) or len(scores) > 2048:
        raise ValueError("invalid_batch")
    result, seen = [], set()
    for item in scores:
        channel, revision, actual = item["channel_id"], item["credential_revision"], item["actual_model"]
        quality, count = item["q_pct"], item["sample_count"]
        observed, until = timestamp(item["observed_at"]), timestamp(item["valid_until"])
        key = (channel, revision, actual)
        if (type(channel) is not int or key in seen or key not in catalog or
                type(quality) not in (int, float) or not 0 <= quality <= 100 or not math.isfinite(quality)
                or type(count) is not int or not 1 <= count <= 100000000
                or observed > now + 30 or not observed < until <= observed + 86400 or until <= now):
            raise ValueError("invalid_score")
        seen.add(key)
        result.append(dict(channel_id=channel, credential_revision=revision, actual_model=actual,
                           q_pct=quality, sample_count=count, observed_at=observed, valid_until=until))
    return result


def quality():
    if not healthy():
        return {"deferred": True}
    endpoint = os.getenv("HC_V7_QUALITY_URL", "")
    if not endpoint:
        return {"configured": False}
    token = (Path(os.environ["CREDENTIALS_DIRECTORY"]) / "quality-token").read_text(encoding="utf-8").strip()
    conn = sqlite3.connect(f"file:{billing.DB}?mode=ro", uri=True, timeout=1)
    try:
        channels = conn.execute("SELECT c.id,c.models,c.model_mapping,p.revision "
                                "FROM channels c JOIN pool_credentials p ON p.channel_id=c.id "
                                "WHERE c.type=1 AND c.status=1 ORDER BY c.id LIMIT 129").fetchall()
    finally:
        conn.close()
    if len(channels) > 128:
        raise ValueError("oversize")
    targets = []
    ids = set()
    for cid, models, mapping, revision in channels:
        remap = json.loads(mapping or "{}")
        actuals = sorted({remap.get(m, m) for m in models.split(",") if m and len(m) <= 128})
        ids.update((cid, revision, m) for m in actuals)
        targets.append(dict(channel_id=cid, credential_revision=revision, actual_models=actuals))
    now = int(time.time())
    status, data = fetch(endpoint, token, {"schema_version": 1, "channels": targets})
    if status != 200:
        raise ValueError("service_unavailable")
    scores = checked_scores(data, ids, now)
    billing.write_snapshot(scores, source="quality_api")
    return {"configured": True, "scores": len(scores)}


def quality_control():
    conn = sqlite3.connect(f"file:{billing.DB}?mode=ro", uri=True, timeout=1)
    try:
        row = conn.execute("SELECT revision,document FROM pool_facts WHERE fact_id=? AND kind=? LIMIT 1",
                           (hashlib.sha256(b'[\"quality_control\"]').hexdigest(), "quality_control")).fetchone()
    finally:
        conn.close()
    if row is None:
        return {"interval_minutes": 5, "enabled": True, "version": 0, "request_id": "", "requested_at": 0}
    revision, raw = row
    if len(raw) > 4096:
        raise ValueError("configuration_invalid")
    obj = json.loads(raw)
    if (type(revision) is not int or type(obj.get("version")) is not int or obj["version"] != revision
            or type(obj.get("enabled")) is not bool or type(obj.get("interval_minutes")) is not int
            or not 5 <= obj["interval_minutes"] <= 360 or type(obj.get("requested_at", 0)) is not int
            or obj.get("requested_at", 0) < 0 or obj.get("requested_at", 0) > int(time.time()) + 30
            or not isinstance(obj.get("request_id", ""), str)
            or obj.get("request_id", "") and not re.fullmatch(r"[a-f0-9-]{36}", obj["request_id"])):
        raise ValueError("configuration_invalid")
    return obj


def write_quality_state(path, state):
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    fd, temp = tempfile.mkstemp(prefix=".quality-refresh-", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            json.dump(state, handle, ensure_ascii=True, separators=(",", ":"))
            handle.write("\n")
            handle.flush()
            os.fsync(handle.fileno())
        os.chmod(temp, 0o600)
        os.replace(temp, path)
    finally:
        try:
            os.unlink(temp)
        except FileNotFoundError:
            pass


def scheduled_quality():
    if not healthy():
        return {"deferred": True}
    control = quality_control()
    out = Path(billing.OUT)
    base = Path(os.getenv("HC_V7_QUALITY_STATE_PATH", out.with_name("quality-refresh-state.json")))
    trigger = Path(os.getenv("HC_V7_QUALITY_TRIGGER_PATH", out.with_name("quality-refresh.request")))
    now = int(time.time())
    state = {"last_attempt_at": 0, "last_success_at": 0, "last_request_id": "", "state": "waiting", "scores": 0, "error": ""}
    if base.exists() and not base.is_symlink() and base.is_file() and base.stat().st_size <= 4096:
        saved = json.loads(base.read_bytes())
        if not isinstance(saved, dict) or type(saved.get("last_attempt_at", 0)) is not int or type(saved.get("last_success_at", 0)) is not int:
            raise ValueError("configuration_invalid")
        state.update(saved)
    request_id = ""
    if trigger.is_symlink() or trigger.exists() and (not trigger.is_file() or trigger.stat().st_size > 96):
        raise ValueError("configuration_invalid")
    if trigger.is_file():
        request_id = trigger.read_text("ascii").strip()
        if not re.fullmatch(r"[a-f0-9-]{36}", request_id):
            raise ValueError("configuration_invalid")
        if state.get("last_request_id") == request_id:
            trigger.unlink(missing_ok=True)
            request_id = ""
        else:
            trigger.unlink()
    requested_at = control.get("requested_at", 0)
    manual = bool(request_id and request_id == control.get("request_id")
                  and type(requested_at) is int and 0 <= now - requested_at < 90)
    last_attempt = state["last_attempt_at"]
    if not last_attempt and out.is_file() and not out.is_symlink() and out.stat().st_size <= 2097152:
        old = json.loads(out.read_bytes())
        if isinstance(old, dict) and type(old.get("generated_at")) is int:
            last_attempt = old["generated_at"]
    if not manual and (not control["enabled"] or now - last_attempt < control["interval_minutes"] * 60):
        return {"skipped": True, "enabled": control["enabled"]}
    state.update(last_attempt_at=now, state="running", error="", version=control["version"])
    if manual:
        state["last_request_id"] = request_id
    write_quality_state(base, state)
    try:
        result = quality()
        if result.get("deferred"):
            state.update(state="skipped", error="service_unavailable")
        elif result.get("configured"):
            state.update(last_success_at=int(time.time()), state="success", scores=result["scores"], error="")
        else:
            state.update(state="failed", error="configuration_invalid")
            raise ValueError("configuration_invalid")
        write_quality_state(base, state)
        return result
    except Exception as exc:
        code = "service_unavailable"
        if isinstance(exc, ValueError) and str(exc) in {"invalid_batch", "invalid_score", "private_target", "configuration_invalid"}:
            code = str(exc)
        state.update(state="failed", error=code)
        write_quality_state(base, state)
        raise


def scheduled_rates():
    if not healthy():
        return {"deferred": True}
    control = quality_control()
    out = Path(billing.OUT)
    base = Path(os.getenv("HC_V7_RATES_STATE_PATH", out.with_name("rates-refresh-state.json")))
    trigger = Path(os.getenv("HC_V7_RATES_TRIGGER_PATH", out.with_name("rates-refresh.request")))
    now = int(time.time())
    state = {"last_attempt_at": 0, "last_success_at": 0, "last_request_id": "", "state": "waiting", "checked": 0, "available": 0, "manual_needed": 0, "error": ""}
    if base.exists() and not base.is_symlink() and base.is_file() and base.stat().st_size <= 4096:
        saved = json.loads(base.read_bytes())
        if not isinstance(saved, dict) or type(saved.get("last_attempt_at", 0)) is not int or type(saved.get("last_success_at", 0)) is not int:
            raise ValueError("configuration_invalid")
        state.update(saved)
    request_id = ""
    if trigger.is_symlink() or trigger.exists() and (not trigger.is_file() or trigger.stat().st_size > 96):
        raise ValueError("configuration_invalid")
    if trigger.is_file():
        request_id = trigger.read_text("ascii").strip()
        if not re.fullmatch(r"[a-f0-9-]{36}", request_id):
            raise ValueError("configuration_invalid")
        trigger.unlink()
    requested_at = control.get("requested_at", 0)
    manual = bool(request_id and request_id == control.get("request_id")
                  and type(requested_at) is int and 0 <= now - requested_at < 90)
    last_attempt = state["last_attempt_at"]
    snapshot = Path(billing.OUT)
    if not last_attempt and snapshot.is_file() and not snapshot.is_symlink() and snapshot.stat().st_size <= 2097152:
        old = json.loads(snapshot.read_bytes())
        if isinstance(old, dict) and type(old.get("generated_at")) is int:
            last_attempt = old["generated_at"]
    if not manual and (not control["enabled"] or now - last_attempt < control["interval_minutes"] * 60):
        return {"skipped": True, "enabled": control["enabled"]}
    state.update(last_attempt_at=now, state="running", error="", version=control["version"])
    if manual:
        state["last_request_id"] = request_id
    write_quality_state(base, state)
    try:
        result = rates()
        if result.get("deferred"):
            state.update(state="skipped", error="service_unavailable")
        else:
            state.update(last_success_at=int(time.time()), state="success", checked=result["checked"],
                         available=result["available"], manual_needed=result["manual_needed"], error="")
        write_quality_state(base, state)
        return result
    except Exception as exc:
        code = "service_unavailable"
        if isinstance(exc, ValueError) and str(exc) in {"oversize", "configuration_invalid"}:
            code = str(exc)
        state.update(state="failed", error=code)
        write_quality_state(base, state)
        raise


if __name__ == "__main__":
    os.umask(0o077)
    try:
        if sys.argv[1:] == ["quality"]:
            out = scheduled_quality()
        elif sys.argv[1:] == ["rates"]:
            out = scheduled_rates()
        else:
            raise ValueError("invalid_mode")
        print(json.dumps(out))
    except Exception as exc:
        print("V7 source unavailable", type(exc).__name__)
        sys.exit(1)
