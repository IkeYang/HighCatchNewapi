"""Offline checks for the protected V7 pricing and quality adapters."""
import contextlib
import importlib.util
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import time
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('v7_inputs', Path(__file__).with_name('v7_inputs.py'))
inputs = importlib.util.module_from_spec(spec)
spec.loader.exec_module(inputs)


class SourceTests(unittest.TestCase):
    def setUp(self):
        self.row = dict(id=927, name='fixture-0.38', base_url='https://supplier.invalid/v1',
                        key='synthetic-key-for-this-test')
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        self.patches = contextlib.ExitStack()
        self.addCleanup(self.patches.close)
        self.patches.enter_context(patch.object(inputs, 'healthy', return_value=True))
        self.patches.enter_context(patch.multiple(inputs.billing, FALLBACKS=self.directory / 'fallback.json',
                                         DB=self.directory / 'db.sqlite', OUT=self.directory / 'snapshot.json'))

    def test_one_quote_per_credential_and_no_secret_in_snapshot(self):
        data = dict(object='sub2api.key_billing', effective_rate_multiplier=0.135, authorization='private')
        with patch.object(inputs, 'fetch', return_value=(200, data)) as get:
            cached = {}
            rows = [inputs.quote(dict(self.row, id=i), cached) for i in [927, 101]]
            get.assert_called_once_with('https://supplier.invalid/v1/sub2api/billing', self.row['key'])
        self.assertEqual(rows[1]['channel_id'], 101)
        self.assertEqual(rows[0]['billing']['effective_rate_multiplier'], 0.135)
        inputs.billing.write_snapshot(rows)
        raw = inputs.billing.OUT.read_text(encoding='utf-8')
        for text in ['private', 'authorization', self.row['key']]:
            self.assertNotIn(text, raw)

    def test_name_is_not_a_verified_price(self):
        for value in [float('nan'), float('inf'), -1, 0, False, '0.25', 101]:
            with self.subTest(value=value):
                data = dict(object='sub2api.key_billing', effective_rate_multiplier=value)
                with patch.object(inputs, 'fetch', return_value=(200, data)):
                    self.assertEqual(inputs.quote(self.row, {})['status'], 'failed')
        with patch.object(inputs, 'fetch', return_value=(404, None)):
            missing = inputs.quote(self.row, {})
            self.assertEqual(missing['status'], 'failed')
            verified = dict(missing, effective_rate_multiplier=0.19)
            inputs.billing.FALLBACKS.write_text(json.dumps({'channels': {'927': verified}}))
            self.assertEqual(inputs.quote(self.row, {})['billing_source'], 'verified_export_and_bill_fallback')
            rotated = dict(self.row, key='rotated')
            self.assertEqual(inputs.quote(rotated, {})['status'], 'failed')

    def test_no_cleartext_private_network_or_redirect(self):
        for url in ['http://supplier.invalid/', 'https://user:pass@fixture.invalid', 'https://127.0.0.1/',
                    'https://[::1]/', 'https://fixture.invalid:8080/']:
            with self.subTest(url=url), self.assertRaises(ValueError):
                inputs.fetch(url, 'fixture')
        address = [(2, 1, 6, '', ('8.8.8.8', 443))]
        with patch.object(inputs.socket, 'getaddrinfo', return_value=address), \
                patch.object(inputs.http.client, 'HTTPSConnection') as conn:
            conn.return_value.getresponse.return_value.status = 302
            self.assertEqual(inputs.fetch('https://fixture.invalid/info', 'fixture'), (302, None))
            self.assertEqual(conn.return_value.request.call_count, 1)

    def test_quality_validity_and_identity(self):
        now = int(time.time())
        row = dict(channel_id=1, actual_model='mini', credential_revision='rev-a', sample_count=40,
                   q_pct=97.5, observed_at=now - 1, valid_until=now + 600, extra='ignored')
        ids = {(1, 'rev-a', 'mini')}
        scores = inputs.checked_scores({'scores': [row]}, ids, now)
        self.assertEqual(scores[0]['q_pct'], 97.5)
        self.assertNotIn('extra', scores[0])
        for bad in [[row, row], [dict(row, q_pct=101)], [dict(row, sample_count=0)],
                    [dict(row, credential_revision='rev-b')], [dict(row, valid_until=now)],
                    [dict(row, q_pct='98')]]:
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                inputs.checked_scores({'scores': bad}, ids, now)

    def test_quality_adapter_sends_minimum_data_and_preserves_previous_snapshot(self):
        (self.directory / 'quality-token').write_text('local-only', encoding='utf-8')
        self.patches.enter_context(patch.dict(os.environ, CREDENTIALS_DIRECTORY=str(self.directory),
                                    HC_V7_QUALITY_URL='https://quality.invalid/batch'))
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.executescript("""
                create table channels(id integer,name text,models text,model_mapping text,type int,status int,key text);
                create table pool_credentials(channel_id int, revision text);
                insert into channels values
                 (1,'private-name','model-1,model-2','{"model-2":"actual-2"}',1,1,'not-for-export'),
                 (2,'disabled-name','model-1','{}',1,2,'disabled');
                insert into pool_credentials values(1,'rev-one'),(2,'rev-two');
            """)
        now = int(time.time())
        sample = dict(channel_id=1, credential_revision='rev-one', actual_model='actual-2',
                      sample_count=30, q_pct=99.2, observed_at=now - 20, valid_until=now + 300)
        with patch.object(inputs, 'fetch', return_value=(200, {'scores': [sample]})) as get:
            self.assertEqual(inputs.quality()['scores'], 1)
            self.assertEqual(get.call_args[0][2], {'schema_version': 1, 'channels': [
                dict(channel_id=1, credential_revision='rev-one', actual_models=['actual-2', 'model-1'])
            ]})
        report = json.loads(inputs.billing.OUT.read_text())
        self.assertEqual(report['source'], 'quality_api')
        self.assertEqual(report['channels'], [sample])
        for text in ['not-for-export', 'local-only', 'private-name', 'rev-two']:
            self.assertNotIn(text, str(report))
        with patch.object(inputs, 'fetch', return_value=(503, None)):
            with self.assertRaises(ValueError):
                inputs.quality()
            self.assertEqual(json.loads(inputs.billing.OUT.read_text()), report)

    def test_quality_schedule_respects_interval_and_disabled_state(self):
        now = int(time.time())
        state = self.directory / 'quality-refresh-state.json'
        control = self.directory / 'quality_control'
        self.patches.enter_context(patch.dict(os.environ, HC_V7_QUALITY_STATE_PATH=str(state),
                                    HC_V7_QUALITY_TRIGGER_PATH=str(self.directory / 'request')))
        control_id = __import__('hashlib').sha256(b'["quality_control"]').hexdigest()
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('create table pool_facts(fact_id text,kind text,revision integer,stamp integer,document text)')
            schedule = dict(version=2, enabled=True, interval_minutes=15, updated_at=now,
                            actor_id=1, reason='test', request_id='', requested_at=0)
            db.execute('insert into pool_facts values(?,?,?,?,?)',
                       (control_id, 'quality_control', 2, now, json.dumps(schedule)))
            db.commit()
        state.write_text(json.dumps({'last_attempt_at': now - 90, 'last_success_at': now - 90,
                                     'last_request_id': '', 'state': 'success', 'scores': 4}))
        with patch.object(inputs, 'quality') as fetch:
            self.assertTrue(inputs.scheduled_quality()['skipped'])
            fetch.assert_not_called()
        schedule.update(enabled=False, version=3, updated_at=now)
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('update pool_facts set revision=?,stamp=?,document=?',
                       (3, now, json.dumps(schedule)))
            db.commit()
        with patch.object(inputs, 'quality') as fetch:
            self.assertTrue(inputs.scheduled_quality()['skipped'])
            fetch.assert_not_called()

    def test_manual_quality_request_bypasses_schedule_once(self):
        now = int(time.time())
        state = self.directory / 'quality-refresh-state.json'
        trigger = self.directory / 'request'
        self.patches.enter_context(patch.dict(os.environ, HC_V7_QUALITY_STATE_PATH=str(state),
                                    HC_V7_QUALITY_TRIGGER_PATH=str(trigger)))
        control_id = __import__('hashlib').sha256(b'["quality_control"]').hexdigest()
        request_id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
        schedule = dict(version=1, enabled=False, interval_minutes=60, updated_at=now,
                        actor_id=1, reason='test', request_id=request_id, requested_at=now)
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('create table pool_facts(fact_id text,kind text,revision integer,stamp integer,document text)')
            db.execute('insert into pool_facts values(?,?,?,?,?)',
                       (control_id, 'quality_control', 1, now, json.dumps(schedule)))
            db.commit()
        state.write_text(json.dumps({'last_attempt_at': now, 'last_success_at': now,
                                     'last_request_id': '', 'state': 'success', 'scores': 3}))
        trigger.write_text(request_id, encoding='ascii')

        def fetch():
            inputs.billing.write_snapshot([dict(channel_id=1, channel_name='fixture', host='fixture.invalid',
                                                credential_fingerprint='synthetic', checked_at=now,
                                                status='ok', billing_source='upstream_api', fresh_until=now + 300,
                                                billing={'effective_rate_multiplier': .1})], source='quality_api')
            return {'configured': True, 'scores': 7}

        with patch.object(inputs, 'quality', side_effect=fetch) as call:
            self.assertEqual(inputs.scheduled_quality(), {'configured': True, 'scores': 7})
            call.assert_called_once()
        self.assertFalse(trigger.exists())
        result = json.loads(state.read_text())
        self.assertEqual(result['last_request_id'], request_id)
        self.assertEqual(result['scores'], 7)
        self.assertEqual(json.loads(inputs.billing.OUT.read_text())['source'], 'quality_api')

    def test_rates_share_the_data_refresh_interval(self):
        now = int(time.time())
        state = self.directory / 'rates-refresh-state.json'
        self.patches.enter_context(patch.dict(os.environ, HC_V7_RATES_STATE_PATH=str(state),
                                    HC_V7_RATES_TRIGGER_PATH=str(self.directory / 'rates-request')))
        control_id = __import__('hashlib').sha256(b'["quality_control"]').hexdigest()
        schedule = dict(version=1, enabled=True, interval_minutes=60, updated_at=now,
                        actor_id=1, reason='test', request_id='', requested_at=0)
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('create table pool_facts(fact_id text,kind text,revision integer,stamp integer,document text)')
            db.execute('insert into pool_facts values(?,?,?,?,?)',
                       (control_id, 'quality_control', 1, now, json.dumps(schedule)))
            db.commit()
        state.write_text(json.dumps({'last_attempt_at': now - 30, 'last_success_at': now - 30,
                                     'last_request_id': '', 'state': 'success', 'checked': 3,
                                     'available': 2, 'manual_needed': 1}))
        with patch.object(inputs, 'rates') as fetch:
            self.assertTrue(inputs.scheduled_rates()['skipped'])
            fetch.assert_not_called()

    def test_manual_all_data_request_bypasses_disabled_price_schedule(self):
        now = int(time.time())
        state = self.directory / 'rates-refresh-state.json'
        trigger = self.directory / 'rates-request'
        request_id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
        self.patches.enter_context(patch.dict(os.environ, HC_V7_RATES_STATE_PATH=str(state),
                                    HC_V7_RATES_TRIGGER_PATH=str(trigger)))
        control_id = __import__('hashlib').sha256(b'["quality_control"]').hexdigest()
        schedule = dict(version=1, enabled=False, interval_minutes=60, updated_at=now,
                        actor_id=1, reason='test', request_id=request_id, requested_at=now)
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('create table pool_facts(fact_id text,kind text,revision integer,stamp integer,document text)')
            db.execute('insert into pool_facts values(?,?,?,?,?)',
                       (control_id, 'quality_control', 1, now, json.dumps(schedule)))
            db.commit()
        trigger.write_text(request_id, encoding='ascii')
        with patch.object(inputs, 'rates', return_value={'checked': 4, 'available': 3, 'manual_needed': 1}) as fetch:
            self.assertEqual(inputs.scheduled_rates()['checked'], 4)
            fetch.assert_called_once()
        self.assertFalse(trigger.exists())
        result = json.loads(state.read_text())
        self.assertEqual(result['last_request_id'], request_id)
        self.assertEqual(result['available'], 3)

    def test_failed_scheduled_quality_sanitizes_error_and_keeps_old_snapshot(self):
        now = int(time.time())
        state = self.directory / 'quality-refresh-state.json'
        self.patches.enter_context(patch.dict(os.environ, HC_V7_QUALITY_STATE_PATH=str(state),
                                    HC_V7_QUALITY_TRIGGER_PATH=str(self.directory / 'request')))
        schedule = dict(version=1, enabled=True, interval_minutes=5, updated_at=now,
                        actor_id=1, reason='test', request_id='', requested_at=0)
        control_id = __import__('hashlib').sha256(b'["quality_control"]').hexdigest()
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('create table pool_facts(fact_id text,kind text,revision integer,stamp integer,document text)')
            db.execute('insert into pool_facts values(?,?,?,?,?)',
                       (control_id, 'quality_control', 1, now, json.dumps(schedule)))
            db.commit()
        sample = dict(channel_id=1, channel_name='fixture', host='fixture.invalid',
                      credential_fingerprint='synthetic', checked_at=now - 600, status='ok',
                      billing_source='upstream_api', fresh_until=now + 300,
                      billing={'effective_rate_multiplier': .1})
        inputs.billing.write_snapshot([sample], source='quality_api')
        existing = json.loads(inputs.billing.OUT.read_text())
        existing['generated_at'] = now - 600
        inputs.billing.OUT.write_text(json.dumps(existing), encoding='utf-8')
        with patch.object(inputs, 'quality', side_effect=ValueError('private-token-must-not-leak')):
            with self.assertRaises(ValueError):
                inputs.scheduled_quality()
        self.assertEqual(json.loads(inputs.billing.OUT.read_text())['channels'], [sample])
        result = json.loads(state.read_text())
        self.assertEqual(result['state'], 'failed')
        self.assertNotIn('private-token-must-not-leak', state.read_text())
        self.assertEqual(result['error'], 'service_unavailable')

    def test_schedule_database_validation_and_manual_queue(self):
        now = int(time.time())
        control_id = __import__('hashlib').sha256(b'["quality_control"]').hexdigest()
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('create table pool_facts(fact_id text,kind text,revision integer,stamp integer,document text)')
            schedule = dict(version=2, enabled=False, interval_minutes=12, updated_at=now, actor_id=7,
                            reason='local schedule', request_id='aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
                            requested_at=now)
            db.execute('insert into pool_facts values(?,?,?,?,?)',
                       (control_id, 'quality_control', 2, now, json.dumps(schedule)))
            db.commit()
        self.assertEqual(inputs.quality_control(), schedule)
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('update pool_facts set document=?',
                       (json.dumps(dict(schedule, interval_minutes=4)),))
            db.commit()
        with self.assertRaises(ValueError):
            inputs.quality_control()
        with contextlib.closing(sqlite3.connect(inputs.billing.DB)) as db:
            db.execute('update pool_facts set document=?',
                       (json.dumps(dict(schedule, interval_minutes=12, request_id='../unsafe')),))
            db.commit()
        with self.assertRaises(ValueError):
            inputs.quality_control()
        self.assertTrue(inputs.healthy())


if __name__ == '__main__':
    unittest.main()
