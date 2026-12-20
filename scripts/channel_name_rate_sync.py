#!/usr/bin/env python3
"""Normalize active OpenAI channel names to ``channel content_rate``.

Only a fresh, verified upstream billing snapshot is authoritative. A name-only
fallback is deliberately skipped because it would merely copy the old name
back into itself. Channel credentials are never logged or emitted.
"""
from __future__ import annotations

from decimal import Decimal, InvalidOperation
import json
import os
from pathlib import Path
import re
import sqlite3
import tempfile
import time

DB = Path(os.environ.get("NEW_API_DB", "/var/lib/new-api/new-api.db"))
SNAPSHOT = Path(os.environ.get("UPSTREAM_BILLING_SNAPSHOT", "/var/lib/new-api/upstream-billing.json"))
AUDIT = Path(os.environ.get("CHANNEL_NAME_RATE_AUDIT", "/var/lib/new-api/channel-name-rate-sync.jsonl"))
MAX_SNAPSHOT_AGE = int(os.environ.get("CHANNEL_NAME_RATE_MAX_AGE", "7200"))
# Business numbers such as “不降智3” are content and must survive. Only a
# decimal multiplier suffix is removed before the authoritative suffix is added.
RATE_SUFFIX = re.compile(r"(?:^|[-_])(?P<rate>(?:0?\.\d+|1(?:\.0+)?))(?:x)?$")
AUTHORITATIVE_SOURCES = {"upstream_api", "verified_export_and_bill_fallback"}


def format_rate(value: object) -> str | None:
    try:
        rate = Decimal(str(value))
    except (InvalidOperation, TypeError, ValueError):
        return None
    if not rate.is_finite() or rate <= 0 or rate > 100:
        return None
    text = format(rate, "f").rstrip("0").rstrip(".")
    if "." not in text:
        text += ".00"
    elif len(text.rsplit(".", 1)[1]) == 1:
        text += "0"
    return text


def content_name(name: str) -> str:
    value = name.strip()
    match = RATE_SUFFIX.search(value)
    if match:
        value = value[: match.start()].rstrip("-_ ")
    return value or "未命名渠道"


def load_snapshot() -> tuple[dict[int, dict], int]:
    payload = json.loads(SNAPSHOT.read_text(encoding="utf-8"))
    generated = int(payload.get("generated_at", 0))
    now = int(time.time())
    if generated <= 0 or now - generated > MAX_SNAPSHOT_AGE or generated - now > 300:
        raise RuntimeError("billing_snapshot_stale")
    rows = {}
    for item in payload.get("channels", []):
        try:
            channel_id = int(item["channel_id"])
        except (KeyError, TypeError, ValueError):
            continue
        billing = item.get("billing") or {}
        rows[channel_id] = {
            "status": item.get("status"),
            "source": item.get("billing_source"),
            "rate": billing.get("effective_rate_multiplier"),
        }
    return rows, generated


def audit(event: dict) -> None:
    AUDIT.parent.mkdir(parents=True, exist_ok=True)
    line = json.dumps({"at": int(time.time()), **event}, ensure_ascii=False) + "\n"
    with AUDIT.open("a", encoding="utf-8") as handle:
        handle.write(line)
    os.chmod(AUDIT, 0o600)


def main() -> int:
    rates, generated = load_snapshot()
    changed = []
    skipped = []
    with sqlite3.connect(DB, timeout=10) as conn:
        conn.execute("PRAGMA busy_timeout=10000")
        rows = conn.execute(
            "SELECT id, name FROM channels WHERE type = 1 AND status = 1 ORDER BY id"
        ).fetchall()
        for channel_id, name in rows:
            item = rates.get(channel_id)
            if not item or item["status"] != "ok" or item["source"] not in AUTHORITATIVE_SOURCES:
                skipped.append({"channel_id": channel_id, "reason": "no_authoritative_rate"})
                continue
            suffix = format_rate(item["rate"])
            if suffix is None:
                skipped.append({"channel_id": channel_id, "reason": "invalid_rate"})
                continue
            expected = f"{content_name(name)}_{suffix}"
            if name == expected:
                continue
            conn.execute("BEGIN IMMEDIATE")
            updated = conn.execute(
                "UPDATE channels SET name = ? WHERE id = ? AND type = 1 AND status = 1",
                (expected, channel_id),
            ).rowcount
            if updated != 1:
                conn.rollback()
                skipped.append({"channel_id": channel_id, "reason": "channel_changed_during_sync"})
                continue
            conn.commit()
            changed.append({"channel_id": channel_id, "old_name": name, "new_name": expected})
    audit({"snapshot_generated_at": generated, "changed": changed, "skipped": skipped})
    print(json.dumps({"changed": len(changed), "skipped": len(skipped), "snapshot_generated_at": generated}, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
