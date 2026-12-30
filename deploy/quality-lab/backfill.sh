#!/usr/bin/env bash
# Run via the pinned BWH2 administrator login. Never shorten retention in place.
set -euo pipefail
umask 077
[[ $EUID == 0 && -L /opt/highcatch-v7/current && -d /var/lib/highcatch-v7/hcv7link && $# == 0 ]]
root=/opt/highcatch-v7
data=/var/lib/highcatch-v7
exec 9>"$root/.upgrade.lock"
flock -n 9
[[ $(systemctl show highcatch-v7-history -p User --value) == hcv7read ]]
[[ $(systemctl show highcatch-v7-tunnel -p User --value) == hcv7link ]]
systemctl is-active --quiet highcatch-v7-history.timer
systemctl is-active --quiet highcatch-v7-tunnel.service
[[ ! -e $data/published/pressure && -e $data/hcv7read/history/replay.sqlite ]]
[[ $(df --output=avail -BG "$data" | tail -1 | tr -cd 0-9) -gt 70 ]]
[[ $(awk '/^MemAvailable:/{print $2}' /proc/meminfo) -gt 5242880 ]]
# Keep the maintenance command independent of the login after systemd accepts
# the bounded job. A dropped connection can restart the timer safely (same lock).
trap 'systemctl start highcatch-v7-history.timer' EXIT
systemctl stop highcatch-v7-history.timer
for i in {1..60}; do
  state=$(systemctl show highcatch-v7-history.service -p ActiveState --value)
  [[ $state == inactive || $state == failed ]] && break
  sleep 1
done
[[ $state == inactive || $state == failed ]]
systemd-run --quiet --collect --wait --pipe --unit=highcatch-v7-backfill \
  --slice=hcv7.slice -p User=hcv7read -p Group=hcv7lab -p UMask=0077 \
  -p Nice=14 -p IOSchedulingClass=idle -p CPUQuota=35% \
  -p MemoryHigh=128M -p MemoryMax=192M -p TasksMax=8 \
  -p RuntimeMaxSec=195 -p TimeoutStopSec=4 -p LimitCORE=0 \
  -p LoadCredential=quality.read:/etc/highcatch-v7/private/quality.read \
  -p Environment=QUALITY_TUNNEL_USER=hcv7link -p NoNewPrivileges=yes \
  -p ProtectSystem=strict -p ProtectHome=yes -p PrivateDevices=yes -p PrivateTmp=yes \
  -p "ReadWritePaths=$data/hcv7read $data/published" \
  -p "InaccessiblePaths=$data/hcv7lab $data/hcv7link" \
  -p IPAddressDeny=any -p IPAddressAllow=127.0.0.1/32 \
  /usr/bin/flock -n "$data/hcv7read/history.lock" /bin/bash -ec '
    /usr/bin/python3 -B /opt/highcatch-v7/reader/guard.py
    test ! -e /var/lib/highcatch-v7/published/pressure
    exec /usr/bin/python3 -B /opt/highcatch-v7/reader/scripts/v7_quality_history.py \
      --state-dir /var/lib/highcatch-v7/hcv7read/history \
      --share-dir /var/lib/highcatch-v7/published \
      --replay --monitor-cohort --days 8 --backfill'
