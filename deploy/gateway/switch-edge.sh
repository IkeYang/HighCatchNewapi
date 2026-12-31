#!/bin/bash
# Switch only the V7 public listener. The private console, TLS identity and
# every other listener on the host remain in place.
set -Eeuo pipefail
umask 077
tag=${1:?release tag required}
[[ "$tag" =~ ^[a-z0-9-]+$ && $(hostname) = "$(cat /etc/hcv7prod/host)" ]]
cd /opt/hcv7prod
exec 9>/run/hcv7prod-release.lock
flock -n 9
next=releases/$tag
prev=$(readlink edge)
[[ "$prev" =~ ^releases/[a-z0-9-]+$ ]]
for dir in "$next" "$prev"; do
    test -x "$dir/edge" && test ! -L "$dir/edge"
    (cd "$dir" && sha256sum -c --strict edge.sum)
done
ip=$(python3 -IB -c 'import ipaddress; print(ipaddress.IPv4Address(open("/etc/hcv7prod/ipv4").read().strip()))')
openssl verify -purpose sslserver -verify_ip "$ip" \
    -CAfile /etc/hcv7prod/highcatch-v7-ca.pem /etc/hcv7prod/server.crt
probe() {
    python3 - "$ip" <<'PY'
import http.client
import ssl
import sys
import time

context = ssl.create_default_context(cafile='/etc/hcv7prod/highcatch-v7-ca.pem')
for _ in range(12):
    try:
        client = http.client.HTTPSConnection(sys.argv[1], 13389, timeout=3, context=context)
        for path, expected in (('/v1/models', 401), ('/api/status', 404)):
            client.request('GET', path)
            with client.getresponse() as resp:
                resp.read(2048)
                if resp.status != expected:
                    raise ValueError('Unexpected status')
        client.close()
        sys.exit(0)
    except (OSError, ValueError, http.client.HTTPException):
        time.sleep(1)
sys.exit(1)
PY
}
switch_edge() {
    ln -s "$1" ".edge-$$"
    mv -Tf ".edge-$$" edge
    systemctl restart hcv7edge.service
    probe
}
if [[ "$next" == "$prev" ]]; then
    probe
    exit 0
fi
backup=$(nice -n 15 ionice -c3 python3 /etc/hcv7prod/backup.py release)
python3 -IB /etc/hcv7prod/backup.py verify "${backup##*/}"
printf 'Backup %s\n' "$backup"
rollback() {
    trap - ERR
    switch_edge "$prev"
    exit 1
}
trap rollback ERR
switch_edge "$next"
trap - ERR
printf 'Healthy %s\n' "$next/edge"
