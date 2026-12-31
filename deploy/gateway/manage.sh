#!/bin/bash
# A manual console for this operator only. The public API never uses it.
set -euo pipefail
umask 077
dir="$HOME/.config/highcatch-v7"
socket="$dir/console.sock"
port=${HC_V7_ADMIN_PORT:-19207}
[[ "$port" =~ ^[1-9][0-9]{3,4}$ && "$port" -le 65535 ]]
[[ -d "$dir" && ! -L "$dir" && -O "$dir" && $(stat -c %a "$dir") = 700 ]]
[[ ! -L "$socket" && ( ! -e "$socket" || ( -S "$socket" && -O "$socket" ) ) ]]
ssh_args=(-S "$socket" -oBatchMode=yes -oStrictHostKeyChecking=yes -oConnectTimeout=10)
active() { ssh "${ssh_args[@]}" -O check bwh2 >/dev/null 2>&1; }
case "${1:-open}" in
  open)
    if ! active; then
      proxy=()
      if [[ "${2:-}" = --clash ]]; then
        # Pass only the SSH transport to the configured loopback proxy.
        # The SSH endpoint and TLS trust are unchanged.
        [[ $(gsettings get org.gnome.system.proxy.socks host) = "'127.0.0.1'" ]]
        socks=$(gsettings get org.gnome.system.proxy.socks port)
        [[ "$socks" =~ ^[1-9][0-9]{1,4}$ && "$socks" -le 65535 ]]
        proxy=(-o "ProxyCommand=nc -X 5 -x 127.0.0.1:$socks %h %p")
      elif [[ $# -ge 2 ]]; then
        exit 2
      fi
      timeout 30s ssh "${ssh_args[@]}" "${proxy[@]}" -fNTM \
        -oExitOnForwardFailure=yes -oServerAliveInterval=30 -oServerAliveCountMax=3 \
        -L "127.0.0.1:$port:127.0.0.1:19207" bwh2
    fi
    ;;
  status) active || { echo 'No V7 management connection.'; exit 1; } ;;
  close)
    if active; then ssh "${ssh_args[@]}" -O exit bwh2; fi
    exit 0
    ;;
  *) echo 'Usage: manage.sh open [--clash] | status | close' >&2; exit 2 ;;
esac
python3 -IB - "$port" <<'PY'
import http.client, json, sys
port = int(sys.argv[1])
client = http.client.HTTPConnection('127.0.0.1', port, timeout=6)
client.request('GET', '/api/status')
response = client.getresponse()
data = json.load(response)['data']
if response.status != 200 or data.get('quality_lab') or not data.get('setup') or 'v7_readiness' not in data:
    sys.exit('Check V7 listener and local console port.')
print('http://127.0.0.1:%d' % port, data['version'], data['v7_readiness'])
PY
