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
# Optional coordinated gateway/reader protocol change. Reuse only the
# installed host-local approval. Never run the first-install workflow here.
reader_tag=${3:-}
old_reader=
new_reader=
if [[ -n $reader_tag ]]; then
  [[ $EUID == 0 && $reader_tag =~ ^[0-9a-f]{12}$ && $tag =~ ^[0-9a-f]{12}$ ]]
  old_reader=$(readlink cache)
  new_reader=releases/$reader_tag/cache
  [[ $old_reader =~ ^releases/[0-9a-f]{12}/cache$ ]]
  cmp /etc/hcv7prod/hcv7prod.service "$unit"
  systemctl is-active --quiet hcv7cache.socket
  for dir in "$old_reader" "$new_reader"; do
    [[ ! -L $dir && $(realpath -e "$dir") == "$PWD/$dir" && $(stat -c %u:%a "$dir") == 0:700 ]]
    (cd "$dir" && sha256sum -c --strict cache.sum)
    for file in reader.py usage.sql; do
      [[ -f $dir/$file && ! -L $dir/$file && $(stat -c %u "$dir/$file") == 0 ]]
      grep -Eq "^[0-9a-f]{64}  ${file//./[.]}$" "$dir/cache.sum"
    done
    cmp "$dir/hcv7prod.conf" /etc/systemd/system/hcv7prod.service.d/sub-cache.conf
    for file in hcv7cache.socket hcv7cache@.service; do cmp "$dir/$file" "/etc/systemd/system/$file"; done
  done
  [[ -f cache/policy.json && ! -L cache/policy.json && $(stat -c %u:%a cache/policy.json) == 0:600 ]]
  if [[ -e $new_reader/policy.json || -L $new_reader/policy.json ]]; then
    [[ -f $new_reader/policy.json && ! -L $new_reader/policy.json && $(stat -c %u:%a "$new_reader/policy.json") == 0:600 ]]
    cmp -s cache/policy.json "$new_reader/policy.json"
  fi
fi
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
  if [[ -n ${3:-} && $(readlink cache) != "$3" ]]; then
    ln -s "$3" ".cache-next-$$"
    mv -Tf ".cache-next-$$" cache
  fi
  ln -s "$1" ".next-$$"
  mv -Tf ".next-$$" current
  if ! cmp -s "$2" "$unit"; then
    [[ -z $reader_tag ]] || return 1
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
if [[ "$old" == "$target" && "$old_reader" == "$new_reader" ]]; then
  health "$tag" "$check_mode"
  exit 0
fi
backup=$(nice -n 15 ionice -c3 python3 /etc/hcv7prod/backup.py release)
python3 -IB /etc/hcv7prod/backup.py verify "${backup##*/}"
printf 'Backup %s\n' "$backup"
if [[ -n $reader_tag ]]; then
  [[ $(cat "$backup/cache") == "$old_reader" && $(cat "$backup/current") == "$old" ]]
  if [[ ! -e $new_reader/policy.json ]]; then
    install -m 600 cache/policy.json "$new_reader/policy.json"
  fi
  cmp -s cache/policy.json "$new_reader/policy.json"
  pending=$(find /var/lib/hcv7prod/journal -maxdepth 1 -type f -name '*.json' -print -quit)
  [[ ! -e /var/lib/hcv7prod/pressure && -z $pending ]]
  connections=$(ss -Htn state established 'sport = :13389')
  [[ -z $connections ]]
fi
rollback() {
  trap - ERR
  switch_to "$old" "$backup/hcv7prod.service" "$old_reader"
  minimum=0 protected=0
  health "${old#releases/}" legacy
  exit 1
}
trap rollback ERR
switch_to "$target" /etc/hcv7prod/hcv7prod.service "$new_reader"
health "$tag" "$check_mode"
if [[ -n $reader_tag ]]; then
  [[ $(readlink cache) == "$new_reader" ]]
  systemctl is-active --quiet hcv7cache.socket
  # A successful socket connection is insufficient. When moving to schema 3
  # verify publication of a private, current snapshot without triggering a pull.
  if grep -q 'cache-v3' "$new_reader/reader.py"; then
    python3 -IB - <<'PY'
import json,sqlite3,sys,time
for _ in range(35):
    db=sqlite3.connect('file:/var/lib/hcv7prod/gateway.sqlite?mode=ro',uri=True,timeout=1)
    db.execute("PRAGMA query_only=ON")
    rows=db.execute("SELECT document FROM pool_facts WHERE kind IN ('sub_cache_site_60m','sub_cache_sync') ORDER BY revision DESC,kind ASC LIMIT 1").fetchone()
    db.close()
    state=json.loads(rows[0]) if rows else {}
    if not state.get('enabled',True) and not state.get('pending'):
        sys.exit(0)
    batch=state.get('batch') or {}
    if batch.get('schema')==3 and not state.get('failure') and 0<=time.time()-batch['as_of']<900:
        print('Fresh V7 cache batch',batch['as_of'],'verified',batch['verified'])
        sys.exit(0)
    time.sleep(1)
sys.exit('V7 cache batch not available')
PY
  fi
fi
trap - ERR
