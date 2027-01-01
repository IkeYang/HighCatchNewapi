"""Offline V7 operational checks using only temporary paths."""
from pathlib import Path
import gzip
import json
import os
import sqlite3
import tempfile
import unittest
from unittest import mock

import archive
import backup
import guard

NOW = 1_800_000_000


class Operations(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.state = Path(temp.name)
        self.db = sqlite3.connect(self.state/'test.db')
        self.addCleanup(self.db.close)
        self.db.executescript("""
          CREATE TABLE pool_controls(scope TEXT PRIMARY KEY, document);
          CREATE TABLE pool_records(id INTEGER PRIMARY KEY, kind, stamp INTEGER, document TEXT);
          CREATE INDEX indexed_time ON pool_records(kind,stamp);
          CREATE TABLE options(key TEXT);
          INSERT INTO options VALUES('V7Bootstrap');
        """)
        for kind in (*archive.KINDS, 'version', 'audit', 'short_version', 'extra'):
            for days in (1, 30, 31, 181):
                self.db.execute('INSERT INTO pool_records(kind,stamp,document) VALUES(?,?,?)',
                                (kind, NOW-days*archive.DAY, json.dumps(dict(days=days))))
        self.db.commit()

    def test_archive_keeps_audit_and_current_exposure(self):
        report = archive.compact(self.state, self.db, NOW)
        self.assertEqual(report['archived'], len(archive.KINDS)*2)
        self.assertEqual(self.db.execute('SELECT count(*) FROM pool_records').fetchone()[0], 28)
        for path in (self.state/'archive').glob('*.gz'):
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)
            with gzip.open(path, 'rt') as f:
                rows = [json.loads(s) for s in f]
            self.assertEqual(len(rows), 2)
            self.assertEqual([json.loads(v['document'])['days'] for v in rows], [181, 31])
        self.assertEqual(archive.compact(self.state, self.db, NOW)['archived'], 0)
        self.assertEqual(self.db.execute("SELECT count(*) FROM pool_records WHERE kind='audit'").fetchone()[0], 4)
        later = archive.compact(self.state, self.db, NOW+151*archive.DAY)
        self.assertEqual(later['expired_files'], len(archive.KINDS))

    def test_stop_on_pressure_or_bad_archive(self):
        (self.state/'pressure').touch()
        self.assertEqual(archive.compact(self.state, self.db, NOW)['archived'], 0)
        (self.state/'pressure').unlink()
        with mock.patch('archive.gzip.open', side_effect=OSError('disk offline')):
            with self.assertRaises(OSError):
                archive.compact(self.state, self.db, NOW)
        self.assertEqual(self.db.execute('SELECT count(*) FROM pool_records').fetchone()[0], 40)
        self.db.execute("INSERT INTO pool_controls VALUES('settings',?)",
                        (json.dumps(dict(detail_days=15, days=30, archive_days=60)),))
        self.db.commit()
        with self.assertRaises(ValueError):
            archive.compact(self.state, self.db, NOW)

    def test_backup_preserves_pending_journal_and_detects_tampering(self):
        state = self.state
        (state / 'backups').mkdir()
        spool = state / 'journal'
        spool.mkdir()
        item = '019b7e81-6c21-7711-965e-908878df102a.json'
        (spool / item).write_text('{"phase":"dispatch"}')
        (spool / (item + '.part')).write_text('{')
        (state / 'current').symlink_to('releases/test')
        (state / 'intake').mkdir()
        for name in ('identity', 'identity.pub', 'known_hosts', 'peer', 'policy.json'):
            (state / 'intake' / name).write_text('test-only')
        (state / 'hcv7prod.service.d').mkdir()
        (state / 'hcv7prod.service.d' / 'intake.conf').write_text('fixture')
        target = 'releases/test/cache'
        (state / target).mkdir(parents=True)
        (state / 'cache').symlink_to(target)
        for name in ('cache/policy.json', 'hcv7cache.socket', 'hcv7cache@.service',
                     'hcv7prod.service.d/sub-cache.conf'):
            (state / name).write_text('test-cache')
        for name in ('runtime', 'approved.json', 'server.crt', 'server.key'):
            (state / name).write_text('temporary')
        db = sqlite3.connect(state / 'gateway.sqlite')
        self.addCleanup(db.close)
        self.db.backup(db)
        db.execute('pragma journal_mode=wal')
        db.execute("insert into pool_controls values('R','{}')")
        db.commit()
        with mock.patch.multiple(backup, STATE=state, ROOT=state, CONFIG=state, UNITS=state,
                                 ARCHIVE=state / 'backups'):
            folder = backup.backup('release')
            db.execute("delete from pool_controls")
            db.commit()
            self.assertEqual(backup.verify(folder),1)
            self.assertEqual((folder/'intake-config'/'policy.json').read_text(), 'test-only')
            self.assertEqual((folder/'intake-config'/'identity').read_text(), 'test-only')
            self.assertEqual([p.name for p in (folder/'journal').iterdir()], [item])
            self.assertEqual((folder/'current').read_text(),'releases/test')
            self.assertEqual((folder/'cache').read_text(), target)
            cache_files = {f.name: f.read_text() for f in (folder / 'cache-config').iterdir()}
            self.assertEqual(cache_files, dict.fromkeys(('policy.json', 'sub-cache.conf',
                                                        'hcv7cache.socket', 'hcv7cache@.service'), 'test-cache'))
            self.assertEqual(folder.stat().st_mode & 0o777, 0o700)
            (folder / 'runtime').write_text('edited')
            with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
                backup.verify(folder)
            (spool / item).unlink()
            (spool / item).symlink_to(state / 'runtime')
            with self.assertRaises(OSError):
                backup.backup('daily')
            self.assertEqual(list((state / 'backups').iterdir()), [folder])

    def test_pressure_hysteresis(self):
        normal = dict(mem_free=.54, disk_free=.33, inode_free=.87, cpu_busy=.23, io_wait=.01, gateway_ms=5)
        last = {}
        for row, active in [(dict(normal, cpu_busy=.9), False), (dict(normal, cpu_busy=.8), True),
                            (normal.copy(), True), (normal.copy(), True), (normal.copy(), False),
                            (dict(normal, mem_free=.14), True)]:
            guard.pressure(row, last)
            self.assertEqual(row['pressure'], active)
            last = row


if __name__ == '__main__':
    os.umask(0o077)
    unittest.main()
