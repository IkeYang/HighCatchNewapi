"""Disposable SQLite tests for owner lifecycle and lost SSH confirmations."""
import json
import os
from pathlib import Path
import secrets
import sqlite3
import tempfile
import unittest

import business


class DeliveryTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.folder = Path(temp.name)
        self.db = sqlite3.connect(':memory:')
        self.addCleanup(self.db.close)
        self.db.executescript("""
        CREATE TABLE users(id INTEGER PRIMARY KEY, username, "group", role, status, quota, used_quota, request_count, deleted_at);
        CREATE TABLE tokens(id INTEGER PRIMARY KEY, user_id, name, "group", key TEXT UNIQUE, status, remain_quota,
            used_quota, model_limits, model_limits_enabled, deleted_at, expired_time, cross_group_retry, unlimited_quota, auto_groups);
        CREATE TABLE pool_tokens(token_id INTEGER);
        CREATE TABLE options(key TEXT);
        INSERT INTO options VALUES('V7Bootstrap');
        """)
        keys = {p: 'sk-'+secrets.token_hex(24) for p in business.GROUPS}
        for i, (p, group) in enumerate(business.GROUPS.items(), 1):
            self.db.execute('INSERT INTO users VALUES(?,?,?,1,1,90,10,3,NULL)', (200+i, 'v7-key-'+p, group))
            self.db.execute('INSERT INTO tokens VALUES(?,?,?,?,?,1,90,10,?,1,NULL,-1,0,0,NULL)',
                            (10+i, 200+i, 'V7-'+p, group, keys[p][3:], ','.join(business.MODELS)))
        self.db.commit()
        self.file = self.folder/'business.json'
        self.file.write_text(json.dumps(keys))
        self.file.chmod(0o600)

    def run_action(self, group, op):
        return business.manage(self.folder, group, op, lambda req: business.transact(self.db, req))

    def test_isolated_lifecycle(self):
        for group in business.GROUPS:
            old = business.load(self.file)
            self.assertFalse(self.run_action(group, 'status')['changed'])
            self.assertEqual(self.run_action(group, 'disable')['status'], 2)
            self.assertFalse(self.run_action(group, 'disable')['changed'])
            for other in business.GROUPS:
                if other != group:
                    self.assertEqual(self.run_action(other, 'status')['status'], 1)
            self.assertEqual(self.run_action(group, 'rotate')['status'], 2)
            new = business.load(self.file)
            self.assertEqual([p for p in new if old[p] != new[p]], [group])
            info = self.run_action(group, 'enable')
            self.assertTrue(info['owner_file_matches'])
            self.assertEqual((info['status'], info['quota_used'], info['quota_remaining'], info['requests']), (1, 10, 90, 3))
            self.assertFalse(any(key in json.dumps(info) for key in list(old.values()) + list(new.values())))
        self.assertEqual(self.db.execute('SELECT count(*) FROM hcv7_key_audit').fetchone()[0], 9)
        self.assertEqual(self.file.stat().st_mode & 0o777, 0o600)

    def test_lost_acknowledgement_does_not_rotate_twice(self):
        def disconnect(req):
            self.assertTrue(business.transact(self.db, req)['changed'])
            raise ConnectionError()
        before = self.file.read_bytes()
        with self.assertRaises(ConnectionError):
            business.manage(self.folder, 'K', 'rotate', disconnect)
        self.assertTrue(before == self.file.read_bytes())
        self.assertFalse(self.run_action('K', 'status')['owner_file_matches'])
        with self.assertRaises(ValueError):
            self.run_action('R', 'rotate')
        self.assertFalse(self.run_action('K', 'rotate')['changed'])
        self.assertTrue(self.run_action('K', 'status')['owner_file_matches'])
        self.assertEqual(self.db.execute('SELECT count(*) FROM hcv7_key_audit').fetchone()[0], 1)

    def test_refuse_drift_or_insecure_file(self):
        self.file.chmod(0o640)
        with self.assertRaises(ValueError):
            self.run_action('R', 'status')
        self.file.chmod(0o600)
        for sql in ('UPDATE users SET role=100 WHERE id=201',
                    "UPDATE tokens SET model_limits='other' WHERE id=11",
                    'UPDATE tokens SET unlimited_quota=1 WHERE id=11',
                    'UPDATE tokens SET cross_group_retry=1 WHERE id=11',
                    'INSERT INTO pool_tokens VALUES(11)'):
            baseline = self.db.serialize()
            self.db.execute(sql)
            self.db.commit()
            with self.assertRaises(ValueError):
                self.run_action('R', 'disable')
            self.db.deserialize(baseline)
        self.assertEqual(self.run_action('R', 'status')['status'], 1)


if __name__ == '__main__':
    os.umask(0o077)
    unittest.main()
