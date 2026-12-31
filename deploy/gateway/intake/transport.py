"""BWH2 single-use socket transport. No command accepts or prints keys."""
import ipaddress
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys


def permitted(query, policy):
    if not isinstance(query, list) or not 1 <= len(query) <= 32:
        return False
    if type(policy['after']) is not int or policy['after'] < 1:
        return False
    seen = set()
    for item in query:
        if set(item) != {'id', 'revision'}:
            return False
        n, revision = item['id'], item['revision']
        if (type(n) is not int or n <= 0 or n in seen or not isinstance(revision, str)
                or not re.fullmatch(r'[A-Za-z0-9_./:+@-]{1,128}', revision)):
            return False
        if n <= policy['after'] and not any(
            a['id'] == n and a['revision'] == revision for a in policy['approved']
        ):
            return False
        seen.add(n)
    return True


def serve():
    if not all(stat.S_ISSOCK(os.fstat(fd).st_mode) for fd in (0, 1)):
        return 1
    folder = Path(os.environ['CREDENTIALS_DIRECTORY'])
    ip = str(ipaddress.IPv4Address((folder/'peer').read_text().strip()))
    raw = sys.stdin.buffer.read(16385)
    if len(raw) > 16384 or not permitted(json.loads(raw), json.loads((folder/'policy.json').read_bytes())):
        return 1
    command = ['/usr/bin/ssh', '-F', '/dev/null', '-T', '-i', str(folder/'identity'),
               '-oIdentitiesOnly=yes', '-oBatchMode=yes', '-oStrictHostKeyChecking=yes',
               '-oHostKeyAlgorithms=ssh-ed25519', '-oConnectTimeout=6', '-oForwardAgent=no',
               '-oGlobalKnownHostsFile=/dev/null', '-oUserKnownHostsFile='+str(folder/'known_hosts'),
               '-oClearAllForwardings=yes', 'hcv7share@'+ip, 'enrol-v1']
    result = subprocess.run(command, input=raw, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, timeout=13, check=False)
    if result.returncode != 0:
        return 21
    if not 2 <= len(result.stdout) <= 192*1024:
        return 22
    sys.stdout.buffer.write(result.stdout)
    return 0


if __name__ == '__main__':
    try:
        sys.exit(serve())
    except Exception:
        sys.exit(1)
