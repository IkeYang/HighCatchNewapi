#!/bin/bash
# Run on the approved host only with a checked bootstrap binary. The password
# hash and three owner keys arrive solely on stdin from issue.py over SSH.
set -euo pipefail
umask 077
dir=/etc/hcv7prod
state=/var/lib/hcv7prod
binary=${1:?absolute executable}
test -f "$dir/approved.json"
test -x "$binary"
if systemctl is-active --quiet hcv7prod.service
then
  echo 'Bootstrap requires an offline gateway' >&2
  exit 1
fi
install -d -o hcv7prod -g hcv7prod -m 700 "$state"
cd "$state"
if [[ ! -f "$dir/runtime" ]]
then
python3 - "$dir" <<'PY'
from pathlib import Path
import secrets,json,sys
directory=Path(sys.argv[1])
with (directory/'runtime').open('x') as f:
    print('HC_V7_BILLING_FAILOVER=true', file=f)
    print('HC_V7_TENANT_SECRET='+json.loads((directory/'approved.json').read_text())['tenant'], file=f)
    for k in ('SESSION_SECRET', 'CRYPTO_SECRET'):
        print(k+'='+secrets.token_hex(32), file=f)
PY
fi
if [[ ! -f gateway.sqlite ]]
then
  systemd-run --quiet --wait --collect --unit=hcv7prod-init -p User=hcv7prod -p Group=hcv7prod \
    -p WorkingDirectory="$state" -p UMask=0077 -p CPUQuota=80% -p MemoryMax=768M \
    -p MemorySwapMax=0 -p TasksMax=64 -p PrivateTmp=yes -p EnvironmentFile="$dir/runtime" \
    -E GOMAXPROCS=2 -E HC_V7_INIT_DB_ONLY=true -E SQLITE_PATH="$state/gateway.sqlite" \
    "$binary" --log-dir=
fi
python3 -B "$dir/seed.py" "$state/gateway.sqlite" "$dir"
if [[ ! -e channel-scheduler.json ]]
then
  printf '%s\n' '{"schema":1,"config":{"mode":"auto","probe_models":[]},"config_revision":1}' >channel-scheduler.json
  chown hcv7prod:hcv7prod channel-scheduler.json
fi
chown hcv7prod:hcv7prod gateway.sqlite
