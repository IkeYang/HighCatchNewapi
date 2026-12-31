"""Read-only subset of DMIT 1's 2026-12-30 quality.py, without SSH or CLI.

All returned data here is backend-only. See v7_quality_monitor for the public
projection. No connection, prompt or read happens at import time.
"""
import datetime as dt
from decimal import Decimal
import http.client
import json
import math
import re
import time
from types import SimpleNamespace
from urllib.parse import urlencode

from v7_quality_history import PROBE, check_tunnel, network_budget, require, unique_object, validate_png

UTC = dt.timezone.utc
BEIJING = dt.timezone(dt.timedelta(hours=8))


class SourceError(Exception):
    def __init__(self, status):
        self.status = status


def fetch(token, route, *, deadline=None, **params):
    operation, slash, probe = route.partition("/")
    if operation in ("images", "probes"):
        require(PROBE.fullmatch(probe), "invalid_probe")
    else:
        require(not slash and operation in ("channels", "batch", "history"), "invalid_route")
    require(not params or operation == "history" and set(params) <= {"from", "to", "limit"}, "invalid_query")
    require(re.fullmatch(r"[!-~]{1,4096}", token or ""), "invalid_credential")
    now = time.monotonic()
    cutoff = now + 6 if deadline is None else min(now + 6, deadline)
    remaining = cutoff - now
    require(remaining > 0, "deadline")
    # No proxy, redirects, forwarded browser headers, or user-supplied host.
    conn = http.client.HTTPConnection("127.0.0.1", 4186, timeout=remaining)
    path = "/v2/quality/" + route + ("?" + urlencode(params) if params else "")
    image = operation == "images"
    expected = "image/png" if image else "application/json"
    headers = {"Authorization": "Bearer " + token, "Accept": expected, "Accept-Encoding": "identity"}
    body = None
    if operation == "batch":
        body = b"{}"
        headers["Content-Type"] = "application/json"
    try:
        check_tunnel(conn)
        conn.request("GET" if body is None else "POST", path, body=body, headers=headers)
        # HTTP timeouts bound idle time, not the total time spent reading.
        # Keep the original socket even when the server sends Connection: close.
        remaining = cutoff - time.monotonic()
        require(remaining > 0, "deadline")
        with network_budget(SimpleNamespace(active_socket=conn.sock), remaining):
            response = conn.getresponse()
            try:
                if response.status != 200:
                    raise SourceError(response.status)
                require(response.headers.get_content_type() == expected
                        and response.getheader("Content-Encoding", "identity") == "identity", "invalid_content")
                limit = (8 if image else 16) << 20
                raw = response.read(limit + 1)
            finally:
                response.close()
        require(len(raw) <= limit, "oversize")
        if image:
            validate_png(raw)
            require(all(int.from_bytes(raw[i:i+4], "big") <= 8192 for i in (16, 20)), "invalid_png")
            return raw
        data = json.loads(raw.decode("utf-8"), object_pairs_hook=unique_object)
        require(isinstance(data, dict) and data.get("schema_version", 2) == 2
                and not any(data.get(k) for k in ("partial", "truncated", "has_more", "next_cursor")),
                "incomplete_response")
        return data
    finally:
        conn.close()


