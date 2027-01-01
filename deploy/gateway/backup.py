"""Consistent, bounded gateway-only snapshots. Never change the running database."""
from pathlib import Path
import hashlib
import json
import os
import re
import shutil
import sqlite3
import stat
import sys
import tempfile
import time

ROOT = Path('/opt/hcv7prod')
STATE = Path('/var/lib/hcv7prod')
CONFIG = Path('/etc/hcv7prod')
UNITS = Path('/etc/systemd/system')
ARCHIVE = ROOT / 'backups'
SNAPSHOT = re.compile(r'(daily|release)-\d{8}T\d{6}Z')
SPOOL = re.compile(r'[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\.json')
MANIFEST = 'backup.sha256.json'


def copy_private(source, dest, optional=False):
    try:
        descriptor = os.open(source, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        if optional:
            return
        raise
    with os.fdopen(descriptor, 'rb') as src:
        if not stat.S_ISREG(os.fstat(src.fileno()).st_mode):
            raise ValueError('Unexpected V7 state file')
        with dest.open('xb') as dst:
            shutil.copyfileobj(src, dst)


def snapshot(temp, deadline):
    # Each event is atomically renamed *.json before commit and unlinked
    # only after commit. If it disappears here, SQLite already holds it.
    # A duplicate is safe: persistPoolEvent deduplicates before minute deltas.
    journal = STATE / 'journal'
    if journal.is_symlink():
        raise ValueError('Unexpected V7 journal link')
    spool = temp / 'journal'
    spool.mkdir(mode=0o700)
    for i, path in enumerate(journal.glob('*.json')):
        if i >= 8192 or time.monotonic() > deadline:
            raise RuntimeError('V7 journal recovery required before backup')
        if not SPOOL.fullmatch(path.name):
            raise ValueError('Unexpected V7 journal filename')
        copy_private(path, spool / path.name, optional=True)

    def check(status, left, total):
        if time.monotonic() > deadline:
            raise TimeoutError('SQLite backup exceeded time budget')

    database = STATE / 'gateway.sqlite'
    if database.is_symlink():
        raise ValueError('Unexpected database link')
    source = sqlite3.connect(database.as_uri() + '?mode=ro', uri=True, timeout=3)
    try:
        dest = sqlite3.connect(temp / 'gateway.sqlite')
        try:
            source.backup(dest, pages=256, progress=check, sleep=.05)
            if dest.execute('pragma quick_check').fetchone() != ('ok',):
                raise RuntimeError('Inconsistent database')
        finally:
            dest.close()
    finally:
        source.close()
    for name in ('channel-scheduler.json', 'quarantine.json', 'legacy.json'):
        copy_private(STATE / name, temp / name, optional=True)
    for name in ('current', 'edge', 'ops', 'reader', 'intake'):
        if (ROOT / name).is_symlink():
            (temp / name).write_text(os.readlink(ROOT / name))
    # Keep enrolment identity and scope in this host's private V7 backup
    # only. The monitor database and registry credentials never reside here.
    intake = CONFIG / 'intake'
    if intake.is_dir() and not intake.is_symlink():
        local = temp / 'intake-config'
        local.mkdir(mode=0o700)
        for name in ('identity', 'identity.pub', 'known_hosts', 'peer', 'policy.json'):
            copy_private(intake / name, local / name)
        copy_private(UNITS / 'hcv7prod.service.d' / 'intake.conf', local / 'intake.conf')
    cache = ROOT / 'cache'
    if cache.is_symlink():
        target = os.readlink(cache)
        if not re.fullmatch(r'releases/[a-z0-9-]+/cache', target) or cache.resolve() != ROOT / target:
            raise ValueError('Unexpected V7 cache reader path')
        (temp / 'cache').write_text(target)
        local = temp / 'cache-config'
        local.mkdir(mode=0o700)
        copy_private(cache / 'policy.json', local / 'policy.json')
        copy_private(UNITS / 'hcv7prod.service.d' / 'sub-cache.conf', local / 'sub-cache.conf')
        for unit in ('hcv7cache.socket', 'hcv7cache@.service'):
            copy_private(UNITS / unit, local / unit)
    for unit in ('hcv7prod.service', 'hcv7edge.service', 'hcv7sync.socket', 'hcv7sync@.service'):
        copy_private(UNITS / unit, temp / unit, optional=True)
    for name in ('runtime', 'approved.json', 'server.crt', 'server.key', 'highcatch-v7-ca.pem', 'host', 'ipv4'):
        copy_private(CONFIG / name, temp / name, optional=name in {'highcatch-v7-ca.pem', 'host', 'ipv4'})


def inventory(folder):
    hashes = {}
    for path in sorted(folder.rglob('*')):
        if path.is_symlink():
            raise ValueError('Unexpected backup link')
        if path.is_file() and path != folder / MANIFEST:
            with path.open('rb') as f:
                digest = hashlib.sha256()
                for block in iter(lambda: f.read(1024 * 1024), b''):
                    digest.update(block)
                hashes[str(path.relative_to(folder))] = digest.hexdigest()
    required = {'current', 'gateway.sqlite', 'runtime', 'approved.json', 'server.crt', 'server.key'}
    if not required.issubset(hashes):
        raise ValueError('Missing mandatory V7 backup files')
    return hashes


def verify(folder):
    if folder.is_symlink() or (folder / MANIFEST).is_symlink():
        raise ValueError('Unexpected backup link')
    if inventory(folder) != json.loads((folder / MANIFEST).read_text()):
        raise ValueError('Backup checksum mismatch')
    db = sqlite3.connect((folder / 'gateway.sqlite').as_uri() + '?mode=ro&immutable=1', uri=True)
    try:
        if db.execute('pragma quick_check').fetchall() != [('ok',)]:
            raise ValueError('Inconsistent backup')
        if not db.execute("select 1 from options where key='V7Bootstrap'").fetchone():
            raise ValueError('Not a V7 backup')
        return db.execute('select count(*) from pool_controls').fetchone()[0]
    finally:
        db.close()


def backup(kind):
    if kind not in ('release', 'daily'):
        raise ValueError('Expected release or daily')
    utc = time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())
    output = ARCHIVE / (kind + '-' + utc)
    if shutil.disk_usage(ARCHIVE).free < 2*(STATE / 'gateway.sqlite').stat().st_size + 1024**3:
        raise RuntimeError('Insufficient storage for a consistent backup')
    with tempfile.TemporaryDirectory(prefix='.v7-snapshot-', dir=ARCHIVE) as root:
        temp = Path(root) / 'snapshot'
        temp.mkdir(mode=0o700)
        snapshot(temp, time.monotonic() + 240)
        (temp / MANIFEST).write_text(json.dumps(inventory(temp), sort_keys=True))
        temp.rename(output)
    # Separate release rollback points from normal data retention.
    copies = sorted(p for p in ARCHIVE.glob(kind+'-*Z') if p.is_dir() and not p.is_symlink()
                    and SNAPSHOT.fullmatch(p.name))
    for old in copies[:-(7 if kind == 'daily' else 5)]:
        if (old / 'gateway.sqlite').is_file() and (old / 'current').is_file():
            shutil.rmtree(old)
    return output


if __name__ == '__main__':
    os.umask(0o077)
    if len(sys.argv) == 3 and sys.argv[1] == 'verify' and SNAPSHOT.fullmatch(sys.argv[2]):
        print('Verified V7 backup. Control rows:', verify(ARCHIVE / sys.argv[2]))
    elif len(sys.argv) == 1 or sys.argv[1:] in (['daily'], ['release']):
        print(backup(sys.argv[1] if len(sys.argv) == 2 else 'daily'))
    else:
        sys.exit('Expected daily, release or verify NAME')
