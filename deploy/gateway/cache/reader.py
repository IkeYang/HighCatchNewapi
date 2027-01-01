"""BWH2 socket-activated, aggregate-only SUB reader. No browser parameters."""
import hmac
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import time

HOME = Path(__file__).resolve().parent
POOL = {42: 'R', 58: 'F', 92: 'K'}
MODELS = ('gpt-6.2-sol', 'gpt-6.3-astra')
PG = ('-c default_transaction_read_only=on -c statement_timeout=1300 -c lock_timeout=150 '
      '-c application_name=hcv7_cache_only -c max_parallel_workers_per_gather=0 -c work_mem=1MB -c jit=off')


def headroom():
    def ticks():
        v = [int(s) for s in Path('/proc/stat').read_text().splitlines()[0].split()[1:9]]
        return sum(v), v[3]
    m = int(Path('/proc/meminfo').read_text().split('MemAvailable:')[1].split()[0])
    if m < 4 * 1024 * 1024 or os.getloadavg()[0] > os.cpu_count() * .75:
        return False
    total, idle = ticks()
    time.sleep(.2)
    after, free = ticks()
    return (free - idle) >= max(1, after - total) * .25


def select_cache(policy, raw):
    pairs = {(p['gid'], p['id']): p for p in policy['pairs']}
    if not 1 <= len(pairs) <= 96 or len(pairs) != len(policy['pairs']):
        raise ValueError()
    at = raw['as_of']
    if type(at) is not int or not 0 <= time.time() - at < 30:
        raise ValueError()
    verified = 0
    links = []
    rows = []
    for account in raw['accounts']:
        gid, ident = account['gid'], account['id']
        source = pairs.pop((gid, ident))
        matched = hmac.compare_digest(account['proof'] or '', source['proof'])
        links.append(dict(pool=POOL[gid], channel_id=ident, revision=source['revision'],
                          state='verified' if matched else 'changed'))
        if not matched:
            continue
        verified += 1
        seen = set()
        for s in account['samples']:
            model = s['model']
            if model not in MODELS or model != s['actual_model'] or model in seen:
                raise ValueError()
            seen.add(model)
            if any(type(s[k]) is not int for k in ('input', 'cached', 'requests', 'latest')):
                raise ValueError()
            if not (0 <= s['cached'] <= s['input'] <= 10**15 and
                    0 < s['requests'] <= min(10**7, s['input']) and at-3600 <= s['latest'] <= at):
                raise ValueError()
            rows.append(dict(pool=POOL[gid], channel_id=ident, revision=source['revision'],
                             model=model, actual_model=model, requests=s['requests'],
                             input=s['input'], cached=s['cached'], latest=s['latest']))
    for (gid, ident), source in pairs.items():
        links.append(dict(pool=POOL[gid], channel_id=ident, revision=source['revision'], state='unavailable'))
    return dict(schema=1, as_of=at, scope=len(policy['pairs']), verified=verified, links=links,
                unavailable=len(pairs), changed=len(raw['accounts'])-verified, rows=rows)


def collect(policy):
    if not re.fullmatch('[a-f0-9]{64}', policy['salt']) or not 1 <= len(policy['pairs']) <= 96:
        raise ValueError()
    pairs = [dict(id=int(p['id']), gid=int(p['gid'])) for p in policy['pairs']]
    args = ['/usr/bin/docker', 'exec', '-i', '-e', 'PGOPTIONS=' + PG,
            'bwh2-production-migration-postgres16', 'psql', '-X', '-w', '-qAt',
            '-v', 'ON_ERROR_STOP=1', '-v', 'pairs=' + json.dumps(pairs, separators=(',', ':')),
            '-v', 'salt=' + policy['salt'], '-d', 'sub2api']
    output = subprocess.run(args, input=(HOME / 'usage.sql').read_bytes(),
                            capture_output=True, timeout=5,
                            env={'PATH': '/usr/bin:/bin', 'HOME': '/nonexistent',
                                 'LANG': 'C.UTF-8', 'GOMAXPROCS': '2', 'DOCKER_HOST': 'unix:///run/docker.sock'})
    if output.returncode or not 0 < len(output.stdout) <= 131072:
        raise ValueError()
    return select_cache(policy, json.loads(output.stdout))


def serve():
    if os.geteuid() or os.uname().nodename != 'admired-ponies-2.localdomain':
        return 2
    with socket.socket(fileno=0) as client:
        client.settimeout(1.5)
        if client.family != socket.AF_UNIX or client.recv(16, socket.MSG_WAITALL) != b'cache-v1\n':
            return 1
        try:
            stamp = Path('/run/hcv7cache/started')
            if (stamp.exists() and time.time() - stamp.stat().st_mtime < 25) or not headroom():
                result = {'error': 'busy'}
            else:
                stamp.touch(mode=0o600)
                result = collect(json.loads((HOME / 'policy.json').read_bytes()))
        except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
            result = {'error': 'unavailable'}
        client.sendall(json.dumps(result, separators=(',', ':')).encode())
    return 0


if __name__ == '__main__':
    try:
        sys.exit(serve())
    except OSError:
        sys.exit(1)
