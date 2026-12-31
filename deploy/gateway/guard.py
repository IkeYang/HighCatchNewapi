"""One bounded, numeric-only gateway health sample. No upstream access."""
import http.client
import ipaddress
import json
import socket
import ssl
import os
from pathlib import Path
import time

STATE = Path('/var/lib/hcv7prod')
CG = Path('/sys/fs/cgroup/system.slice')
MIB = 1 << 20


def pressure(row, last):
    # A hard shortage closes admission immediately. Require consecutive samples
    # both when approaching limits and before allowing heavy reads to resume.
    hard = (row['mem_free'] < .20 or row['disk_free'] < .15 or row['inode_free'] < .10 or
            row.get('gateway_mib', 0) >= 1100 or row.get('edge_mib', 0) >= 150)
    busy = (hard or row['cpu_busy'] > .70 or row['io_wait'] > .10 or
            row['mem_free'] < .25 or row['disk_free'] < .20 or row['inode_free'] < .15 or
            row.get('gateway_mib', 0) >= 875 or row.get('edge_mib', 0) >= 125 or
            row['gateway_ms'] < 0 or row['gateway_ms'] > 800)
    normal = (not busy and row['cpu_busy'] < .60 and row['io_wait'] < .06 and
              row['mem_free'] >= .28 and row['disk_free'] >= .22 and
              row.get('gateway_mib', 0) < 750 and row.get('edge_mib', 0) < 105)
    row['high'] = last.get('high', 0)+1 if busy else 0
    row['low'] = last.get('low', 0)+1 if normal else 0
    row['pressure'] = hard or row['high'] >= 2 or (last.get('pressure', False) and row['low'] < 3)


def probe():
    t = time.monotonic()
    conn = http.client.HTTPConnection('127.0.0.1', 19207, timeout=2)
    try:
        conn.request('GET', '/api/status')
        with conn.getresponse() as r:
            if r.status == 200:
                data = json.loads(r.read(512*1024))['data']
                ready = data.get('v7_readiness', {})
                return round((time.monotonic()-t)*1000, 3), {
                    k: int(ready[k]) for k in ('leader', 'ledger', 'published', 'armed', 'routable', 'protected')
                    if k in ready
                }
    except (OSError, ValueError, TypeError, KeyError, http.client.HTTPException):
        pass
    finally:
        conn.close()
    return -1, {}


def edge_probe():
    # Authenticate the server with the V7-only public CA, never a business
    # key. Loopback even when the public interface has no hairpin route.
    started = time.monotonic()
    try:
        credentials = Path(os.environ['CREDENTIALS_DIRECTORY'])
        ip = str(ipaddress.IPv4Address((credentials / 'v7-ipv4').read_text().strip()))
        ca = credentials / 'v7-issuer.pem'
        context = ssl.create_default_context(cafile=str(ca))
        with socket.create_connection(('127.0.0.1', 13389), timeout=2) as sock:
            with context.wrap_socket(sock, server_hostname=ip) as tls:
                expires = int(ssl.cert_time_to_seconds(tls.getpeercert()['notAfter']))
                request = f'GET /v1/models HTTP/1.1\r\nHost: {ip}:13389\r\nConnection: close\r\n\r\n'
                tls.sendall(request.encode('ascii'))
                with http.client.HTTPResponse(tls) as result:
                    result.begin()
                    if result.status == 401:
                        return round((time.monotonic()-started)*1000, 3), expires
    except (OSError, ValueError, KeyError, http.client.HTTPException):
        pass
    return -1, 0


