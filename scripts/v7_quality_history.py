#!/usr/bin/env python3
"""One authorized, read-only V2 sync. See QUALITY_HISTORY.md for the wire contract."""
import argparse
import contextlib
import datetime as dt
import decimal
import getpass
import http.client
import json
import math
import os
from pathlib import Path
import re
import sqlite3
import stat
import tempfile
import time
from urllib.parse import urlencode
import warnings
import zlib

DAY = 86_400_000
OVERLAP = 15 * 60_000
MAX_FILE = 64 << 20
ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9_./:+@-]{0,127}")
PROBE = re.compile(r"[A-Za-z0-9][A-Za-z0-9_:-]{0,127}")
SCORES = {0: 0, decimal.Decimal("0.2"): 20, decimal.Decimal("0.8"): 80, 1: 100}


class Invalid(ValueError):
    """Only constant, safe-to-log reasons are passed to this exception."""


def require(ok, reason):
    if not ok:
        raise Invalid(reason)


def unique_object(pairs):
    result = dict(pairs)
    require(len(result) == len(pairs), "duplicate_json_key")
    return result


def decode(raw):
    obj = json.loads(raw.decode("utf-8"), object_pairs_hook=unique_object, parse_float=decimal.Decimal)
    require(isinstance(obj, dict) and type(obj.get("schema_version")) is int
            and obj["schema_version"] == 2, "unexpected_schema")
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
            path += "?" + urlencode(query)
        image = operation == "images"
        headers = {"Authorization": "Bearer " + self._token, "Accept": "image/png" if image else "application/json"}
        body = None
        if operation == "batch":
            body, headers["Content-Type"] = b"{}", "application/json"
        conn = http.client.HTTPConnection("127.0.0.1", 4186, timeout=6)
        try:
            conn.request("GET" if body is None else "POST", path, body=body, headers=headers)
            response = conn.getresponse()
            require(response.status == 200, "authorization_failed" if response.status in (401, 403)
                    else "read_failed")
            require(response.getheader("Content-Type", "").split(";")[0].strip().lower() == headers["Accept"]
                    and response.getheader("Content-Encoding", "identity") == "identity", "unexpected_response")
            cap = (8 if image else 4) << 20
            raw = response.read(cap + 1)
            require(len(raw) <= cap, "oversize")
            if image:
                return validate_png(raw)
            return decode(raw)
        finally:
            conn.close()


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


def observation(row, key, start, end, now):
    require(identity(row) == key, "identity_mismatch")
    probe = row["probe_id"]
    require(isinstance(probe, str) and PROBE.fullmatch(probe), "invalid_probe")
    observed = milliseconds(row["observed_at"])
    require(start <= observed < end, "outside_window")
    available = milliseconds(row["available_at"]) if row.get("available_at") is not None else 0
    require(not available or observed <= available <= now, "invalid_availability")
    try:
        until = milliseconds(row["valid_until"])
    except (KeyError, ValueError, OverflowError):
        until = 0
    fact = dict(probe_id=probe, observed_ms=observed, available_ms=available,
                valid_until_ms=until, status="unknown")
    if row.get("status") != "ok":
        return dict(fact, reason="status_not_ok")
    if not max(available, observed) < until <= observed + DAY:
        return dict(fact, reason="invalid_expiry")
    score = row.get("score")
    if type(score) not in (int, decimal.Decimal) or score not in SCORES:
        return dict(fact, reason="unsupported_score")
    x = SCORES[score]
    for field, expected in (("pelican", x in (80, 100)), ("fingerprint", x in (20, 100))):
        if field in row and row[field] is not expected:
            return dict(fact, reason="component_mismatch")
    return dict(fact, status="ok", x=x, **{k: row[k] for k in ("pelican", "fingerprint") if k in row})


