#!/bin/bash
# Install the private reader and V7 backup integration only. Gateway promotion
# remains separate so the socket can be tested before any request can use it.
set -Eeuo pipefail
umask 077
tag=${1:?release tag}
action=${2:-install}
[[ $EUID == 0 && $tag =~ ^[0-9a-f]{12}$ && $(hostname) == admired-ponies-2.localdomain ]]
cd /opt/hcv7prod
exec 9>/run/hcv7prod-release.lock
flock -n 9
release=releases/$tag
reader=$release/cache
etc=/etc/hcv7prod
units=/etc/systemd/system
drop=$units/hcv7prod.service.d/sub-cache.conf
[[ -d $release && ! -L $release && -d $reader && ! -L $reader && ! -L $release/ops ]]
[[ $(stat -c %u:%a "$reader") == 0:700 && $(stat -c %u:%a "$release") == 0:755 ]]
(cd "$release" && sha256sum -c --strict SHA256SUMS)
(cd "$reader" && sha256sum -c --strict cache.sum)
(cd "$release/ops" && sha256sum -c --strict ops.sum)
set_ops() {
    local target=$1
    ln -s "$target" ".cache-ops-$$"
    mv -Tf ".cache-ops-$$" ops
    install -m 0600 "$target/backup.py" "$etc/.cache-backup-$$"
    mv -Tf "$etc/.cache-backup-$$" "$etc/backup.py"
}
detach() {
    local prior=$1
    [[ $prior =~ ^releases/[a-z0-9-]+/ops$ && $prior != "$release/ops" ]]
    if [[ -e $units/hcv7cache.socket ]]; then
        systemctl disable --now hcv7cache.socket
    fi
    rm -f -- "$drop" "$units/hcv7cache.socket" "$units/hcv7cache@.service"
    if [[ $(readlink cache || true) == "$reader" ]]; then unlink cache; fi
    if [[ $(readlink ops) == "$release/ops" ]]; then set_ops "$prior"; fi
    systemctl daemon-reload
}
if [[ $action == detach ]]; then
    # First switch the gateway back to its previous release with switch.sh.
    [[ $(readlink cache) == "$reader" && $(readlink ops) == "$release/ops" ]]
    [[ $(readlink current) == "$(cat "$reader/previous-gateway")" ]]
    cmp "$reader/hcv7prod.conf" "$drop"
    for name in hcv7cache.socket hcv7cache@.service; do cmp "$reader/$name" "$units/$name"; done
    detach "$(cat "$reader/previous-ops")"
    exit 0
fi
[[ $action == install ]]
if [[ $(readlink cache || true) == "$reader" ]]; then
    cmp "$reader/hcv7prod.conf" "$drop"
    for name in hcv7cache.socket hcv7cache@.service; do cmp "$reader/$name" "$units/$name"; done
    [[ $(readlink ops) == "$release/ops" && -s $reader/policy.json ]]
    systemctl is-enabled --quiet hcv7cache.socket
    systemctl is-active --quiet hcv7cache.socket
    exit 0
fi
for path in cache "$drop" "$units/hcv7cache.socket" "$units/hcv7cache@.service" /run/hcv7cache/cache.sock; do
    [[ ! -e $path && ! -L $path ]]
done
prior=$(readlink ops)
[[ $prior =~ ^releases/[a-z0-9-]+/ops$ && $prior != "$release/ops" ]]
[[ $(readlink current) =~ ^releases/[a-z0-9-]+$ && $(readlink current) != "$release" ]]
cmp ops/backup.py "$etc/backup.py"
for name in archive.py business.py guard.py hcv7{guard,backup}.{service,timer} hcv7archive.service; do
    cmp "ops/$name" "$release/ops/$name"
done
backup=$(nice -n 15 ionice -c3 python3 -IB "$etc/backup.py" release)
python3 -IB "$etc/backup.py" verify "${backup##*/}"
printf 'Before reader %s\n' "$backup"
printf '%s\n' "$prior" > "$reader/previous-ops"
readlink current > "$reader/previous-gateway"
python3 -IB "$reader/origin.py" "$reader/.policy-$$"
mv -Tf "$reader/.policy-$$" "$reader/policy.json"
trap 'trap - ERR; detach "$prior"; exit 1' ERR
ln -s "$reader" cache
install -m 0644 "$reader/hcv7cache.socket" "$reader/hcv7cache@.service" "$units/"
install -m 0644 "$reader/hcv7prod.conf" "$drop"
set_ops "$release/ops"
systemctl daemon-reload
systemctl --no-reload enable --now hcv7cache.socket
systemctl is-active --quiet hcv7cache.socket
trap - ERR
