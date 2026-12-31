"""Publish one validated DMIT batch to the gateway and both dashboards.

Only the collector has access to SQLite. No network calls and no local
channel numbers, lab aliases or operator credentials in the feed.
"""
import datetime as dt
import decimal
import json
import os
from pathlib import Path
import stat
import tempfile

import dmit_quality as quality
from v7_quality_monitor import public_row, priority


def numbers(obj):
    if isinstance(obj, decimal.Decimal):
        return float(obj)
    raise ValueError("invalid_number")


def encode(data):
    return json.dumps(data, default=numbers, separators=(",", ":"), allow_nan=False, ensure_ascii=False)


def publish(folder, db, batch, synced, duplicates):
    info = folder.stat()
    if (not folder.is_absolute() or folder.resolve() != folder or info.st_uid != os.geteuid()
            or stat.S_IMODE(info.st_mode) not in (0o750, 0o2750)):
        raise ValueError("invalid_exchange")
    # Use the same whitelist and freshness rules as the on-demand reader.
    channels, scores = json.loads(encode(batch))
    now = dt.datetime.fromtimestamp(synced / 1000, tz=quality.UTC)
    summary = quality.summarize(channels, scores, now, False)
    safe = [public_row(row, now) for row in summary["scores"]]
    lookup = {quality.row_key(row): entry for row, entry in zip(scores, safe)}
    summary["scores"] = sorted(safe, key=lambda r: (priority(r), r["name"], r["channel_id"], r["actual_model"]))
    if type(summary["in_monitoring_window"]) is not bool:
        summary["in_monitoring_window"] = None
    header = dict(schema_version=3, source="dmit_v2", synced_ms=synced,
                  duplicates=duplicates, remote_feed=True)
    count = 0
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=folder, delete=False) as out:
        try:
            out.write(encode(header)[:-1] + ',"streams":[')
            for index, (stream, start, stop) in enumerate(db.execute(
                    "SELECT stream,start,stop FROM cohort ORDER BY remote,model,start")):
                if index >= 2048:
                    raise ValueError("too_many_streams")
                channel, model, revision, account = json.loads(stream)
                row = dict(channel_id=channel, actual_model=model, credential_revision=revision,
                           account_id=account, from_ms=start, until_ms=stop)
                if not stop:
                    row["latest"] = lookup[channel, model, revision]
                if index:
                    out.write(",")
                out.write(encode(row)[:-1] + ',"events":[')
                rows = db.execute("""SELECT seen, body FROM evidence WHERE stream=? AND observed>=?
                                     AND observed<? ORDER BY observed,probe""", (stream, start, stop or synced))
                for n, (seen, body) in enumerate(rows):
                    count += 1
                    if not body.startswith("{") or count > 200000 or count % 512 == 0 and out.tell() > 64 << 20:
                        raise ValueError("unsafe_evidence")
                    out.write((',' if n else '') + '{"seen_ms":' + str(seen) + ',' + body[1:])
                out.write("]}")
            out.write("]}")
            out.flush()
            if out.tell() > 64 << 20:
                raise ValueError("snapshot_too_large")
            os.fchmod(out.fileno(), 0o640)
            os.fsync(out.fileno())
            os.replace(out.name, folder / "gateway.json")
        finally:
            Path(out.name).unlink(missing_ok=True)
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=folder, delete=False) as out:
        try:
            out.write(encode(summary))
            out.flush()
            os.fchmod(out.fileno(), 0o640)
            os.fsync(out.fileno())
            os.replace(out.name, folder / "summary.json")
        finally:
            Path(out.name).unlink(missing_ok=True)
