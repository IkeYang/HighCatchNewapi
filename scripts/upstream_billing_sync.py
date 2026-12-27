#!/usr/bin/env python3
"""Read New API OpenAI-compatible channels and sync upstream billing snapshots.

The process runs as the New API service user. It never writes channel credentials,
and the output contains only hostnames, channel metadata, and the upstream's
declared billing multiplier fields.
"""
from __future__ import annotations

import json
import os
from pathlib import Path
import sqlite3
import tempfile
import time
import re
import math
import hashlib
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit, urlunsplit
from urllib.request import Request, urlopen

DB = Path(os.environ.get("NEW_API_DB", "/var/lib/new-api/new-api.db"))
OUT = Path(os.environ.get("UPSTREAM_BILLING_SNAPSHOT", "/var/lib/new-api/upstream-billing.json"))
TIMEOUT = float(os.environ.get("UPSTREAM_BILLING_TIMEOUT", "10"))
MAX_BODY = 65536
NAME_RATE = re.compile(r"(?:^|[-_])(?P<rate>0(?:\.\d+)?|1(?:\.0+)?)$")
FALLBACKS = Path(os.environ.get("UPSTREAM_BILLING_FALLBACKS", "/var/lib/new-api/upstream-billing-fallbacks.json"))


def endpoint(base: str) -> str:
    base = base.strip().rstrip("/")
    if not base:
        return ""
    parts = urlsplit(base)
    path = parts.path.rstrip("/")
    if path.endswith("/v1"):
        path += "/sub2api/billing"
    else:
        path += "/v1/sub2api/billing"
    return urlunsplit((parts.scheme, parts.netloc, path, "", ""))


def host_of(url: str) -> str:
    parts = urlsplit(url)
    return parts.netloc


def channels():
    conn = sqlite3.connect(f"file:{DB}?mode=ro", uri=True)
    conn.row_factory = sqlite3.Row
    try:
        return conn.execute(
            "SELECT id, name, base_url, key, status, remark FROM channels "
            "WHERE type = 1 AND status = 1 ORDER BY id"
        ).fetchall()
    finally:
        conn.close()


def probe(row):
    now = int(time.time())
    base = row["base_url"] or ""
    url = endpoint(base)
    result = {
        "channel_id": row["id"],
        "channel_name": row["name"],
        "host": host_of(base),
        "credential_fingerprint": hashlib.sha256(
            (base.strip().rstrip("/") + "\0" + (row["key"] or "")).encode("utf-8")
        ).hexdigest(),
        "status": "failed",
        "checked_at": now,
    }
    if not url or not row["key"]:
        result["error"] = "missing_base_url_or_key"
        return result
    req = Request(url, headers={
        "Accept": "application/json",
        "Authorization": "Bearer " + row["key"],
        "User-Agent": "NewAPI-upstream-billing-sync/1.0",
    })
    try:
        with urlopen(req, timeout=TIMEOUT) as response:
            body = response.read(MAX_BODY + 1)
            result["http_status"] = response.status
            if len(body) > MAX_BODY:
                result["error"] = "response_too_large"
                return result
            if response.status < 200 or response.status >= 300:
                result["error"] = "http_error"
                return result
    except HTTPError as exc:
        result.update({"http_status": exc.code, "error": "http_error"})
        return fallback_from_name(result, row["name"])
    except (URLError, TimeoutError, OSError) as exc:
        result["error"] = type(exc).__name__
        return fallback_from_name(result, row["name"])
    try:
        data = json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError):
        result["error"] = "invalid_json"
        return result
    if data.get("object") != "sub2api.key_billing":
        result["error"] = "unexpected_object"
        return fallback_from_name(result, row["name"])
    allowed = (
        "schema_version", "billing_scope", "group_rate_multiplier", "user_rate_multiplier",
        "resolved_rate_multiplier", "peak_rate_enabled", "peak_start", "peak_end",
        "peak_rate_multiplier", "applied_peak_multiplier", "effective_rate_multiplier",
        "timezone", "observed_at",
    )
    result["status"] = "ok"
    result["billing_source"] = "upstream_api"
    result["billing"] = {key: data[key] for key in allowed if key in data}
    result["fresh_until"] = now + 3600
    return result


def fallback_from_name(result, name):
    """Prefer a verified channel fallback, then a provisional name suffix."""
    try:
        overrides = json.loads(FALLBACKS.read_text(encoding="utf-8"))
        entry = overrides.get("channels", {}).get(str(result["channel_id"]), {})
        value = entry.get("effective_rate_multiplier")
        # Bind to both channel identity and destination; channel edits cannot
        # silently inherit a rate verified for a different upstream.
        if (entry.get("host") == result.get("host") and
                entry.get("channel_name") == name and
                entry.get("credential_fingerprint") and
                entry.get("credential_fingerprint") == result.get("credential_fingerprint") and
                type(value) in (int, float) and math.isfinite(value) and 0 < value <= 100):
            result["status"] = "ok"
            result["billing_source"] = "verified_export_and_bill_fallback"
            result["billing"] = {"effective_rate_multiplier": value, "fallback": True}
            result["fallback_evidence"] = entry.get("evidence", {})
            result["fresh_until"] = int(time.time()) + 3600
            return result
    except (OSError, ValueError, TypeError, AttributeError, KeyError):
        pass
    match = NAME_RATE.search((name or "").strip())
    if not match:
        return result
    value = float(match.group("rate"))
    if not 0 < value <= 1:
        return result
    result["status"] = "ok"
    result["billing_source"] = "name_suffix_fallback"
    result["billing"] = {
        "effective_rate_multiplier": value,
        "fallback": True,
    }
    result["fresh_until"] = int(time.time()) + 1800
    return result


def write_snapshot(rows, source="GET /v1/sub2api/billing"):
    OUT.parent.mkdir(parents=True, exist_ok=True)
    payload = {
        "schema_version": 1,
        "generated_at": int(time.time()),
        "source": source,
        "channels": rows,
    }
    fd, temp = tempfile.mkstemp(prefix=".upstream-billing-", dir=OUT.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            json.dump(payload, handle, ensure_ascii=False, indent=2)
            handle.write("\n")
        os.chmod(temp, 0o600)
        os.replace(temp, OUT)
    finally:
        try:
            os.unlink(temp)
        except FileNotFoundError:
            pass


def main():
    results = [probe(row) for row in channels()]
    write_snapshot(results)
    ok = sum(row["status"] == "ok" for row in results)
    print(json.dumps({"checked": len(results), "ok": ok, "failed": len(results) - ok}))
    return 0 if results and ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
