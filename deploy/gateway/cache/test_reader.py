"""Offline reference tests. Optionally use a disposable local PostgreSQL database."""
import hashlib
import hmac
import json
import os
from pathlib import Path
import secrets
import sqlite3
import time
import unittest

import origin
import reader

SOL, ASTRA = 'gpt-6.2-sol', 'gpt-6.3-astra'


def approved():
    db = sqlite3.connect(':memory:')
    try:
        db.executescript("""
          CREATE TABLE channels(id INTEGER,remark TEXT,base_url TEXT,key TEXT,"group" TEXT);
          INSERT INTO channels VALUES(7,'Sub #7 | demo','https://test.invalid/', 'example', 'rapid,flagship'),
                                     (8,'Sub #8 | demo','https://test.invalid', 'example', 'official_k');
        """)
        channels = {}
        for channel in (7, 8):
            digest = hashlib.sha256(b'https://test.invalid\0example').hexdigest()
            payload = json.dumps(['credential', channel, digest], separators=(',', ':')).encode()
            channels[str(channel)] = dict(revision='test', marker=hmac.digest(b'fixture', payload, 'sha256').hex())
        return origin.manifest(dict(tenant='fixture', channels=channels), db)
    finally:
        db.close()


class Cache(unittest.TestCase):
    def setUp(self):
        self.policy = approved()
        self.now = int(time.time())
        self.sample = dict(model_count=1, input=80, cached=0, latest=self.now, requests=1)
        self.account = dict(gid=42, id=7, proof=self.policy['pairs'][0]['proof'], hour=self.sample, group_hour=self.sample)

    def test_scope_requires_verified_import(self):
        self.assertNotIn('test.invalid', json.dumps(self.policy))
        self.assertNotIn('example', json.dumps(self.policy))
        for remark in ('Sub #8 | demo', 'Sub #7 | demo'):
            with self.subTest(remark=remark), sqlite3.connect(':memory:') as db:
                db.execute('CREATE TABLE channels(id,remark,base_url,key,"group")')
                db.execute("INSERT INTO channels VALUES(7,?,'https://test.invalid','rotated','rapid')", (remark,))
                with self.assertRaises(ValueError):
                    origin.manifest(dict(tenant='fixture', channels={'7': {'marker': 'wrong'}}), db)
            db.close()

    def test_zero_missing_and_rotated_are_distinct(self):
        data = reader.select_cache(self.policy, dict(as_of=self.now, accounts=[
            self.account, dict(self.account, gid=58, proof='different')]))
        self.assertEqual([x['state'] for x in data['links']], ['verified', 'changed', 'unavailable'])
        self.assertEqual([(s['pool'], s['cached']) for s in data['rows']], [('R', 0)])
        self.assertFalse({'proof', 'salt', 'credentials'} & set(json.dumps(data).split('"')))
        self.assertNotIn(self.account['proof'], json.dumps(data))

    def test_group_is_an_optional_subset_and_global_values_are_consistent(self):
        whole = dict(self.sample, cached=90, input=200, requests=2)
        pairs = [dict(self.account, hour=whole), dict(self.account, hour=whole, group_hour=None, gid=58)]
        data = reader.select_cache(self.policy, dict(as_of=self.now, accounts=pairs))
        self.assertEqual(data['schema'], 3)
        self.assertEqual([row['cached'] for row in data['rows']], [90, 90])
        self.assertEqual([row.get('group_hour') for row in data['rows']], [self.sample, None])
        for bad in (dict(pairs[1], group_hour=dict(self.sample, cached=91, input=100)),
                    dict(pairs[1], group_hour=dict(self.sample, input=130)),
                    dict(pairs[1], hour=None),
                    dict(pairs[1], hour=dict(whole, cached=91))):
            with self.assertRaises(ValueError):
                reader.select_cache(self.policy, dict(as_of=self.now, accounts=[pairs[0], bad]))

    def test_rejects_bad_rows_without_publishing_partial_results(self):
        for bad in [dict(self.account, id=8), self.account,
                    *(dict(self.account, gid=58, hour=dict(self.sample, **override)) for override in (
                        dict(model_count=2), dict(model_count=0), dict(cached=None), dict(cached=81),
                        dict(input=0), dict(latest=self.now-3601), dict(latest=self.now+1)))]:
            with self.assertRaises((ValueError, KeyError)):
                reader.select_cache(self.policy, dict(as_of=self.now, accounts=[self.account, bad]))

    @unittest.skipUnless(os.getenv('HC_V7_CACHE_TEST_PG'), 'requires a dedicated local test cluster')
    def test_usage_sql(self):
        import psycopg
        from psycopg import sql
        params = psycopg.conninfo.conninfo_to_dict(os.environ['HC_V7_CACHE_TEST_PG'])
        self.assertTrue(params['host'].startswith('/') and ',' not in params['host'])
        self.assertFalse(set(params) & {'service', 'hostaddr'})
        name = 'hc_cache_test_' + secrets.token_hex(6)
        with psycopg.connect(**params, autocommit=True) as host:
            self.assertIsNone(host.execute('SELECT inet_server_addr()').fetchone()[0])
            host.execute(sql.SQL('CREATE DATABASE {}').format(sql.Identifier(name)))
            try:
                with psycopg.connect(**dict(params, dbname=name), autocommit=True) as db:
                    self.exercise_sql(db, sql)
            finally:
                host.execute(sql.SQL('DROP DATABASE {}').format(sql.Identifier(name)))

    def exercise_sql(self, db, sql):
        db.execute("""
            CREATE TABLE public.groups(id bigint,status text,deleted_at timestamptz);
            CREATE TABLE public.accounts(id bigint,platform text,type text,status text,
                credentials jsonb,created_at timestamptz,deleted_at timestamptz);
            CREATE TABLE public.account_groups(account_id bigint,group_id bigint,created_at timestamptz);
            CREATE TABLE public.usage_logs(account_id bigint,group_id bigint,created_at timestamptz,
                model text,requested_model text,upstream_model text,upstream_model_mismatch boolean,
                input_tokens int,cache_read_tokens int,cache_creation_tokens int);
            INSERT INTO public.groups VALUES (42,'active',NULL),(58,'active',NULL),(92,'disabled',NULL);
            INSERT INTO public.accounts VALUES
                (7,'openai','apikey','active','{"base_url":"https://test.invalid","api_key":"example"}',now()-interval '1 day',NULL);
            INSERT INTO public.account_groups VALUES
                (7,42,now()-interval '2 hours'),(7,58,now()-interval '20 minutes');
        """)
        # The site has another group, a model outside V7 and a sample that
        # predates the current group membership. Count all once site-wide,
        # but keep the existing membership cutoff for the group comparison.
        base = (7, 42, 3, SOL, '', None, False, 10, 80, 10)
        for row in (base, (7,42,4,ASTRA,ASTRA,ASTRA,False,0,900,None),
                    (7,42,59,'other','other','actual-alias',False,800,200,0),
                    (7,58,2,ASTRA,None,None,None,100,0,None),
                    (7,32,5,'sub-only',None,None,False,30,970,0),
                    (7,42,61,*base[3:]), (7,58,24,*base[3:]), (9,42,5,*base[3:]),
                    (7,42,2,SOL,SOL,SOL,True,3,7,0), (7,42,2,'',None,'',False,3,7,0),
                    (7,42,-2,*base[3:]), (*base[:7],100,None,0),
                    (*base[:7],0,0,0), (*base[:7],-1,3,0), (*base[:7],10,-5,0)):
            db.execute("""INSERT INTO public.usage_logs VALUES
                (%s,%s,now()-%s*interval '1 minute',%s,%s,%s,%s,%s,%s,%s)""", row)
        pairs = [dict(id=p['id'], gid=p['gid']) for p in self.policy['pairs']]
        query = (Path(__file__).parent/'usage.sql').read_text()
        for key, value in [('pairs', json.dumps(pairs)), ('salt', self.policy['salt'])]:
            query = query.replace(":'" + key + "'", sql.Literal(value).as_string(db))
        def read():
            cur = db.execute(query)
            data = []
            while True:
                if cur.description:
                    data.append(cur.fetchone()[0])
                if not cur.nextset():
                    break
            self.assertEqual(len(data), 1)
            return reader.select_cache(self.policy, data[0])
        result = read()
        self.assertEqual([(r['pool'],r['model_count'],r['requests'],r['input'],r['cached']) for r in result['rows']],
                         [('R',4,6,3200,2230),('F',4,6,3200,2230)])
        self.assertEqual([(r['group_hour']['input'],r['group_hour']['cached']) for r in result['rows']],
                         [(2000,1180),(100,0)])
        self.assertEqual(result['unavailable'], 1)
        db.execute("UPDATE public.usage_logs SET created_at=now()-interval '60 minutes 1 second' WHERE model='other'")
        hour = read()['rows'][0]['group_hour']
        self.assertEqual((hour['model_count'], hour['requests'], hour['cached'], hour['input']), (2, 2, 980, 1000))
        db.execute("DELETE FROM public.usage_logs WHERE group_id=58")
        no_usage = read()
        self.assertEqual((len(no_usage['rows']), no_usage['verified']), (2, 2))
        self.assertIsNone(no_usage['rows'][1].get('group_hour'))
        self.assertEqual(no_usage['rows'][1]['input'], 2000)
        # An authorized account may now be used only by other SUB groups.
        # Losing membership removes the group comparison, not the account total.
        db.execute("DELETE FROM public.account_groups WHERE account_id=7")
        moved = read()
        self.assertEqual(moved['verified'], 2)
        self.assertEqual([(r['input'],r.get('group_hour')) for r in moved['rows']], [(2000,None),(2000,None)])
        db.execute("UPDATE public.accounts SET status='disabled' WHERE id=7")
        self.assertEqual(read()['verified'], 0)
        db.execute("UPDATE public.accounts SET status='active' WHERE id=7")
        db.execute("DELETE FROM public.usage_logs WHERE account_id=7")
        self.assertEqual(read()['rows'], [])
        db.execute("UPDATE public.accounts SET credentials = '{}'::jsonb WHERE id=7")
        absent = read()
        self.assertEqual((absent['rows'], absent['changed']), ([], 2))


if __name__ == '__main__':
    unittest.main()
