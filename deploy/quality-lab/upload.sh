#!/usr/bin/env bash
# Run from the Linux build machine. Upload a new, inactive V7 release only.
set -euo pipefail
umask 077
release=$1
binary=$2
[[ $release =~ ^[a-z0-9][a-z0-9.-]{0,62}$ && -x $binary ]]
file "$binary" | grep -q 'x86-64.*statically linked'
here=$(cd "$(dirname "$0")" && pwd)
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
install -m0755 "$binary" "$stage/lab"
install -d -m0755 "$stage/reader" "$stage/reader/scripts"
install -m0644 "$here/guard.py" "$stage/reader/"
install -m0644 "$here"/../../scripts/{dmit_quality,v7_quality_history,v7_quality_monitor}.py "$stage/reader/scripts/"
cd "$stage"
sha256sum lab reader/guard.py reader/scripts/*.py > SHA256SUMS
tar -cf - lab reader SHA256SUMS | gzip -1 |
  ssh -T -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=12 bwh2 "release=$release;"'
    set -euo pipefail
    umask 022
    [[ -L /opt/highcatch-v7/current && -d /var/lib/highcatch-v7/hcv7link && $(uname -m) == x86_64 && $(systemctl show highcatch-v7-test -p User --value) == hcv7lab ]]
    [[ $(df --output=avail -BG /opt | tail -1 | tr -cd 0-9) -gt 80 ]]
    [[ $(awk "/^MemAvailable:/{print \$2}" /proc/meminfo) -gt 5242880 ]]
    [[ ! -e /var/lib/highcatch-v7/published/pressure ]]
    cd /opt/highcatch-v7/releases
    [[ ! -e $release ]]
    tmp=$(mktemp -d .upload.XXXXXXXX)
    trap "rm -rf -- $tmp" EXIT
    (cd "$tmp"
      nice -n 18 ionice -c3 tar -xzf - --no-same-owner --no-same-permissions
      nice -n 18 ionice -c3 sha256sum -c --strict SHA256SUMS)
    chmod 0755 "$tmp"
    mv -Tn "$tmp" "$release"
    [[ ! -d $tmp ]]
    trap - EXIT
  '
echo "Staged $release. The active V7 release is unchanged."