def history(reader, key, start, end, account):
    while start < end:
        stop = min(start + DAY, end)
        query = dict(channel_id=key[0], actual_model=key[1], credential_revision=key[2],
                     start=rfc3339(start), end=rfc3339(stop))
        seen = set()
        while True:
            page = reader.request("history", query)
            require(("items" in page) != ("scores" in page), "unexpected_history")
            rows = page.get("items", page.get("scores"))
            require(isinstance(rows, list) and len(rows) <= 4096, "unexpected_history")
            for row in rows:
                if "account_id" in row:
                    require(str(row["account_id"]) == account, "account_mismatch")
                yield observation(row, key, start, stop, time.time_ns() // 10**6)
            cursor = page.get("next_cursor")
            require(page.get("has_more", bool(cursor)) is bool(cursor)
                    and not page.get("truncated") and not page.get("partial"), "partial_page")
            if cursor is None or cursor == "":
                break
            require(isinstance(cursor, str) and len(cursor) <= 1024 and cursor not in seen
                    and len(seen) < 100, "invalid_cursor")
            query["cursor"] = cursor
            seen.add(cursor)
        start = stop


def verify(reader, latest):
    """Explicit acceptance check only. Never persist image bytes, trial costs or provider messages."""
    stats = dict(verified=0, images=0, missing=0)
    for key, probe in latest.items():
        detail = reader.request("probes", probe=probe)
        require(identity(detail) == key and detail["probe_id"] == probe
                and type(detail["has_image"]) is bool, "invalid_detail")
        if detail["has_image"]:
            reader.request("images", probe=probe)
            stats["images"] += 1
        else:
            reason = detail.get("missing_image_reason")
            require(isinstance(reason, str) and reason.strip(), "missing_image_reason")
            stats["missing"] += 1
        stats["verified"] += 1
    trial = reader.request("trial")
    require(type(trial["completed"]) is int and type(trial["total"]) is int
            and 0 <= trial["completed"] <= trial["total"], "invalid_progress")
    for field in ("confirmed_cost", "estimated_cost"):
        require(type(trial[field]) in (int, decimal.Decimal) and math.isfinite(trial[field])
                and trial[field] >= 0, "invalid_trial_cost")
    return dict(stats, completed=trial["completed"], total=trial["total"], trial_costs_checked=True)


def repair_gap(db, stream, start, end):
    # Revisit old holes beyond normal overlap. Rotate through gaps to bound
    # traffic even when the upstream genuinely skipped several rounds.
    last = db.execute("SELECT edge,checked FROM repair WHERE stream=?", (stream,)).fetchone()
    if last and end - last[1] < OVERLAP:
        return None
    through = last[0] if last else 0
    prev, gap = None, None
    for (t,) in db.execute("SELECT observed FROM evidence WHERE stream=? AND observed<? ORDER BY observed",
                           (stream, start)):
        if prev is not None and t - prev > 450_000 and t > through:
            left = max(prev + 1, through)
            gap = left, min(t, left + DAY)
            break
        prev = t
    db.execute("INSERT OR REPLACE INTO repair VALUES (?,?,?)", (stream, gap[1] if gap else 0, end))
    return gap


def collect(reader, db, bindings_and_accounts, end, days, backfill, check):
    # The SQLite sidecar contains no application tables. One writer owns the entire sync.
    catalog = reader.request("channels")
    mapping, expected_accounts = bindings_and_accounts
    rows = catalog["channels"]
    require(isinstance(rows, list) and len(rows) <= 2048 and not catalog.get("next_cursor")
            and not any(catalog.get(field) for field in ("partial", "has_more", "truncated")), "invalid_catalog")
    keys = {identity(row) for row in rows}
    require(len(keys) == len(rows), "ambiguous_catalog")
    accounts = {}
    for row in rows:
        key = identity(row)
        if "account_id" in row:
            require(type(row["account_id"]) in (int, str) and ID.fullmatch(str(row["account_id"])), "invalid_account")
            accounts[key] = str(row["account_id"])
        if key in mapping:
            require(accounts.get(key) == expected_accounts[key], "account_mismatch")
    response = reader.request("batch")
    batch = response["scores"]
    require(isinstance(batch, list) and len(batch) <= 2048 and not response.get("next_cursor")
            and not any(response.get(field) for field in ("partial", "has_more", "truncated")), "invalid_batch")
    current = {identity(row): row for row in batch}
    require(len(current) == len(batch) and current.keys() <= keys, "invalid_batch")
    cutoff = end - days * DAY
    db.execute("DELETE FROM evidence WHERE observed < ?", (cutoff,))
    db.execute("DELETE FROM coverage WHERE stop < ?", (cutoff,))
    db.execute("DELETE FROM repair WHERE checked < ?", (cutoff,))
    stats = dict(unmapped=len(keys.symmetric_difference(mapping)), duplicates=0, inserted=0)
    local, events, latest = [], [], {}
    for key in sorted(keys | mapping.keys()):
        account = accounts.get(key, expected_accounts.get(key))
        stream = json.dumps((*key, account), separators=(",", ":"))
        water = db.execute("SELECT start,stop FROM coverage WHERE stream=?", (stream,)).fetchone()
        require(water is None or water[1] <= end, "clock_moved_backwards")
        if key in keys:
            start = cutoff if backfill or water is None or water[0] > cutoff else max(cutoff, water[1] - OVERLAP)
            gap = repair_gap(db, stream, start, end) if start > cutoff else None
            if gap:
                for fact in history(reader, key, *gap, account):
                    store(db, stream, fact, stats)
            for fact in history(reader, key, start, end, account):
                store(db, stream, fact, stats)
            if key in current:
                row = current[key]
                if "account_id" in row:
                    require(str(row["account_id"]) == account, "account_mismatch")
                observed = milliseconds(row["observed_at"])
                require(observed <= time.time_ns() // 10**6, "invalid_time")
                if cutoff <= observed < end:
                    store(db, stream, observation(row, key, cutoff, end, time.time_ns() // 10**6), stats)
            db.execute("INSERT OR REPLACE INTO coverage VALUES (?,?,?)", (stream, cutoff, end))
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
            query = """SELECT seen,body FROM evidence WHERE stream=? AND observed>=? AND observed<?
                       ORDER BY observed,probe"""
            for seen, raw in db.execute(query, (stream, start, stop)):
                fact = json.loads(raw)
                events.append(dict(entry, seen_ms=seen, **fact))
                require(len(events) <= 200000, "snapshot_too_large")
        if check and key in keys:
            last = db.execute("SELECT probe FROM evidence WHERE stream=? ORDER BY observed DESC,probe DESC LIMIT 1",
                              (stream,)).fetchone()
            if last:
                latest[key] = last[0]
    if check:
        stats.update(verify(reader, latest))
    events.sort(key=lambda e: (e["observed_ms"], e["probe_id"], e["channel_id"], e["model"]))
    return dict(schema_version=2, source="dmit_v2", synced_ms=end, bindings=local,
                events=events, duplicates=stats["duplicates"], unmapped=stats["unmapped"]), stats


def store(db, stream, fact, stats):
    body = json.dumps(fact, sort_keys=True, separators=(",", ":"))
    key = stream, fact["probe_id"]
    saved = db.execute("SELECT body FROM evidence WHERE stream=? AND probe=?", key).fetchone()
    if saved:
        require(saved[0] == body, "conflicting_probe")
        stats["duplicates"] += 1
        return
    db.execute("INSERT INTO evidence VALUES (?,?,?,?,?)", (*key, fact["observed_ms"], time.time_ns() // 10**6, body))
    stats["inserted"] += 1


def sync(directory, reader, days=7, backfill=False, check=False):
    require(1 <= days <= 8, "invalid_retention")
    root = Path(__file__).resolve().parents[1]
    require(directory.is_absolute() and not directory.resolve().is_relative_to(root)
            and directory.is_dir() and not directory.is_symlink(), "private_directory_required")
    if os.name == "posix":
        require(directory.stat().st_uid == os.geteuid() and directory.stat().st_mode & 0o077 == 0,
                "private_directory_required")
    mapping_file, cache, snapshot = (directory / name for name in ("bindings.json", "history.sqlite", "history.json"))
    for path in (mapping_file, cache, snapshot):
        require(not path.is_symlink() and (not path.exists() or stat.S_ISREG(path.stat().st_mode)), "unsafe_file")
    require(mapping_file.stat().st_size <= 2**20, "mapping_too_large")
    mapping_raw = mapping_file.read_bytes()
    mapping = bindings(mapping_raw)
    with contextlib.closing(sqlite3.connect(cache, timeout=0)) as db:
        os.chmod(cache, 0o600)
        db.executescript("""
            CREATE TABLE IF NOT EXISTS evidence (stream TEXT, probe TEXT, observed INTEGER, seen INTEGER,
                body TEXT, PRIMARY KEY(stream,probe));
            CREATE INDEX IF NOT EXISTS by_time ON evidence(stream,observed,probe);
            CREATE TABLE IF NOT EXISTS coverage (stream TEXT PRIMARY KEY, start INTEGER, stop INTEGER);
            CREATE TABLE IF NOT EXISTS repair (stream TEXT PRIMARY KEY, edge INTEGER, checked INTEGER);
            CREATE TABLE IF NOT EXISTS publication (id INTEGER PRIMARY KEY, synced INTEGER, generation INTEGER);
            INSERT OR IGNORE INTO publication VALUES (1,0,0);
        """)
        db.execute("BEGIN IMMEDIATE")
        end = time.time_ns() // 10**6
        previous, generation = db.execute("SELECT synced,generation FROM publication WHERE id=1").fetchone()
        require(end >= previous, "clock_moved_backwards")
        data, stats = collect(reader, db, mapping, end, days, backfill, check)
        fd, temp = tempfile.mkstemp(dir=directory, prefix=".history-")
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as out:
                json.dump(data, out, separators=(",", ":"), ensure_ascii=False)
                out.flush()
                require(out.tell() <= MAX_FILE, "snapshot_too_large")
                os.fsync(out.fileno())
            require(mapping_file.read_bytes() == mapping_raw, "mapping_changed")
            db.execute("UPDATE publication SET synced=?,generation=generation+1 WHERE id=1", (end,))
            db.commit()
            # Another instance may acquire the writer slot after commit. Never replace a newer snapshot.
            db.execute("BEGIN IMMEDIATE")
            require(db.execute("SELECT generation FROM publication WHERE id=1").fetchone()[0]
                    == generation + 1, "sync_superseded")
            os.replace(temp, snapshot)
        finally:
            Path(temp).unlink(missing_ok=True)
    return dict(stats, events=len(data["events"]), synced_ms=end)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state-dir", type=Path, required=True)
    parser.add_argument("--days", type=int, default=7)
    parser.add_argument("--backfill", action="store_true")
    parser.add_argument("--verify", action="store_true")
    parser.add_argument("--prompt-token", action="store_true")
    args = parser.parse_args()
    os.umask(0o077)
    try:
        warnings.simplefilter("error", getpass.GetPassWarning)
        token = getpass.getpass("Read token: ") if args.prompt_token else os.environ.pop("QUALITY_READ_TOKEN", "")
        print(json.dumps(sync(args.state_dir, Reader(token), args.days, args.backfill, args.verify)))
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