def timestamp(value):
    require(isinstance(value, str) and re.fullmatch(
        r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)", value), "invalid_time")
    return dt.datetime.fromisoformat(value.replace("Z", "+00:00"))


def fresh(item, now):
    try:
        return item.get("status") == "ok" and timestamp(item["valid_until"]) > now
    except (KeyError, AttributeError, ValueError, TypeError, OverflowError):
        return False


def number(value):
    return type(value) in (float, int) and math.isfinite(value)


def valid(row, now):
    score = row.get("score")
    if not (number(score) and 0 <= score <= 1 and fresh(row, now)):
        return False
    return row.get("policy_version") != "pelican-final-v2" or score in (0, 1)


def effective_rate(row, now):
    bill = row.get("billing") or {}
    rate = row.get("rate")
    if (fresh(bill, now) and bill.get("source", "sub2api.key_billing") == "sub2api.key_billing"
            and number(rate) and rate >= 0
            and number(bill.get("effective_rate_multiplier")) and rate == bill["effective_rate_multiplier"]):
        return rate
    return None


def row_key(row):
    channel, model, revision = row["channel_id"], row["actual_model"], row["credential_revision"]
    require(type(channel) is int and 0 < channel < 2**53 and isinstance(model, str) and model
            and isinstance(revision, str) and revision, "invalid_identity")
    return channel, model, revision


def snapshot(token, sample=None, *, deadline=None):
    if deadline is None:
        deadline = time.monotonic() + 12
    # A roster edit may land between reads. Refresh both, never merge revisions.
    for _ in range(2):
        try:
            if sample is None:
                channels = fetch(token, "channels", deadline=deadline)["channels"]
                batch = fetch(token, "batch", deadline=deadline)
            else:
                channels = sample["channels_response"]["channels"]
                batch = sample["batch_response"]
        except SourceError as exc:
            if exc.status != 409:
                raise
            continue
        require(type(batch.get("schema_version")) is int and batch["schema_version"] == 2, "schema")
        rows = batch["scores"]
        require(isinstance(channels, list) and isinstance(rows, list)
                and all(isinstance(c["actual_models"], list) for c in channels), "invalid_roster")
        expected = [row_key(dict(channel_id=c["channel_id"], actual_model=m,
                                 credential_revision=c["credential_revision"]))
                    for c in channels for m in c["actual_models"]]
        keys = [row_key(r) for r in rows]
        if (len(expected) == len(set(expected)) == len(keys) and set(expected) == set(keys)
                and len(channels) == len({c["channel_id"] for c in channels})):
            return channels, rows
    raise SourceError(409)


def summary(token, *, sample=None):
    channels, rows = snapshot(token, sample)
    now = timestamp(sample["as_of"]) if sample is not None else dt.datetime.now(UTC)
    return summarize(channels, rows, now, sample is not None)


def summarize(channels, rows, now, demo):
    names = {c["channel_id"]: c["name"] for c in channels}
    windows = {r.get("in_monitoring_window") for r in rows}
    n = sum(valid(r, now) for r in rows)
    return {
        "demo": demo, "connected": not demo, "schema_version": 2,
        "as_of": now.astimezone(BEIJING).isoformat(timespec="milliseconds"),
        "channels": len(channels), "combinations": len(rows), "valid_scores": n,
        "unavailable_or_expired": len(rows) - n,
        "open_alerts": sum(r.get("alert") is True or r.get("mode") == "alert" for r in rows),
        "in_progress": sum(bool(r.get("active")) for r in rows),
        "in_monitoring_window": next(iter(windows)) if len(windows) == 1 else None,
        "scores": [dict(r, name=names[r["channel_id"]], score=r["score"] if valid(r, now) else None,
                        rate=effective_rate(r, now)) for r in rows],
    }


def read_interval(token, start, stop, deadline, depth=0):
    # DMIT history is [start, stop), newest first, without a cursor.
    data = fetch(token, "history", deadline=deadline, limit=1500, **{
        "from": start.isoformat(timespec="milliseconds"), "to": stop.isoformat(timespec="milliseconds")})
    require(isinstance(data["items"], list), "invalid_history")
    if len(data["items"]) < 1500:
        yield from data["items"]
        return
    require(depth < 12, "incomplete_history")
    mid = start + (stop - start) / 2
    yield from read_interval(token, start, mid, deadline, depth + 1)
    yield from read_interval(token, mid, stop, deadline, depth + 1)


def amounts(items):
    measured = estimated = judge = Decimal(0)
    count = only = ongoing = skipped = unknown = verified = priced = 0
    for item in items:
        state = item["state"]
        if state in ("running", "queued"):
            ongoing += 1
            continue
        if state == "skipped":
            skipped += 1
            continue
        if state not in ("done", "interrupted"):
            raise ValueError("unknown_state")
        count += 1
        detail = item["detail"]
        only += int(detail.get("scope") == "fp")
        cost = detail.get("cost") or {}
        partial = bool(cost.get("unknown"))
        if number(cost.get("measured")):
            measured += Decimal(str(cost["measured"]))
            verified += 1
            priced += 1
        elif number(cost.get("estimated")):
            estimated += Decimal(str(cost["estimated"]))
            priced += 1
        else:
            partial = True
            if number(cost.get("judge")) and cost["judge"] > 0:
                priced += 1
        if number(cost.get("judge")):
            judge += Decimal(str(cost["judge"]))
        else:
            partial = True
        unknown += int(partial)
    return {"rounds": count, "fp_only": only, "both": count - only, "pending": ongoing, "skipped": skipped,
            "verified_rounds": verified, "incomplete_rounds": unknown, "upstream_verified": float(measured),
            "upstream_estimate_only": float(estimated), "judge_estimate_cny": round(float(judge), 10),
            "known_estimate_cny": round(float(measured + estimated + judge), 8) if priced else None}


def costs(token):
    now = dt.datetime.now(BEIJING)
    start = dt.datetime.combine(now.date(), dt.time(), BEIJING)
    seen = set()

    def unique_records():
        for record in read_interval(token, start, now, time.monotonic() + 12):
            probe = record["probe_id"]
            require(PROBE.fullmatch(probe) and probe not in seen, "invalid_history")
            seen.add(probe)
            yield record

    return {"date": now.date().isoformat(), "until_exclusive": now.isoformat(timespec="milliseconds"),
            "total": amounts(unique_records())}