def group(row, last, prefix, parent):
    try:
        row[prefix+'_mib'] = round(int((parent / 'memory.current').read_text()) / MIB, 3)
        row[prefix+'_peak_mib'] = round(int((parent / 'memory.peak').read_text()) / MIB, 3)
        row[prefix+'_tasks'] = int((parent / 'pids.current').read_text())
        row[prefix+'_swap'] = int((parent / 'memory.swap.current').read_text())
        for file, field in (('memory.events', 'oom_kill'), ('cpu.stat', 'usage_usec'),
                            ('cpu.stat', 'throttled_usec')):
            kv = dict(line.split() for line in (parent / file).read_text().splitlines())
            row[prefix+'_'+field] = int(kv[field])
        key = prefix+'_usage_usec'
        if key in last and row[key] >= last[key] and row['at'] > last['at']:
            row[prefix+'_cpu'] = round((row[key]-last[key])/(row['at']-last['at'])/10000, 4)
    except (KeyError, OSError, ValueError):
        row[prefix+'_incomplete'] = True


def sample(last):
    with open('/proc/stat') as f:
        ticks = list(map(int, f.readline().split()[1:9]))
    total, idle, wait = sum(ticks), ticks[3], ticks[4]
    elapsed = total-last.get('total', total)
    rest = idle-last.get('idle', idle)
    io = wait-last.get('io', wait)
    memory = {s.split()[0]: int(s.split()[1])*1024 for s in Path('/proc/meminfo').read_text().splitlines()}
    volume = os.statvfs(STATE)
    latency, readiness = probe()
    row = dict(at=int(time.time()), total=total, idle=idle, io=wait,
               cpu_busy=round(1-(rest+io)/elapsed, 5) if elapsed > 0 else 0,
               io_wait=round(io/elapsed, 5) if elapsed > 0 else 0,
               mem_free=memory['MemAvailable:']/memory['MemTotal:'],
               mem_available=memory['MemAvailable:'], swap=memory['SwapTotal:']-memory['SwapFree:'],
               disk_free=volume.f_bavail/volume.f_blocks, inode_free=volume.f_favail/volume.f_files,
               disk_available=volume.f_bavail*volume.f_frsize,
               gateway_ms=latency, readiness=readiness, db_size=(STATE/'gateway.sqlite').stat().st_size)
    row['edge_ms'], row['tls_until'] = edge_probe()
    for prefix, unit in (('gateway', 'hcv7prod'), ('edge', 'hcv7edge')):
        group(row, last, prefix, CG / (unit+'.service'))
    try:
        row['feed_age'] = max(0, row['at']-int(Path('/var/lib/hcv7-feed/gateway.json').stat().st_mtime))
    except OSError:
        row['feed_age'] = -1
    pressure(row, last)
    return row


def main():
    os.umask(0o077)
    state = STATE/'resources.json'
    try:
        last = json.loads(state.read_text())
    except (OSError, ValueError):
        last = {}
    row = sample(last)
    marker = STATE/'pressure'
    if row['pressure']:
        marker.touch()
    else:
        marker.unlink(missing_ok=True)
    if row['pressure'] != last.get('pressure', False):
        print('Gateway report pressure', row['pressure'])
    if row['gateway_ms'] < 0 or row['feed_age'] < 0 or row['feed_age'] > 240:
        print('Gateway health or shared feed delayed')
    if row['edge_ms'] < 0:
        print('V7 HTTPS health check failed')
    elif row['tls_until'] - row['at'] <= 30*86400 and last.get('at', 0)//86400 != row['at']//86400:
        print('Renew V7 HTTPS certificate within 30 days')
    health = row['readiness']
    if health and (not all(health.get(k) for k in ('leader','ledger','published')) or
                   health['routable'] < health['armed']):
        print('V7 routing below configured scope', health['routable'], health['armed'])
    raw = (json.dumps(row, separators=(',', ':'))+'\n').encode('ascii')
    tmp = STATE/'resources.tmp'
    with os.fdopen(os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600), 'wb') as f:
        f.write(raw)
    tmp.replace(state)
    # At most 16 MiB. Keep this independent of the application journal.
    path = STATE/'health.jsonl'
    if path.is_file() and path.stat().st_size + len(raw) > 4*MIB:
        for i in (3, 2, 1):
            prev = Path(f'{path}.{i-1}') if i > 1 else path
            if prev.is_file():
                prev.replace(f'{path}.{i}')
    with os.fdopen(os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW, 0o600), 'ab') as out:
        out.write(raw)


if __name__ == '__main__':
    main()
