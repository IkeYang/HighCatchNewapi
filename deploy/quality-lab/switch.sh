#!/usr/bin/env bash
# Run as root on an initialized lab. The database and published history stay in place.
set -euo pipefail
umask 077
root=/opt/highcatch-v7
data=/var/lib/highcatch-v7
release=$1
[[ $EUID == 0 && -L /opt/highcatch-v7/current && -d /var/lib/highcatch-v7/hcv7link && $release =~ ^[a-z0-9][a-z0-9.-]{0,62}$ ]]
cd "$root"
exec 9>"$root/.upgrade.lock"
flock -n 9
previous=$(readlink current)
[[ $previous =~ ^releases/[a-z0-9][a-z0-9.-]{0,62}$ && $(readlink reader) == current/reader ]]
[[ $(systemctl show highcatch-v7-test -p User --value) == hcv7lab ]]
[[ $(systemctl show highcatch-v7-history -p User --value) == hcv7read ]]
systemctl is-active --quiet highcatch-v7-history.timer
! systemctl is-active --quiet highcatch-v7-backfill.service || exit 1
[[ ! -e "$data/published/pressure" && -x "releases/$release/lab" ]]
[[ $(df --output=avail -BG "$data" | tail -1 | tr -cd 0-9) -gt 70 ]]
[[ $(awk '/^MemAvailable:/{print $2}' /proc/meminfo) -gt 5242880 ]]
files=(lab reader/guard.py reader/scripts/{v7_quality_history,v7_quality_monitor,dmit_quality}.py)
for dir in "$previous" "releases/$release"; do
  (
    cd "$dir"
    for item in "${files[@]}" SHA256SUMS; do
      [[ -f $item && ! -L $item && $(stat -c '%u' "$item") == 0 ]]
    done
    runuser -u hcv7lab -- test -x "$PWD/lab"
    for item in "${files[@]:1}"; do
      runuser -u hcv7read -- test -r "$PWD/$item"
    done
    nice -n 18 ionice -c3 sha256sum -c --strict SHA256SUMS
    python3 -B -c 'import sys, pathlib
for name in sys.argv[1:]:
    compile(pathlib.Path(name).read_bytes(), name, "exec")' "${files[@]:1}"
  )
done
if [[ $previous == "releases/$release" ]]; then
  echo "Already current"
  exit 0
fi

point_to() {
  ln -s "$1" ".current.$$"
  mv -Tf ".current.$$" current
}

switched=0
finish() {
  code=$?
  trap - EXIT
  if (( code && switched )); then
    echo "Reverting only V7 to $previous" >&2
    point_to "$previous" || echo "Restore the V7 link manually" >&2
    systemctl restart highcatch-v7-monitor.service highcatch-v7-test.service || echo "Check V7 services" >&2
  fi
  systemctl start highcatch-v7-history.timer || exit 1
  exit "$code"
}

# Data belongs to the lab users. Only this maintenance copy is root-only.
systemctl stop highcatch-v7-history.timer
trap finish EXIT
for i in {1..60}; do
  state=$(systemctl show highcatch-v7-history.service -p ActiveState --value)
  [[ $state == inactive || $state == failed ]] && break
  sleep 1
done
[[ $state == inactive || $state == failed ]]
dest="$root/backups/$(date -u +%Y%m%d-%H%M%S)-${previous##*/}"
install -d -m0700 "$root/backups" "$dest"
timeout 45s nice -n 18 ionice -c3 python3 -B - "$dest" <<'PY'
import contextlib, pathlib, sqlite3, sys
dest = pathlib.Path(sys.argv[1])
root = pathlib.Path('/var/lib/highcatch-v7')
for rel in ('hcv7lab/quality-lab.sqlite', 'hcv7read/history/replay.sqlite'):
    db = root / rel
    if db.is_symlink() or not db.is_file() or db.stat().st_nlink != 1:
        raise RuntimeError("invalid V7 data path")
    with contextlib.closing(sqlite3.connect(db.as_uri()+'?mode=ro', uri=True, timeout=2)) as src:
        with contextlib.closing(sqlite3.connect(dest / db.name)) as copy:
            src.backup(copy, pages=128)
            if copy.execute("PRAGMA quick_check").fetchone() != ("ok",):
                raise RuntimeError("V7 backup failed")
PY
install -m0600 "$data/published/replay.json" "$dest/replay.json"
# Rotate only complete, marked backups produced by this script. Keep at least
# four, all backups from the last week and any unrecognized files.
touch "$dest/.verified"
nice -n 18 ionice -c3 python3 -B - <<'PY'
import pathlib, re, time
root = pathlib.Path("/opt/highcatch-v7/backups")
expected = {".verified", "replay.json", "replay.sqlite", "quality-lab.sqlite"}
verified = []
for directory in root.iterdir():
    if (not re.fullmatch(r"[0-9]{8}-[0-9]{6}-[a-z0-9][a-z0-9.-]{0,62}", directory.name)
            or directory.is_symlink() or not directory.is_dir() or directory.stat().st_uid != 0):
        continue
    files = list(directory.iterdir())
    if ({file.name for file in files} == expected and
            all(not f.is_symlink() and f.is_file() and f.stat().st_uid == 0 and f.stat().st_nlink == 1 for f in files)):
        verified.append(directory)
for directory in sorted(verified, reverse=True)[4:]:
    if (directory / ".verified").stat().st_mtime < time.time() - 7 * 86400:
        for name in expected:
            (directory / name).unlink()
        directory.rmdir()
PY
echo "Private V7 backup verified in $dest"
switched=1
point_to "releases/$release"
systemctl restart highcatch-v7-monitor.service highcatch-v7-test.service
for i in {1..25}; do
  if curl --noproxy '*' -fsm2 http://127.0.0.1:19190/api/status 2>/dev/null |
      python3 -B -c 'import sys,json
body=sys.stdin.buffer.read()
if not body: sys.exit(1)
r=json.loads(body)
sys.exit(0 if r["success"] and r["data"]["version"]=="v7-lab-"+sys.argv[1] else 1)' "$release"; then
    systemctl is-active --quiet highcatch-v7-monitor.service
    # Check the socket locally without requiring a responsive upstream.
    runuser -u hcv7lab -- python3 -B -c 'import socket
with socket.socket(socket.AF_UNIX) as sock:
    sock.settimeout(3)
    sock.connect("/run/highcatch-v7/monitor.sock")'
    [[ $(readlink -e "/proc/$(systemctl show highcatch-v7-test -p MainPID --value)/exe") == "$root/releases/$release/lab" ]]
    echo "Ready v7-lab-$release"
    exit 0
  fi
  sleep 1
done
exit 1
