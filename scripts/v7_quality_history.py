#!/usr/bin/env python3
"""One authorized, read-only V2 sync. See QUALITY_HISTORY.md for the wire contract."""
import argparse
import contextlib
import datetime as dt
import decimal
import getpass
import heapq
import http.client
import json
import math
import os
from pathlib import Path
import re
import socket
import sqlite3
import stat
import tempfile
import threading
import time
import uuid
from urllib.parse import urlencode
import warnings
import zlib

DAY = 86_400_000
OVERLAP = 15 * 60_000
MAX_FILE = 64 << 20
ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9_./:+@-]{0,127}")
PROBE = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}")
SCORES = {0: 0, decimal.Decimal("0.2"): 20, decimal.Decimal("0.8"): 80, 1: 100}


class Invalid(ValueError):
    """Only constant, safe-to-log reasons are passed to this exception."""


def read_credential():
    # systemd mounts a private, read-only credential only in reader services.
    directory = os.environ.get("CREDENTIALS_DIRECTORY")
    if directory:
        return (Path(directory) / "quality.read").read_text(encoding="ascii").strip()
    return os.environ.pop("QUALITY_READ_TOKEN", "")


def check_tunnel(conn):
    """Check the connected peer, not an earlier listener that may have gone away."""
    user = os.environ.get("QUALITY_TUNNEL_USER")
    if not user:
        return
    import pwd
    uid = pwd.getpwnam(user).pw_uid
    conn.connect()
    client = "0100007F:%04X" % conn.sock.getsockname()[1]
    # connect() can complete while the peer is still in the accept queue.
    # Wait only on that same socket and never send a header before ownership
    # is confirmed. A different listener cannot inherit this connection.
    for delay in (0, .01, .04, .12):
        if delay:
            time.sleep(delay)
        with open("/proc/net/tcp", encoding="ascii") as table:
            for line in table:
                parts = line.split()
                if parts[1:4] == ["0100007F:105A", client, "01"] and int(parts[7]) == uid:
                    return
    raise Invalid("unverified_forward")


def require(ok, reason):
    if not ok:
        raise Invalid(reason)


def unique_object(pairs):
    result = dict(pairs)
    require(len(result) == len(pairs), "duplicate_json_key")
    return result


def decode(raw, require_schema=True):
    obj = json.loads(raw.decode("utf-8"), object_pairs_hook=unique_object, parse_float=decimal.Decimal)
    require(isinstance(obj, dict), "unexpected_schema")
    if "schema_version" in obj:
        require(type(obj["schema_version"]) is int and obj["schema_version"] == 2, "unexpected_schema")
    else:
        require(not require_schema, "unexpected_schema")
    return obj


def validate_png(raw):
    require(raw.startswith(b"\x89PNG\r\n\x1a\n"), "invalid_png")
    pos, data = 8, False
    while pos + 12 <= len(raw):
        n = int.from_bytes(raw[pos:pos + 4], "big")
        end = pos + 8 + n
        tag = raw[pos + 4:pos + 8]
        require(end + 4 <= len(raw) and zlib.crc32(raw[pos + 4:end])
                == int.from_bytes(raw[end:end + 4], "big"), "invalid_png")
        if pos == 8:
            require(tag == b"IHDR" and n == 13 and all(
                int.from_bytes(raw[i:i + 4], "big") for i in (16, 20)), "invalid_png")
        elif tag == b"IDAT":
            data |= n > 0
        elif tag == b"IEND":
            require(data and n == 0 and end + 4 == len(raw), "invalid_png")
            return
        pos = end + 4
    raise Invalid("invalid_png")


class Reader:
    deadline = math.inf
    active_socket = None

    def __init__(self, token):
        require(re.fullmatch(r"[!-~]{1,4096}", token or ""), "missing_or_invalid_token")
        self._token = token

    def request(self, operation, query=None, probe=None):
        # No configurable destination, proxy, redirect, arbitrary path or request body.
        path = "/v2/quality/"
        if operation in ("probes", "images"):
            require(isinstance(probe, str) and PROBE.fullmatch(probe), "invalid_probe")
            path += operation + "/" + probe
        else:
            require(operation in ("channels", "batch", "history", "trial"), "invalid_operation")
            path += operation
        if query:
            require(operation == "history", "invalid_operation")
            allowed = {"channel_id", "actual_model", "kind", "limit", "from", "to", "credential_revision"}
            require(set(query) <= allowed, "invalid_query")
            limit = query.get("limit")
            require(limit is None or type(limit) is int and 1 <= limit <= 1500, "invalid_query")
            for field in ("from", "to"):
                value = query.get(field)
                require(value is None or isinstance(value, str) and len(value) <= 40, "invalid_query")
            path += "?" + urlencode(query)
        image = operation == "images"
        headers = {"Authorization": "Bearer " + self._token, "Accept": "image/png" if image else "application/json"}
        body = None
        if operation == "batch":
            body, headers["Content-Type"] = b"{}", "application/json"
        remaining = self.deadline - time.monotonic()
        require(remaining > 0, "sync_timeout")
        conn = http.client.HTTPConnection("127.0.0.1", 4186, timeout=min(6, remaining))
        try:
            check_tunnel(conn)
            conn.request("GET" if body is None else "POST", path, body=body, headers=headers)
            self.active_socket = conn.sock
            require(time.monotonic() < self.deadline, "sync_timeout")
            response = conn.getresponse()
            require(response.status != 409, "revision_conflict")
            require(response.status == 200, "authorization_failed" if response.status in (401, 403)
                    else "read_failed")
            require(response.getheader("Content-Type", "").split(";")[0].strip().lower() == headers["Accept"]
                    and response.getheader("Content-Encoding", "identity") == "identity", "unexpected_response")
            cap = (8 if image else 4) << 20
            raw = response.read(cap + 1)
            require(time.monotonic() < self.deadline, "sync_timeout")
            require(len(raw) <= cap, "oversize")
            if image:
                return validate_png(raw)
            return decode(raw, require_schema=operation == "batch")
        finally:
            self.active_socket = None
            conn.close()


