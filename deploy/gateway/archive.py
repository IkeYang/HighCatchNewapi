"""Compact immutable gateway records only, after a successful daily backup.

Never prune configuration, audit, settings, fees, quota records, signed facts,
current journals or exposure windows. No VACUUM or full database scan.
"""
from pathlib import Path
import gzip
import hashlib
import json
import os
import re
import sqlite3
import stat
import tempfile
import time

ROOT = Path('/var/lib/hcv7prod')
KINDS = ('plan', 'dispatch', 'intent', 'outcome', 'final', 'canceled')
DAY = 86400
BATCH = 200
FILE = re.compile(r'^(plan|dispatch|intent|outcome|final|canceled)-(\d{9,12})-([0-9a-f]{64})\.jsonl\.gz$')


def retention(db):
    row = db.execute("SELECT document FROM pool_controls WHERE scope='settings'").fetchone()
    cfg = json.loads(row[0]) if row else {}
    detail = cfg.get('detail_days', 30)
    keep = cfg.get('archive_days', 180)
    if not (type(detail) is int and type(keep) is int and
            max(cfg.get('days', 30), cfg.get('quality_days', 7), 1) <= detail <= keep <= 3650):
        raise ValueError('invalid V7 retention settings')
    return max(7, detail), max(7, keep)


def persist(folder, kind, rows):
    # Deterministic name permits retries after a crash between rename and commit.
    raw = b''.join((json.dumps(dict(row), ensure_ascii=False, separators=(',', ':'))+'\n').encode()
                   for row in rows)
    digest = hashlib.sha256(raw).hexdigest()
    path = folder / f"{kind}-{rows[-1]['stamp']}-{digest}.jsonl.gz"
    if path.is_symlink():
        raise ValueError('unexpected archive link')
    if not path.exists():
        with tempfile.NamedTemporaryFile(dir=folder, delete=False) as f:
            try:
                with gzip.GzipFile(filename='', fileobj=f, mode='wb', compresslevel=2, mtime=0) as dst:
                    dst.write(raw)
                f.flush()
                os.fsync(f.fileno())
                os.replace(f.name, path)
                fd = os.open(folder, os.O_DIRECTORY | os.O_RDONLY)
                try:
                    os.fsync(fd)
                finally:
                    os.close(fd)
            finally:
                Path(f.name).unlink(missing_ok=True)
    with gzip.open(path, 'rb') as f:
        if f.read(len(raw)+1) != raw:
            raise ValueError('archive readback mismatch')


def compact(state, db, now, seconds=135):
    deadline = time.monotonic()+seconds
    db.row_factory = sqlite3.Row
    if not db.execute("SELECT 1 FROM options WHERE key='V7Bootstrap'").fetchone():
        raise ValueError('not V7')
    detail, keep = retention(db)
    folder = state/'archive'
    folder.mkdir(mode=0o700, exist_ok=True)
    if folder.is_symlink() or stat.S_IMODE(folder.stat().st_mode) != 0o700 or folder.stat().st_uid != os.getuid():
        raise ValueError('private V7 archive required')
    result = dict(archived=0, expired_files=0, detail_days=detail, archive_days=keep)
    running = list(KINDS)
    for _ in range(4000):
        if not running or time.monotonic() >= deadline or (state/'pressure').exists():
            break
        kind = running.pop(0)
        rows = db.execute('SELECT * FROM pool_records WHERE kind=? AND stamp>0 AND stamp<? '
                          'ORDER BY stamp,id LIMIT ?', (kind, now-detail*DAY, BATCH)).fetchall()
        if not rows:
            continue
        if len(rows) == BATCH:
            running.append(kind)
        persist(folder, kind, rows)
        # Writers are held only for the final small batch. Do not delete if
        # an administrator increased the retention interval in the meantime.
        ids = [r['id'] for r in rows]
        with db:
            db.execute('BEGIN IMMEDIATE')
            if retention(db) != (detail, keep):
                break
            deleted = db.execute('DELETE FROM pool_records WHERE kind=? AND stamp<? AND id IN ('+
                                 ','.join('?' for _ in ids)+')', (kind, now-detail*DAY, *ids)).rowcount
            if deleted != len(rows):
                raise RuntimeError('V7 record set changed')
        result['archived'] += len(rows)
        time.sleep(.016)
    if retention(db) == (detail, keep):
        for path in folder.iterdir():
            if time.monotonic() >= deadline or (state/'pressure').exists() or result['expired_files'] >= 5000:
                break
            match = FILE.fullmatch(path.name)
            if (match and int(match[2]) < now-keep*DAY and path.is_file() and not path.is_symlink()
                    and path.stat().st_uid == os.getuid() and path.stat().st_nlink == 1):
                path.unlink()
                result['expired_files'] += 1
    return result


def main():
    os.umask(0o077)
    dbfile = ROOT/'gateway.sqlite'
    if ROOT.resolve() != ROOT or dbfile.is_symlink() or dbfile.stat().st_uid != os.getuid():
        raise ValueError('expected dedicated V7 database')
    db = sqlite3.connect(dbfile.as_uri()+'?mode=rw', uri=True, timeout=.3)
    try:
        print(json.dumps(compact(ROOT, db, int(time.time()))))
    finally:
        db.close()


if __name__ == '__main__':
    main()
