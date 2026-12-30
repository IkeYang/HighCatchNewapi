#!/usr/bin/env python3
"""ExecCondition for the isolated lab. Only ever writes the lab's own files."""
import http.client
import json
import os
from pathlib import Path
import shutil
import time

STATE = Path("/var/lib/highcatch-v7/hcv7read/guard.json")
PUBLISH = Path("/var/lib/highcatch-v7/published")
GIB = 1 << 30


def measure(path, sample, limit=1 << 20):
    # Four private 1 MiB segments. Never copy upstream values or free-form errors.
    fields = ("at", "cpu", "load", "wait", "available", "usage", "free", "inodes",
              "health_failures", "busy", "sub_ms", "v1_ms", "skip", "swap", "pswpin", "pswpout")
    row = {k: sample[k] for k in fields if type(sample.get(k)) in (bool, int, float)}
    raw = (json.dumps(row, separators=(",", ":")) + "\n").encode("ascii")
    try:
        if path.is_file() and path.stat().st_size + len(raw) > limit:
            for i in (3, 2, 1):
                prev = Path(f"{path}.{i - 1}") if i > 1 else path
                if prev.exists():
                    prev.replace(f"{path}.{i}")
        fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, "ab") as out:
            out.write(raw)
    except OSError:
        pass  # Diagnostics are expendable. The pressure marker takes priority.


def health(port, route):
    start = time.monotonic()
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=1.0)
    try:
        conn.request("GET", route)
        result = conn.getresponse()
        return round((time.monotonic() - start) * 1000, 3) if result.status == 200 else -1
    except (OSError, http.client.HTTPException):
        return -1
    finally:
        conn.close()


def decision(sample, previous):
    # In a degraded state freeze backfills/replays and keep only sparse,
    # bounded incremental reads. Critical headroom always wins.
    severe = (sample["available"] < 4 * GIB or sample["free"] < 65 * GIB
              or sample["inodes"] < 200_000 or sample["usage"] > 890 << 20)
    busy = (sample["load"] > 0.7 * sample["cpus"] or sample["wait"] > .1 or sample["cpu"] > .70
            or sample["usage"] > 690 << 20 or sample["available"] < 5 * GIB
            or sample["free"] < 70 * GIB or sample["health_failures"] >= 2)
    sample["busy"] = previous.get("busy", 0) + 1 if busy else 0
    pause = severe or sample["busy"] >= 2 or sample["health_failures"] >= 2
    return pause, severe or (pause and sample["busy"] % 5 != 0)


def main():
    try:
        old = json.loads(STATE.read_bytes())
    except (FileNotFoundError, ValueError):
        old = {}
    now = int(time.time())
    with open("/proc/stat", encoding="ascii") as f:
        values = [int(n) for n in f.readline().split()[1:9]]
    total, wait, idle = sum(values), values[4], values[3]
    elapsed = total - old.get("total", total)
    idle_ticks = idle - old.get("idle", idle)
    waiting = wait - old.get("iowait", wait)
    cpu = max(0, min(1, 1 - (idle_ticks+waiting)/elapsed)) if elapsed > 0 and "idle" in old else 0
    memory = {s.split()[0]: int(s.split()[1]) * 1024 for s in Path("/proc/meminfo").read_text().splitlines()}
    usage = Path("/sys/fs/cgroup/hcv7.slice/memory.current")
    out = dict(at=now, total=total, idle=idle, cpu=cpu, iowait=wait, available=memory["MemAvailable:"],
               wait=waiting/elapsed if elapsed > 0 else 0,
               cpus=os.cpu_count() or 1, load=os.getloadavg()[1], free=shutil.disk_usage(PUBLISH).free,
               usage=int(usage.read_text()), inodes=os.statvfs(PUBLISH).f_favail,
               last_health=old.get("last_health", 0), health_failures=old.get("health_failures", 0))
    out["swap"] = memory["SwapTotal:"] - memory["SwapFree:"]
    try:
        with open("/proc/vmstat", encoding="ascii") as vm:
            for line in vm:
                if line.startswith(("pswpin ", "pswpout ")):
                    key, pages = line.split()
                    out[key] = int(pages)
    except (OSError, ValueError):
        pass
    if now - out["last_health"] >= 300:
        sub = health(18080, "/health")
        v1 = health(8006, "/api/status")
        ok = 0 <= sub < 750 and 0 <= v1 < 750
        out.update(sub_ms=sub, v1_ms=v1, last_health=now,
                   health_failures=0 if ok else out["health_failures"]+1)
    pause, skip = decision(out, old)
    marker = PUBLISH / "pressure"
    if pause:
        marker.touch(mode=0o640)
        print("quality_lab_pressure", "skip" if skip else "incremental_only")
    else:
        marker.unlink(missing_ok=True)
    tmp = STATE.with_suffix(".tmp")
    tmp.write_text(json.dumps(out), encoding="ascii")
    tmp.replace(STATE)
    measure(STATE.with_name('resources.jsonl'), dict(out, skip=skip))
    return int(skip)


if __name__ == "__main__":
    raise SystemExit(main())
