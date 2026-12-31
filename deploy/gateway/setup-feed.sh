#!/bin/bash
# Run on BWH2 as root, from a verified release directory. Leave the lab's
# executable, credentials, listener, tunnel, data and original units in place.
set -euo pipefail
umask 077
[[ $(id -u) = 0 && $(hostname) = "$(cat /etc/hcv7prod/host)" ]]
root=/opt/hcv7prod
dir=$(pwd -P)
[[ $dir == "$root/releases/"* && -r reader/v7_gateway_feed.py ]]
test -x /usr/lib/systemd/systemd-socket-proxyd
systemctl is-active --quiet highcatch-v7-history.timer
systemctl is-active --quiet highcatch-v7-tunnel.service
test ! -L /var/lib/hcv7-feed
test ! -e /var/lib/highcatch-v7/published/pressure
python3 -B - reader/*.py <<'PY'
from pathlib import Path
import sys
for f in sys.argv[1:]:
    compile(Path(f).read_bytes(), f, "exec")
PY
for account in hcv7prod hcv7edge; do
  if ! id "$account" &>/dev/null; then
    useradd --system --no-create-home --user-group --shell /sbin/nologin --home-dir /nonexistent "$account"
  fi
  [[ $(id -gn "$account") = "$account" && $(getent passwd "$account" | cut -d: -f7) = /sbin/nologin ]]
done
install -d -m2750 -o hcv7read -g hcv7prod /var/lib/hcv7-feed
install -d -m0700 "$root/backups"
d="$root/backups/lab-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir "$d"
readlink -e /opt/highcatch-v7/current > "$d/original"
readlink -e "$root/reader" > "$d/reader" || :
cp -a /etc/highcatch-v7 "$d/"
cp -a /etc/systemd/system/highcatch-v7-* /etc/systemd/system/hcv7.slice "$d/"
nice -n 15 ionice -c3 cp -a "$(cat "$d/original")" "$d/lab"
timeout 45 nice -n 15 ionice -c3 python3 -B - "$d" <<'PY'
import contextlib, pathlib, sqlite3, sys
d=pathlib.Path(sys.argv[1])
for f in ('hcv7read/history/replay.sqlite','hcv7lab/quality-lab.sqlite'):
    p=pathlib.Path('/var/lib/highcatch-v7')/f
    assert p.is_file() and not p.is_symlink()
    with contextlib.closing(sqlite3.connect(p.as_uri()+'?mode=ro',uri=True, timeout=2)) as db:
        with contextlib.closing(sqlite3.connect(d/p.name)) as copy:
            db.backup(copy,pages=128)
            assert copy.execute('PRAGMA quick_check').fetchone()==('ok',)
PY
cp /var/lib/highcatch-v7/published/replay.json "$d/"
touch "$d/verified"
echo "verified lab backup $d"
ln -s "$dir/reader" "$root/.reader-$$"
mv -Tf "$root/.reader-$$" "$root/reader"
for service in history monitor; do
  path="/etc/systemd/system/highcatch-v7-$service.service.d"
  install -d -m0755 "$path"
  install -m0644 "systemd/$service.conf" "$path/hcv7-feed.conf"
done
install -m0644 systemd/hcv7proxy.{service,socket} /etc/systemd/system/
systemctl daemon-reload
# The existing timer is the only writer. Wait for its regular publication.
before=$(date +%s)
for i in {1..50}; do
  [[ -e /var/lib/hcv7-feed/summary.json && $(stat -c %Y /var/lib/hcv7-feed/summary.json) -ge $before ]] && break
  sleep 2
done
[[ -e /var/lib/hcv7-feed/summary.json && $(stat -c %Y /var/lib/hcv7-feed/summary.json) -ge $before ]]
runuser -u hcv7prod -- test -r /var/lib/hcv7-feed/gateway.json
systemctl restart highcatch-v7-monitor.service
systemctl enable --now hcv7proxy.socket
runuser -u hcv7prod -- curl -fsS -m8 --unix-socket /run/hcv7proxy/monitor.sock http://monitor/summary | python3 -B -c 'import sys,json
s=json.load(sys.stdin)
assert s["connected"] and not s["demo"]
print({k:s[k] for k in ("as_of","channels","combinations","valid_scores","open_alerts")})'
