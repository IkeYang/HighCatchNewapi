#!/usr/bin/env bash
# Read through an administrator SSH session. Do not dump service environments or journals.
set -euo pipefail
[[ $EUID == 0 && -L /opt/highcatch-v7/current && -d /var/lib/highcatch-v7/hcv7link ]]
[[ $(systemctl show highcatch-v7-test -p User --value) == hcv7lab ]]
[[ $(systemctl show highcatch-v7-history -p User --value) == hcv7read ]]
date -u
readlink /opt/highcatch-v7/current
systemctl show highcatch-v7-{tunnel.service,monitor.socket,monitor.service,history.timer,history.service,test.service} \
  -p Id -p ActiveState -p SubState -p Result -p NRestarts -p UnitFileState -p LastTriggerUSec
systemctl show hcv7.slice -p MemoryCurrent -p MemoryPeak -p MemoryHigh -p MemoryMax -p CPUQuotaPerSecUSec -p TasksCurrent
cat /sys/fs/cgroup/hcv7.slice/memory.events
grep -E '^(MemAvailable|SwapFree):' /proc/meminfo
df -h /var/lib/highcatch-v7
df -i /var/lib/highcatch-v7
nice -n 18 ionice -c3 python3 -B - <<'PY'
import datetime as dt
from pathlib import Path
import re
import sqlite3
import time
root = Path("/var/lib/highcatch-v7")
db = root / "hcv7read/history/replay.sqlite"
snapshot = root / "published/replay.json"
with sqlite3.connect(db.as_uri() + "?mode=ro", uri=True, timeout=1) as conn:
    ts, seq = conn.execute("SELECT synced,generation FROM publication WHERE id=1").fetchone()
with snapshot.open("rb") as f:
    stamp = re.search(rb'"synced_ms":(\d+)', f.read(256))
print("generation", seq, "published_ms", ts, "age_s", round(time.time()-ts/1000),
      "sqlite_bytes", db.stat().st_size, "snapshot_bytes", snapshot.stat().st_size)
print("Beijing", dt.datetime.fromtimestamp(ts/1000, dt.timezone(dt.timedelta(hours=8))).isoformat())
print("pressure", (root / "published/pressure").exists())
if not stamp or int(stamp.group(1)) != ts:
    print("Publication in progress or inconsistent. Recheck after the next timer tick.")
if time.time()-ts/1000 > 480:
    print("Stale publication. Check the V7 reader.")
PY
curl --noproxy '*' -fsS --max-time 4 http://127.0.0.1:19190/api/status |
  python3 -B -c 'import json,sys; r=json.load(sys.stdin); print("lab",r["success"],r["data"]["version"])'
# Only the local private reader can make the two read-only upstream calls.
runuser -u hcv7lab -- curl --noproxy '*' -fsS --max-time 15 --unix-socket /run/highcatch-v7/monitor.sock http://monitor/summary |
  python3 -B -c 'import json,sys; d=json.load(sys.stdin); print({k:d.get(k) for k in ("as_of","connected","channels","combinations","valid_scores","open_alerts","in_progress","in_monitoring_window")})'