@contextlib.contextmanager
def network_budget(reader, seconds):
    # A socket timeout limits idle time only. Interrupt a trickling response
    # at the round deadline too, with one timer shared by all requests.
    def interrupt():
        sock = getattr(reader, "active_socket", None)
        if sock is not None:
            with contextlib.suppress(OSError):
                sock.shutdown(socket.SHUT_RDWR)

    reader.deadline = time.monotonic() + seconds
    timer = threading.Timer(seconds, interrupt)
    timer.start()
    try:
        yield
        require(time.monotonic() < reader.deadline, "sync_timeout")
    finally:
        timer.cancel()
        timer.join()
        reader.deadline = math.inf


def milliseconds(value):
    if type(value) is int:
        stamp = value * 1000 if value < 10**10 else value
    else:
        require(isinstance(value, str) and re.fullmatch(
            r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,6})?(?:Z|[+-]\d\d:\d\d)", value), "invalid_time")
        instant = dt.datetime.fromisoformat(value.replace("Z", "+00:00"))
        stamp = (instant - dt.datetime(1970, 1, 1, tzinfo=dt.timezone.utc)) // dt.timedelta(milliseconds=1)
    require(10**12 <= stamp < 10**13, "invalid_time")
    return stamp


def rfc3339(stamp):
    return dt.datetime.fromtimestamp(stamp / 1000, dt.timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def valid_model(model):
    return (isinstance(model, str) and 0 < len(model.encode()) <= 128 and model.strip() == model
            and model != "*" and not any(c in model for c in "\x00\r\n,"))


def identity(row):
    channel, actual, rev = row["channel_id"], row["actual_model"], row["credential_revision"]
    require(type(channel) is int and 0 < channel < 2**53 and valid_model(actual)
            and isinstance(rev, str) and ID.fullmatch(rev), "invalid_identity")
    return channel, actual, rev


def bindings(raw):
    result = {}
    periods = {}
    links = {}
    accounts = {}
    rows = decode(raw)["bindings"]
    require(isinstance(rows, list) and len(rows) <= 2048, "invalid_bindings")
    for row in rows:
        account = row.pop("remote_account_id", None)
        require(account is None or isinstance(account, str) and ID.fullmatch(account), "invalid_mapping")
        require(set(row) == {"pool_id", "channel_id", "account_id", "model", "actual_model",
                             "credential_revision", "binding_version", "from_ms", "until_ms",
                             "remote_channel_id", "remote_revision"}, "invalid_mapping")
        channel, actual, revision = identity(row)
        pool, model, generation = row["pool_id"], row["model"], row["binding_version"]
        start, end = row["from_ms"], row["until_ms"]
        require(pool in ("R", "F", "K") and valid_model(model) and len(revision) <= 40
                and isinstance(generation, str) and re.fullmatch(r"[1-9]\d{0,18}", generation, re.ASCII)
                and int(generation) <= 2**63 - 1
                and isinstance(row["account_id"], str) and ID.fullmatch(row["account_id"])
                and type(start) is int and 10**12 <= start < 10**13 and type(end) is int
                and (end == 0 or start < end < 10**13), "invalid_mapping")
        remote = identity(dict(channel_id=row.pop("remote_channel_id"), actual_model=actual,
                               credential_revision=row.pop("remote_revision")))
        # Reusing a local credential for another remote identity would join unrelated probe streams.
        link = (row["account_id"], remote)
        require(links.setdefault((channel, actual, revision), link) == link, "ambiguous_mapping")
        require(accounts.setdefault(remote, account) == account, "ambiguous_mapping")
        # Never count one remote lane twice for a pool/model or join overlapping credentials.
        for key in ((pool, model, channel), (pool, model, remote)):
            periods.setdefault(key, []).append((start, end or 10**13))
        result.setdefault(remote, []).append(row)
    for spans in periods.values():
        spans.sort()
        require(all(b <= c for (_, b), (c, _) in zip(spans, spans[1:])), "ambiguous_mapping")
    return result, accounts


def job_detail(row, key):
    require(identity(row) == key, "identity_mismatch")
    probe = row["probe_id"]
    require(isinstance(probe, str) and PROBE.fullmatch(probe), "invalid_probe")
    detail = row.get("detail") or {}
    require(isinstance(detail, dict), "invalid_detail")
    for name, value in zip(("cid", "model", "rev", "id", "state"), (*key, probe, row.get("state"))):
        require(name not in detail or (type(detail[name]) is type(value) and detail[name] == value),
                "identity_mismatch")
    return detail


def replay_flags(row):
    # Lack of a historic flag must not be interpreted as an all-clear.
    flags = {k: row[k] for k in ("alert", "in_monitoring_window") if type(row.get(k)) is bool}
    if row.get("mode") == "alert":
        # An explicit warning wins over an absent or inconsistent boolean.
        flags["alert"] = True
    if row.get("mode") in ("normal", "watch", "alert", "review"):
        flags["review"] = row["mode"] == "review"
        flags["watch"] = row["mode"] == "watch"
    return flags


def replay_state(db, stream, row, stamp, stats):
    # A batch describes the state at read time, never at the time of the
    # possibly much older dual test. Keep transitions and confirmations of
    # new dual probes only. Polls are not observations of another test.
    flags = replay_flags(row)
    if not flags:
        return
    probe = row.get("probe_id")
    if probe:
        require(isinstance(probe, str) and PROBE.fullmatch(probe), "invalid_probe")
        flags["for_probe_id"] = probe
    previous = db.execute("""SELECT body FROM evidence WHERE stream=? AND probe LIKE 'state-%'
                              ORDER BY observed DESC LIMIT 1""", (stream,)).fetchone()
    if previous:
        old = json.loads(previous[0])
        if all(old.get(k) == flags.get(k) for k in ("alert", "review", "watch", "in_monitoring_window", "for_probe_id")):
            return
    store(db, stream, dict(flags, probe_id=f"state-{stamp}", scope="state", status="unknown",
                           observed_ms=stamp, available_ms=stamp, valid_until_ms=0), stats)


def replay_observation(row, detail, fact):
    scope = detail.get("scope") or "both"
    require(scope in ("fp", "both"), "invalid_scope")
    fact.update(scope=scope, **replay_flags(row))
    policy = row.get("policy_version") or detail.get("policy")
    if policy in ("pelican-final-v2", "continuous"):
        fact["policy_version"] = "pelican-final-v2"
    elif policy == "pelican80-fp20-v1":
        fact["policy_version"] = policy
    elif row.get("policy_version"):
        fact["policy_version"] = "unknown"
    if row.get("state") not in (None, "done"):
        return dict(fact, reason="status_not_ok")
    for name in (("fingerprint",) if scope == "fp" else ("fingerprint", "pelican")):
        if name == "fingerprint" and row.get("fingerprint_probe_id") not in (None, fact["probe_id"]):
            continue
        value = row.get(name)
        if isinstance(value, str):
            value = {"pass": True, "alert": False}.get(value)
        if type(value) is bool:
            fact[name] = value
    if scope == "fp":
        return fact
    if row.get("status") == "stale":
        return dict(fact, status="stale", reason="invalid_expiry")
    if row.get("status", "ok" if row.get("state") == "done" else None) != "ok":
        return dict(fact, reason="status_not_ok")
    if fact.get("policy_version") == "unknown":
        return dict(fact, reason="unsupported_policy")
    if max(fact["available_ms"], fact["observed_ms"]) >= fact["valid_until_ms"]:
        return dict(fact, reason="invalid_expiry")
    score = row.get("score")
    if type(score) not in (int, decimal.Decimal) or score not in SCORES:
        return dict(fact, reason="unsupported_score")
    x = SCORES[score]
    # Use the recorded score, never reconstruct one from the components.
    # A differing fingerprint can be real for a passing v2 pelican.
    if fact.get("policy_version") == "pelican-final-v2":
        if x not in (0, 100):
            return dict(fact, reason="unsupported_score")
        if fact.get("pelican") is not (x == 100):
            return dict(fact, reason="component_mismatch")
    return dict(fact, status="ok", x=x)


def observation(row, key, start, end, now, replay=False):
    detail = job_detail(row, key)
    probe = row["probe_id"]
    stamp = row.get("observed_at")
    if replay:
        # Some fp-only jobs have no score timestamp. Prefer the time of the
        # component this particular job actually measured.
        field = "fingerprint_at" if detail.get("scope") == "fp" else "pelican_at"
        stamp = row.get(field) or stamp or detail.get("finished")
    observed = milliseconds(stamp)
    # DMIT filters jobs by creation time, not the time the result was observed.
    created = milliseconds(detail["created"]) if "created" in detail else observed
    require(start <= created < end and created <= observed <= now, "outside_window")
    available = milliseconds(row["available_at"]) if row.get("available_at") is not None else 0
    if detail.get("finished") is not None:
        finished = milliseconds(detail["finished"])
        require(observed <= finished <= now, "invalid_availability")
        available = max(available, finished)
    require(not available or observed <= available <= now, "invalid_availability")
    try:
        until = milliseconds(row["valid_until"])
    except (KeyError, ValueError, OverflowError):
        until = 0
    fact = dict(probe_id=probe, observed_ms=observed, available_ms=available,
                valid_until_ms=until, status="unknown")
    if replay:
        fp_stamp = row.get("fingerprint_at")
        if fp_stamp is None and isinstance(detail.get("fp"), dict):
            fp_stamp = detail["fp"].get("observed")
        if row.get("fingerprint_probe_id") in (None, probe) and fp_stamp is not None:
            fp_at = milliseconds(fp_stamp)
            require(fp_at <= now, "invalid_time")
            if fp_at != observed:
                fact["fp_ms"] = fp_at
                if fp_at > max(available, observed):
                    fact["available_ms"] = fp_at
        return replay_observation(row, detail, fact)
    job = "state" in row
    if (job and row["state"] != "done") or row.get("status", "ok" if job else None) != "ok":
        return dict(fact, reason="status_not_ok")
    if not max(available, observed) < until <= observed + DAY:
        return dict(fact, reason="invalid_expiry")
    score = row.get("score")
    if type(score) not in (int, decimal.Decimal) or score not in SCORES:
        return dict(fact, reason="unsupported_score")
    x = SCORES[score]
    components = {}
    for field, expected in (("pelican", x in (80, 100)), ("fingerprint", x in (20, 100))):
        if field not in row and not job:
            continue
        value = row.get(field)
        if isinstance(value, str):
            value = {"pass": True, "alert": False}.get(value)
        if value is not expected:
            return dict(fact, reason="component_mismatch")
        components[field] = value
    return dict(fact, status="ok", x=x, **components)


def history(reader, key, start, end, account, stats, db, stream, observed_end, replay=False):
    while start < end:
        stop = min(start + DAY, end)
        query = dict(channel_id=key[0], actual_model=key[1], credential_revision=key[2],
                     **{"from": rfc3339(start), "to": rfc3339(stop), "limit": 1500})
        page = reader.request("history", query)
        require(("items" in page) != ("scores" in page), "unexpected_history")
        rows = page.get("items", page.get("scores"))
        require(isinstance(rows, list) and len(rows) <= 1500, "unexpected_history")
        require(not page.get("next_cursor") and not page.get("has_more")
                and not page.get("truncated") and not page.get("partial"), "partial_page")
        # No cursor is provided. A full page may have omitted older jobs.
        if len(rows) == 1500:
            require(stop - start > 1, "partial_page")
            mid = (start + stop) // 2
            history(reader, key, start, mid, account, stats, db, stream, observed_end, replay)
            history(reader, key, mid, stop, account, stats, db, stream, observed_end, replay)
            start = stop
            continue
        for row in rows:
            if "account_id" in row:
                require(str(row["account_id"]) == account, "account_mismatch")
            if replay and row.get("state") == "interrupted" and row.get("observed_at") is None:
                detail = job_detail(row, key)
                if detail.get("finished") is None:
                    # No completion time to put on the timeline. Do not
                    # backdate an unknown result to task creation.
                    created = milliseconds(detail["created"])
                    require(start <= created < stop and row.get("score") is None, "invalid_job")
                    stats["unobserved"] = stats.get("unobserved", 0) + 1
                    db.execute("DELETE FROM jobs WHERE stream=? AND probe=? AND checked IS NOT NULL",
                               (stream, row["probe_id"]))
                    continue
            if row.get("state") in ("skipped", "running", "queued") and (replay or row.get("observed_at") is None):
                detail = job_detail(row, key)
                created = milliseconds(detail["created"])
                require(start <= created < stop and row.get("score") is None, "invalid_job")
                if row["state"] == "skipped":
                    stats["skipped"] += 1
                    db.execute("DELETE FROM jobs WHERE stream=? AND probe=? AND checked IS NOT NULL",
                               (stream, row["probe_id"]))
                    continue
            else:
                fact = observation(row, key, start, stop, time.time_ns() // 10**6, replay)
                detail = row.get("detail") or {}
                created = milliseconds(detail["created"]) if "created" in detail else None
                if fact["observed_ms"] < observed_end and (not replay or fact["available_ms"] < observed_end):
                    store(db, stream, fact, stats, created)
                    continue
                # The job completed during this read, after the snapshot boundary.
                created = created or fact["observed_ms"]
            stats["pending"] += 1
            db.execute("INSERT OR IGNORE INTO jobs VALUES (?,?,?,0)", (stream, row["probe_id"], created))
        start = stop


def verify(reader, latest):
    """Explicit acceptance check only. Never persist image bytes, trial costs or provider messages."""
    stats = dict(verified=0, images=0, missing=0)
    for key, probe in latest.items():
        detail = reader.request("probes", probe=probe)
        job = job_detail(detail, key)
        art = job.get("art") if "detail" in detail else detail.get("art")
        require(detail["probe_id"] == probe, "invalid_detail")
        if (isinstance(art, dict) and "image" not in art and art.get("status") == "unknown"
                and detail.get("state") == "done" and detail.get("score") is None):
            art = {"image": False, "missing_image_reason": art.get("error")}
        require(isinstance(art, dict) and type(art.get("image")) is bool, "invalid_detail")
        if art["image"]:
            reader.request("images", probe=probe)
            stats["images"] += 1
        else:
            reason = detail.get("missing_image_reason", art.get("missing_image_reason"))
            if isinstance(reason, str) and reason.strip():
                stats["missing_reason_known"] = stats.get("missing_reason_known", 0) + 1
            else:
                stats["missing_reason_unknown"] = stats.get("missing_reason_unknown", 0) + 1
            stats["missing"] += 1
        stats["verified"] += 1
    trial = reader.request("trial")
    if "planned" in trial:
        total, remaining = trial["planned"], trial["uncompleted"]
        require(type(total) is int and type(remaining) is int and 0 <= remaining <= total, "invalid_progress")
        completed = trial["scheduled"]["rounds"]
        require(type(completed) is int and completed == total - remaining, "invalid_progress")
        for field in ("measured", "estimated", "judge"):
            cost = trial["all"][field]
            require(type(cost) in (int, decimal.Decimal) and math.isfinite(cost) and cost >= 0, "invalid_trial_cost")
        return dict(stats, completed=completed, total=total, trial_costs_checked=True)
    require(type(trial["completed"]) is int and type(trial["total"]) is int
            and 0 <= trial["completed"] <= trial["total"], "invalid_progress")
    for field in ("confirmed_cost", "estimated_cost"):
        require(type(trial[field]) in (int, decimal.Decimal) and math.isfinite(trial[field])
                and trial[field] >= 0, "invalid_trial_cost")
    return dict(stats, completed=trial["completed"], total=trial["total"], trial_costs_checked=True)


def repair_gap(db, stream, cutoff, start, end):
    # Revisit old holes beyond normal overlap. Rotate through gaps to bound
    # traffic even when the upstream genuinely skipped several rounds.
    last = db.execute("SELECT edge,checked FROM repair WHERE stream=?", (stream,)).fetchone()
    if last and end - last[1] < OVERLAP:
        return None
    through = last[0] if last else 0
    prev, gap = None, None
    # DMIT filters by creation. Older caches and batch-only results may have
    # just the observation time, so overlap the left edge by one normal scan.
    for (t,) in db.execute("""SELECT coalesce(created,observed) AS stamp FROM evidence
                              LEFT JOIN jobs USING(stream,probe)
                              WHERE evidence.stream=? AND coalesce(created,observed)>=?
                              AND coalesce(created,observed)<? ORDER BY stamp""", (stream, cutoff, start)):
        if prev is not None and t - prev > 450_000 and t > through:
            left = max(cutoff, prev - OVERLAP, through)
            gap = left, min(t, left + DAY)
            break
        prev = t
    db.execute("INSERT OR REPLACE INTO repair VALUES (?,?,?)", (stream, gap[1] if gap else 0, end))
    return gap


def monitor_bindings(db, keys, accounts, cutoff, end):
    """One lab alias per exact DMIT identity. Never infer a production account or pool."""
    db.execute("DELETE FROM cohort WHERE stop>0 AND stop<=?", (cutoff,))
    active = set()
    for stream, start in db.execute("SELECT stream,start FROM cohort WHERE stop=0").fetchall():
        channel, model, revision, account = json.loads(stream)
        key = channel, model, revision
        if key in keys:
            require(accounts.get(key) == account, "account_mismatch")
            active.add(key)
            continue
        # Last verified coverage is a conservative boundary, not a claim
        # about when the upstream actually switched credentials.
        last = db.execute("SELECT stop FROM coverage WHERE stream=?", (stream,)).fetchone()
        stop = last[0] if last else end
        require(start < stop <= end, "invalid_interval")
        db.execute("UPDATE cohort SET stop=? WHERE stream=? AND stop=0", (stop, stream))
    for key in sorted(keys - active):
        channel, model, revision = key
        prior = db.execute("SELECT max(stop) FROM cohort WHERE remote=? AND model=?", (channel, model)).fetchone()[0]
        stream = json.dumps((*key, accounts.get(key)), separators=(",", ":"))
        alias = uuid.uuid4().hex
        db.execute("INSERT INTO cohort VALUES(?,?,?,?,?,?)",
                   (stream, channel, model, prior or end-8*DAY, 0, alias))
    mapping, expected = {}, {}
    for rowid, stream, start, stop, alias in db.execute("SELECT rowid,stream,start,stop,alias FROM cohort"):
        channel, model, revision, account = json.loads(stream)
        key = channel, model, revision
        require(expected.setdefault(key, account) == account, "account_mismatch")
        # One copy of the real stream is shared by all three simulations.
        # 'monitor' is never a dispatch pool.
        mapping.setdefault(key, []).append(dict(pool_id="monitor", model=model, actual_model=model,
            channel_id=1_000_000_000+rowid, account_id=f"DMIT-{channel}-{alias[:6]}", credential_revision=alias,
            binding_version="1", from_ms=start, until_ms=stop))
    require(sum(map(len, mapping.values())) <= 2048, "invalid_bindings")
    return mapping, expected


def event_stream(db, entry, stream, start, stop):
    # The body is canonical JSON produced by store(). Stream from the covering
    # index instead of allocating and re-encoding every fact on every poll.
    prefix = json.dumps(entry, separators=(",", ":"), ensure_ascii=False)[:-1] + ',"seen_ms":'
    rows = db.execute("""SELECT observed,probe,seen,body FROM evidence
                         WHERE stream=? AND observed>=? AND observed<? ORDER BY observed,probe""",
                      (stream, start, stop))
    for observed, probe, seen, raw in rows:
        require(raw.startswith("{") and raw.endswith("}"), "invalid_evidence")
        yield (observed, probe, entry["channel_id"], entry["model"]), prefix + str(seen) + "," + raw[1:]


def collect(reader, db, bindings_and_accounts, end, days, backfill, check, replay=False, gateway=None):
    # The SQLite sidecar contains no application tables. One writer owns the entire sync.
    catalog = reader.request("channels")
    cohort = bindings_and_accounts is None
    mapping, expected_accounts = bindings_and_accounts or ({}, {})
    rows = catalog["channels"]
    require(isinstance(rows, list) and len(rows) <= 2048 and not catalog.get("next_cursor")
            and not any(catalog.get(field) for field in ("partial", "has_more", "truncated")), "invalid_catalog")
    accounts = {}
    keys = set()
    for row in rows:
        require(isinstance(row, dict), "invalid_catalog")
        channel = row.get("channel_id")
        revision = row.get("credential_revision")
        actual_models = row.get("actual_models")
        require(type(channel) is int and isinstance(revision, str) and ID.fullmatch(revision)
                and isinstance(actual_models, list) and len(actual_models) <= 256, "invalid_catalog")
        account = row.get("account_id")
        require(account is None or type(account) in (int, str) and ID.fullmatch(str(account)), "invalid_account")
        require(len(set(actual_models)) == len(actual_models), "ambiguous_catalog")
        for actual in actual_models:
            key = identity(dict(channel_id=channel, actual_model=actual, credential_revision=revision))
            require(key not in keys, "ambiguous_catalog")
            keys.add(key)
            if account is not None:
                accounts[key] = str(account)
            if key in mapping:
                require(accounts.get(key) == expected_accounts[key], "account_mismatch")
    response = reader.request("batch")
    batch = response["scores"]
    require(isinstance(batch, list) and len(batch) <= 2048 and not response.get("next_cursor")
            and not any(response.get(field) for field in ("partial", "has_more", "truncated")), "invalid_batch")
    current = {identity(row): row for row in batch}
    require(len(current) == len(batch) and current.keys() == keys, "invalid_batch")
    if gateway is not None:
        gateway[:] = [rows, batch]
    if replay:
        batch_ms = time.time_ns() // 10**6
        end = batch_ms + 1  # Half-open snapshot including this batch read.
    cutoff = end - days * DAY
    if cohort:
        require(len(rows) == len({row["channel_id"] for row in rows}), "ambiguous_catalog")
        mapping, expected_accounts = monitor_bindings(db, keys, accounts, cutoff, end)
    removed = db.execute("DELETE FROM evidence WHERE observed < ?", (cutoff,)).rowcount
    db.execute("DELETE FROM coverage WHERE stop < ?", (cutoff,))
    db.execute("DELETE FROM repair WHERE checked < ?", (cutoff,))
    db.execute("DELETE FROM jobs WHERE created < ?", (cutoff,))
    stats = dict(unmapped=len(keys) if cohort else len(keys - mapping.keys()), duplicates=0, inserted=0, skipped=0, pending=0)
    if cohort:
        stats.update(removed=removed, reused=0)
    local, events, latest = [], [], {}
    for key in sorted(mapping if replay else keys | mapping.keys()):
        account = accounts.get(key, expected_accounts.get(key))
        stream = json.dumps((*key, account), separators=(",", ":"))
        water = db.execute("SELECT start,stop FROM coverage WHERE stream=?", (stream,)).fetchone()
        require(water is None or water[1] <= end, "clock_moved_backwards")
        # Only an explicit, closed, account-verifiable binding may request
        # history for a retired combination. Never infer a live membership.
        closed = [b for b in mapping.get(key, ()) if cutoff < b["until_ms"] <= end]
        if key not in keys and closed and backfill:
            lower = max(cutoff, min(b["from_ms"] for b in closed))
            upper = max(b["until_ms"] for b in closed)
            history(reader, key, lower, upper, account, stats, db, stream, upper, replay)
            water = (lower, upper)
            db.execute("INSERT OR REPLACE INTO coverage VALUES (?,?,?)", (stream, *water))
        if key in keys:
            start = cutoff if backfill or water is None else max(cutoff, water[1] - OVERLAP)
            if water and water[0] > cutoff and start > cutoff:
                history(reader, key, cutoff, min(water[0], start), account, stats, db, stream, end, replay)
            # Recent jobs are already covered by the incremental overlap. For
            # older ones rotate one small window per stream, never rewind the
            # whole cursor. Empty replies do not discard unfinished probes.
            pending = db.execute("""SELECT created FROM jobs WHERE stream=? AND created<?
                                    AND checked<=? ORDER BY checked,created LIMIT 1""",
                                 (stream, start, end - OVERLAP)).fetchone()
            if pending:
                lower, upper = pending[0], min(start, pending[0] + 300_000)
                db.execute("""UPDATE jobs SET checked=? WHERE stream=? AND checked IS NOT NULL
                              AND created>=? AND created<?""",
                           (end, stream, lower, upper))
                history(reader, key, lower, upper, account, stats, db, stream, end, replay)
            # In replay a covered interval with no jobs can mean normal
            # cadence or overnight rest. Retry known pending jobs above,
            # never infer a missed test from a 450-second silence.
            gap = repair_gap(db, stream, cutoff, start, end) if start > cutoff and not replay else None
            if gap:
                history(reader, key, *gap, account, stats, db, stream, end)
            # After the last in-flight work has settled, leave the history
            # cursor at the rest interval. The first morning scan will cover
            # any manual jobs. Batch state is still sampled independently.
            rest = (cohort and water and not backfill and not pending
                    and current[key].get("in_monitoring_window") is False
                    and not current[key].get("active") and water[1] <= end
                    and (end - 18 * 3600000) % DAY < 7 * 3600000
                    and water[1] >= end - (end - 18 * 3600000) % DAY + OVERLAP)
            if not rest:
                history(reader, key, start, end, account, stats, db, stream, end, replay)
            if key in current:
                row = current[key]
                if "account_id" in row:
                    require(str(row["account_id"]) == account, "account_mismatch")
                # Batch is a current projection. It masks expired scores with null.
                # It must never erase a historical zero or create a second observation.
                if replay:
                    replay_state(db, stream, row, batch_ms, stats)
                elif row.get("status") == "ok":
                    now = time.time_ns() // 10**6
                    observed = milliseconds(row["observed_at"])
                    require(observed <= now, "invalid_time")
                    if cutoff <= observed < end:
                        fact = observation(row, key, cutoff, end, now)
                        if isinstance(row.get("pelican"), str):
                            old = db.execute("SELECT body FROM evidence WHERE stream=? AND probe=?",
                                             (stream, fact["probe_id"])).fetchone()
                            if old:
                                job = json.loads(old[0])
                            else:
                                detail = reader.request("probes", probe=fact["probe_id"])
                                if "account_id" in detail:
                                    require(str(detail["account_id"]) == account, "account_mismatch")
                                job = observation(detail, key, 10**12, end, time.time_ns() // 10**6)
                            require(dict(fact, available_ms=job["available_ms"]) == job, "conflicting_probe")
                            fact = job
                        store(db, stream, fact, stats)
            db.execute("INSERT OR REPLACE INTO coverage VALUES (?,?,?)", (stream, cutoff, water[1] if rest else end))
        for binding in mapping.get(key, ()):
            entry = binding
            if key not in keys:
                # A removed remote identity is never eligible for current decisions.
                if not water or water[1] <= binding["from_ms"]:
                    continue
                entry = dict(binding, until_ms=min(binding["until_ms"] or end, water[1]))
            start = max(cutoff, entry["from_ms"])
            stop = min(end, entry["until_ms"] or end)
            if start >= stop:
                continue
            local.append(entry)
            events.append(event_stream(db, entry, stream, start, stop))
        if check and key in keys:
            last = db.execute("SELECT probe FROM evidence WHERE stream=? ORDER BY observed DESC,probe DESC LIMIT 1",
                              (stream,)).fetchone()
            if last:
                latest[key] = last[0]
    if check:
        stats.update(verify(reader, latest))
    data = dict(schema_version=3 if replay else 2, source="dmit_v2", synced_ms=end, bindings=local,
                duplicates=stats["duplicates"], unmapped=stats["unmapped"])
    if cohort:
        data["monitor_cohort"] = True
    return data, stats, heapq.merge(*events, key=lambda item: item[0])


def store(db, stream, fact, stats, created=None):
    body = json.dumps(fact, sort_keys=True, separators=(",", ":"))
    key = stream, fact["probe_id"]
    if created is not None:
        db.execute("INSERT OR IGNORE INTO jobs VALUES (?,?,?,NULL)", (*key, created))
    db.execute("UPDATE jobs SET checked=NULL WHERE stream=? AND probe=? AND checked IS NOT NULL", key)
    saved = db.execute("SELECT body FROM evidence WHERE stream=? AND probe=?", key).fetchone()
    if saved:
        require(saved[0] == body, "conflicting_probe")
        stats["duplicates"] += 1
        return
    db.execute("INSERT INTO evidence VALUES (?,?,?,?,?)", (*key, fact["observed_ms"], time.time_ns() // 10**6, body))
    stats["inserted"] += 1


def snapshot_signature(info, roster):
    return json.dumps([info.st_dev, info.st_ino, info.st_mtime_ns, info.st_size, roster],
                      separators=(",", ":"), ensure_ascii=False)


def copy_idle_events(db, snapshot, out, previous, roster):
    """Reuse only the exact last cohort file. The header and sync time are always new."""
    if not hasattr(os, "sendfile"):
        return None
    cached = db.execute("SELECT signature,offset,count FROM snapshot_cache WHERE synced=?", (previous,)).fetchone()
    if not cached:
        return None
    signature, offset, count = cached
    out.flush()
    start = out.tell()
    try:
        with snapshot.open("rb") as src:
            info = os.fstat(src.fileno())
            if (info.st_nlink != 1 or not stat.S_ISREG(info.st_mode) or info.st_size > MAX_FILE
                    or not 0 < offset < info.st_size or snapshot_signature(info, roster) != signature):
                return None
            while offset < info.st_size:
                n = os.sendfile(out.fileno(), src.fileno(), offset, info.st_size - offset)
                if not n:
                    raise OSError("short copy")
                offset += n
            if snapshot_signature(os.fstat(src.fileno()), roster) != signature:
                raise OSError("snapshot changed")
            return count
    except OSError:
        # Unsupported filesystem, missing file or a short copy. Rebuild from SQLite.
        out.seek(start)
        out.truncate()
        return None


def sync(directory, reader, days=7, backfill=False, check=False, replay=False, cohort=False, share_dir=None):
    require(1 <= days <= 8, "invalid_retention")
    require(not (replay and check), "replay_does_not_read_images_or_trial")
    root = Path(__file__).resolve().parents[1]
    require(directory.is_absolute() and not directory.resolve().is_relative_to(root)
            and directory.is_dir() and not directory.is_symlink(), "private_directory_required")
    if os.name == "posix":
        require(directory.stat().st_uid == os.geteuid() and directory.stat().st_mode & 0o077 == 0,
                "private_directory_required")
    prefix = "replay" if replay else "history"
    mapping_file, cache, snapshot = (directory / name for name in ("bindings.json", prefix + ".sqlite", prefix + ".json"))
    if share_dir is not None:
        require(cohort and os.name == "posix" and share_dir.is_absolute() and not share_dir.is_symlink()
                and not share_dir.resolve().is_relative_to(root) and share_dir.is_dir(),
                "private_exchange_required")
        info = share_dir.stat()
        require(info.st_uid == os.geteuid() and info.st_gid == os.getegid()
                and stat.S_IMODE(info.st_mode) == 0o750, "private_exchange_required")
        snapshot = share_dir / "replay.json"
    for path in (mapping_file, cache, snapshot):
        require(not path.is_symlink() and (not path.exists() or stat.S_ISREG(path.stat().st_mode)), "unsafe_file")
    if cohort:
        require(replay and not mapping_file.exists(), "separate_cohort_directory_required")
        mapping = None
    else:
        require(mapping_file.stat().st_size <= 2**20, "mapping_too_large")
        mapping_raw = mapping_file.read_bytes()
        mapping = bindings(mapping_raw)
    with contextlib.closing(sqlite3.connect(cache, timeout=0)) as db:
        os.chmod(cache, 0o600)
        # Keep the original evidence layout usable on rollback. In the
        # auxiliary table, NULL checked means complete and 0 means untried.
        db.executescript("""
            CREATE TABLE IF NOT EXISTS evidence (stream TEXT, probe TEXT, observed INTEGER, seen INTEGER,
                body TEXT, PRIMARY KEY(stream,probe));
            CREATE INDEX IF NOT EXISTS by_time ON evidence(stream,observed,probe);
            CREATE TABLE IF NOT EXISTS jobs (stream TEXT, probe TEXT, created INTEGER, checked INTEGER,
                PRIMARY KEY(stream,probe));
            CREATE INDEX IF NOT EXISTS retry_order ON jobs(stream,checked,created) WHERE checked IS NOT NULL;
            CREATE TABLE IF NOT EXISTS coverage (stream TEXT PRIMARY KEY, start INTEGER, stop INTEGER);
            CREATE TABLE IF NOT EXISTS repair (stream TEXT PRIMARY KEY, edge INTEGER, checked INTEGER);
            CREATE TABLE IF NOT EXISTS publication (id INTEGER PRIMARY KEY, synced INTEGER, generation INTEGER);
            INSERT OR IGNORE INTO publication VALUES (1,0,0);
        """)
        db.execute("BEGIN IMMEDIATE")
        end = time.time_ns() // 10**6
        previous, generation = db.execute("SELECT synced,generation FROM publication WHERE id=1").fetchone()
        has_cohort = db.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='cohort'").fetchone()
        require(not generation or bool(has_cohort) == cohort, "separate_cohort_directory_required")
        if cohort:
            db.execute("""CREATE TABLE IF NOT EXISTS snapshot_cache (
                          synced INTEGER PRIMARY KEY, signature TEXT, offset INTEGER, count INTEGER)""")
            db.execute("CREATE INDEX IF NOT EXISTS retention_evidence ON evidence(observed)")
            db.execute("CREATE INDEX IF NOT EXISTS retention_jobs ON jobs(created)")
            db.execute("""CREATE TABLE IF NOT EXISTS cohort (stream TEXT, remote INTEGER, model TEXT,
                          start INTEGER, stop INTEGER, alias TEXT UNIQUE, PRIMARY KEY(stream,start))""")
        require(end + int(replay) >= previous, "clock_moved_backwards")
        folder = os.getenv("QUALITY_GATEWAY_DIR") if cohort else None
        gateway = [] if folder else None
        with network_budget(reader, 180 if backfill or check else 45):
            if replay:
                db.execute("SAVEPOINT roster")
            try:
                data, stats, events = collect(reader, db, mapping, end, days, backfill, check, replay, gateway)
            except Invalid as exc:
                if not replay or str(exc) not in ("revision_conflict", "invalid_batch", "identity_mismatch"):
                    raise
                # A revision may change mid-page. Retry once under the same
                # budget, discarding every row and watermark from that read.
                db.execute("ROLLBACK TO roster")
                data, stats, events = collect(reader, db, mapping, end, days, backfill, check, replay, gateway)
                stats["roster_retry"] = 1
        require(data["synced_ms"] >= previous, "clock_moved_backwards")
        fd, temp = tempfile.mkstemp(dir=snapshot.parent, prefix=".history-")
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as out:
                out.write(json.dumps(data, separators=(",", ":"), ensure_ascii=False)[:-1] + ',"events":[')
                offset = out.tell()
                count = None
                if cohort and not backfill and not stats["inserted"] and not stats["removed"]:
                    count = copy_idle_events(db, snapshot, out, previous, data["bindings"])
                    stats["reused"] = int(count is not None)
                if count is None:
                    count = 0
                    for count, (_, body) in enumerate(events, 1):
                        if count > 1:
                            out.write(",")
                        out.write(body)
                        if count % 512 == 0:
                            require(count <= 200000 and out.tell() <= MAX_FILE, "snapshot_too_large")
                    out.write("]}")
                out.flush()
                require(count <= 200000 and out.tell() <= MAX_FILE, "snapshot_too_large")
                if share_dir is not None:
                    os.fchmod(out.fileno(), 0o640)
                os.fsync(out.fileno())
                if cohort:
                    signature = snapshot_signature(os.fstat(out.fileno()), data["bindings"])
                    db.execute("DELETE FROM snapshot_cache")
                    db.execute("INSERT INTO snapshot_cache VALUES (?,?,?,?)",
                               (data["synced_ms"], signature, offset, count))
            require(not mapping_file.exists() if cohort else mapping_file.read_bytes() == mapping_raw, "mapping_changed")
            db.execute("UPDATE publication SET synced=?,generation=generation+1 WHERE id=1", (data["synced_ms"],))
            db.commit()
            # Another instance may acquire the writer slot after commit. Never replace a newer snapshot.
            db.execute("BEGIN IMMEDIATE")
            require(db.execute("SELECT generation FROM publication WHERE id=1").fetchone()[0]
                    == generation + 1, "sync_superseded")
            try:
                os.replace(temp, snapshot)
            except OSError:
                # The facts are safely cached, but no reader has seen them yet.
                # Under the generation lock, restore the published watermark.
                # The next run will include the cached rows without counting them twice.
                db.execute("UPDATE publication SET synced=?,generation=? WHERE id=1", (previous, generation))
                db.commit()
                raise
            if folder:
                from v7_gateway_feed import publish
                publish(Path(folder), db, gateway, data["synced_ms"], data["duplicates"])
        finally:
            Path(temp).unlink(missing_ok=True)
    return dict(stats, events=count, synced_ms=data["synced_ms"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state-dir", type=Path, required=True)
    parser.add_argument("--days", type=int, default=7)
    parser.add_argument("--backfill", action="store_true")
    parser.add_argument("--verify", action="store_true")
    parser.add_argument("--replay", action="store_true", help="Write dual-cadence replay.sqlite and replay.json only")
    parser.add_argument("--monitor-cohort", action="store_true", help="Replay only, with test aliases and no production mapping")
    parser.add_argument("--share-dir", type=Path, help="Dedicated 0750 test exchange, publishes only the cohort snapshot")
    parser.add_argument("--prompt-token", action="store_true")
    args = parser.parse_args()
    os.umask(0o077)
    try:
        warnings.simplefilter("error", getpass.GetPassWarning)
        token = getpass.getpass("Read token: ") if args.prompt_token else read_credential()
        started = time.monotonic()
        result = sync(args.state_dir, Reader(token), args.days, args.backfill, args.verify, args.replay,
                      args.monitor_cohort, args.share_dir)
        result["elapsed_ms"] = round((time.monotonic() - started) * 1000)
        print(json.dumps(result))
        return 0
    except Invalid as exc:
        reason = str(exc)
    except (OSError, ValueError, TypeError, KeyError, http.client.HTTPException, sqlite3.Error,
            RecursionError, OverflowError, EOFError, decimal.DecimalException, getpass.GetPassWarning):
        # Transport, DB and JSON exceptions may contain upstream messages or private paths.
        reason = "sync_failed"
    print(json.dumps({"error": reason}))
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
