#!/bin/bash
set -Eeuo pipefail
umask 077
tag=${1:?release tag required}
[[ "$tag" =~ ^[a-z0-9-]+$ && $(hostname) = "$(cat /etc/hcv7prod/host)" ]]
check_mode=${2:-current}
[[ "$check_mode" = current || "$check_mode" = legacy ]]
cd /opt/hcv7prod
exec 9>/run/hcv7prod-release.lock
flock -n 9
target=releases/$tag
old=$(readlink current)
[[ $old =~ ^releases/[a-z0-9-]+$ ]]
for dir in "$target" "$old"; do
  test -x "$dir/highcatch" && test ! -L "$dir/highcatch"
  (cd "$dir" && sha256sum -c --strict SHA256SUMS)
done
unit=/etc/systemd/system/hcv7prod.service
# Record the number of working scopes before switching. An operator may
# intentionally have paused a model. Never promote it as part of a release.
minimum=$(python3 - <<'PY'
import http.client,json
try:
    c=http.client.HTTPConnection('127.0.0.1',19207,timeout=2)
    c.request('GET','/api/status')
    state=json.load(c.getresponse())['data'].get('v7_readiness',{})
    print(int(state.get('routable',0)), int(state.get('protected',0)))
except (OSError,ValueError,TypeError,KeyError,http.client.HTTPException):
    print(0,0)
PY
)
read -r minimum protected <<<"$minimum"
switch_to() {
  ln -s "$1" ".next-$$"
  mv -Tf ".next-$$" current
  if ! cmp -s "$2" "$unit"; then
    install -m644 "$2" "$unit"
    systemctl daemon-reload
  fi
  systemctl restart hcv7prod.service
}
health() {
  python3 - "$1" "$minimum" "${2:-current}" "$protected" <<'PY'
import http.client,json,time,sys
for _ in range(35):
    try:
        c=http.client.HTTPConnection('127.0.0.1',19207,timeout=2)
        c.request('GET','/api/status')
        resp=c.getresponse()
        data=json.load(resp)['data']
        if resp.status==200 and data['version']=='v7-'+sys.argv[1] and data['setup'] and not data.get('quality_lab'):
            ready=data.get('v7_readiness')
            if ready is None and sys.argv[3]=='legacy':
                print('Previous release HTTP recovered',data['version'])
                sys.exit(0)
            if ready and ready['leader'] and ready['ledger'] and ready['published'] and \
                    ready['routable'] >= int(sys.argv[2]) and ready['protected'] >= int(sys.argv[4]):
                print('Healthy',data['version'],'routable',ready['routable'],'armed',ready['armed'])
                sys.exit(0)
    except (OSError,ValueError,KeyError,TypeError,http.client.HTTPException):
        pass
    time.sleep(1)
sys.exit(1)
PY
}
if [[ "$old" == "$target" ]]; then
  health "$tag" "$check_mode"
  exit 0
fi
backup=$(nice -n 15 ionice -c3 python3 /etc/hcv7prod/backup.py release)
python3 -IB /etc/hcv7prod/backup.py verify "${backup##*/}"
printf 'Backup %s\n' "$backup"
rollback() {
  trap - ERR
  switch_to "$old" "$backup/hcv7prod.service"
  minimum=0 protected=0
  health "${old#releases/}" legacy
  exit 1
}
trap rollback ERR
switch_to "$target" /etc/hcv7prod/hcv7prod.service
health "$tag" "$check_mode"
trap - ERR
