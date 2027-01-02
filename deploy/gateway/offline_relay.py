"""Start a disposable New API SQLite and an in-process loopback-only upstream.

Usage: python3 offline_relay.py /absolute/path/to/highcatch [--edge-test /path/to/hcv7edge.test]
Requires requests, argon2-cffi and cryptography. No real environment, channel, owner or business credential is read.
"""
import argparse
import base64
from bisect import bisect_right
from collections import Counter
import contextlib
import copy
import datetime
import http.server
import json
import os
from pathlib import Path
import secrets
import socket
import sqlite3
import subprocess
import tempfile
import threading
import time
import uuid

import requests
from argon2 import PasswordHasher
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import padding

from authorize import encode, marker
from business import transact
from offline_recovery import (verify_interruption, verify_recovery, verify_handoff, verify_migration,
                              verify_concurrency, stage_expiry, verify_expiry)
from seed import users, GROUPS

MODELS = ['gpt-6.2-sol', 'gpt-6.3-astra']
NOW = int(time.time()*1000)
admin_password = secrets.token_urlsafe(24)
keys = {pool: secrets.token_hex(24) for pool in GROUPS}
accounts = {}
visits = []
failures = []


def iso(stamp):
    return datetime.datetime.fromtimestamp(stamp/1000, datetime.timezone.utc).isoformat()


def rules(pool):
    return dict(thresholds=dict(first_pct=99, final_pct=99.5, q_pct=99 if pool == 'K' else 95,
                cache_pct=85 if pool == 'K' else 80, cache_ideal_pct={'K': 90, 'F': 85, 'R': 81}[pool],
                buffer_pp=1, failure_buffer_pp=2.4),
                limits=dict(new_pct={'R': 100, 'F': 80, 'K': 50}[pool], bad_pct=20 if pool == 'F' else 0,
                            cumulative_pct=[0, 5, 15, 30], avoid_consecutive_weak=True),
                weights=dict(cost=1, quality=1, cache=1, risk_lambda={'R': 0, 'F': .0006, 'K': .004}[pool]),
                reserve_bp=100)


def stream(channel, model):
    events = []
    for pos in range(30):
        ts = NOW-50000-(29-pos)*1800000
        events.append(dict(scope='both', probe_id=str(uuid.uuid4()), observed_ms=ts, seen_ms=ts+80,
                           available_ms=ts+60, status='ok', valid_until_ms=ts+2700000,
                           policy_version='pelican-final-v2', fingerprint=True, pelican=True, x=100,
                           alert=False, review=False, in_monitoring_window=True))
    return dict(channel_id=channel, actual_model=model, credential_revision='remote-v1',
                from_ms=NOW-86400000, until_ms=0, events=events,
                latest=dict(channel_id=channel, actual_model=model, name='Offline', score=1, rate=.09+channel%2*.01,
                            status='ok', mode='normal', policy_version='pelican-final-v2', alert=False,
                            rate_valid_until=iso(NOW+900000), valid_until=iso(ts+2700000),
                            fingerprint='pass', pelican='pass', probe_id=events[-1]['probe_id']))


def seed(folder, source, tenant):
    db = sqlite3.connect(folder/'gateway.sqlite')
    db.execute("insert into setups(version,initialized_at) values('test',?)", (NOW//1000,))
    users(db, MODELS, dict(admin='isolated', admin_hash=PasswordHasher(time_cost=2, memory_cost=19456, parallelism=1).hash(admin_password), quota=50_000_000, keys=keys), NOW//1000)
    options = dict(GroupRatio=encode(dict(default=1, rapid=1.08, flagship=1.5, official_k=2.18)),
                   RegisterEnabled='false', SelfUseModeEnabled='true')
    db.executemany('insert or replace into options(key,value) values(?,?)', options.items())
    feeds = []
    for i, (pool, (group, gid)) in enumerate(GROUPS.items(), 1):
        shape = rules(pool)
        cfg = dict(pool_id=pool, version=1, routing_version=1, defaults=shape, profile='balanced',
                   binding=dict(station_id='sub-main', sub_group_id=gid, hc_group=group, token_id=i, generation=1),
                   drains={}, models={}, quality_mappings=[],
                   short_quality=dict(alpha=.5, up=.7, y0=2, y50=10, y80=35, y90=75, top=95,
                                      fastOn=True, fastX=20, fastN=1, fastCap=8, stopOn=True, stopX=20,
                                      stopN=2, openN=2, step=50))
        members = []
        for cid in (i*10+1, i*10+2):
            raw = secrets.token_hex(24)
            accounts['Bearer '+raw] = cid
            revision = str(uuid.uuid4())
            tag = marker(tenant, dict(id=cid, base_url=source, key=raw))
            db.execute('insert into channels(id,type,key,status,name,base_url,models,"group",model_mapping,'
                       "channel_info,weight,priority,created_time,setting,settings,auto_ban) values(?,1,?,1,?,?,?,?,'{}','{}',10,1,?,'{}','{}',0)",
                       (cid, raw, 'Offline-'+str(cid), source, ','.join(MODELS), group, NOW//1000))
            db.execute('insert into pool_credentials(channel_id,marker,revision) values(?,?,?)', (cid, tag, revision))
            members.append(dict(channel_id=cid, role='primary', target_bp=0, credential_revision=revision,
                                source_id='fixture-'+str(cid)))
            for name in MODELS:
                db.execute('insert into abilities("group",model,channel_id,enabled,priority,weight) values(?,?,?,1,1,10)',
                           (group, name, cid))
                feeds.append(stream(cid, name))
                cfg['quality_mappings'].append(dict(channel_id=cid, account_id='fixture-'+str(cid), model=name,
                    actual_model=name, credential_revision=revision, remote_channel_id=cid, remote_revision='remote-v1',
                    generation=1, binding_version=1, from_ms=NOW-86400000, source='operator', confirmed_by=1))
        for name in MODELS:
            cfg['models'][name] = dict(current=dict(**shape, model=name, strategy='auto', tariff_id='standard',
                unit_id='text-v1', score_scale_micros=1000000, currency='CNY', inherit=True, members=members),
                mode='active', on_evidence=True, rollout_bp=10000, published_version=1)
        db.execute('insert into pool_controls(scope,version,document) values(?,1,?)', (pool, encode(cfg)))
        db.execute('insert into pool_tokens(token_id,pool_id,revoked) values(?,?,0)', (i, pool))
    db.commit()
    (folder/'gateway.json').write_text(encode(dict(schema_version=3, source='dmit_v2', synced_ms=NOW,
                                           remote_feed=True, streams=feeds)))
    (folder/'scheduler.json').write_text(encode(dict(schema=1, config=dict(mode='auto', probe_models=[]))))
    return db


class MockServer(http.server.ThreadingHTTPServer):
    # The default Python listen queue holds five connections, which can
    # turn the 24-way matrix into an unrelated TCP retry exercise.
    request_queue_size = 32


class Upstream(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        key = self.headers.get('Authorization')
        channel = accounts.get(key)
        if not channel:
            self.send_error(403)
            return
        body = json.loads(self.rfile.read(int(self.headers['content-length'])))
        model = body.get('model')
        stream = bool(body.get('stream'))
        visits.append((channel, self.path, model, stream))
        if failures:
            self.send_response(failures.pop())
            self.send_header('Content-Type', 'application/json')
            self.end_headers()
            self.wfile.write(b'{"error":{"message":"offline busy","type":"server_error"}}')
            return
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream' if stream else 'application/json')
        self.end_headers()

        def send(data):
            self.wfile.write(('data: '+encode(data)+'\n\n').encode())
            self.wfile.flush()
        cached = getattr(self.server, 'reported_cache', 90)
        if self.path == '/v1/chat/completions':
            msg = dict(role='assistant', content='fixture-ok')
            data = dict(id='chatcmpl-'+uuid.uuid4().hex, model=model, created=int(time.time()),
                        object='chat.completion', choices=[dict(index=0, message=msg, finish_reason='stop')],
                        usage=dict(prompt_tokens=100, completion_tokens=5, total_tokens=105))
            if cached is not None:
                data['usage']['prompt_tokens_details'] = dict(cached_tokens=cached)
            if stream:
                data['object'] = 'chat.completion.chunk'
                send(dict(data, choices=[dict(index=0, delta=msg, finish_reason=None)], usage=None))
                send(dict(data, choices=[dict(index=0, delta={}, finish_reason='stop')]))
                self.wfile.write(b'data: [DONE]\n\n')
                return
        else:
            data = dict(id='resp_'+uuid.uuid4().hex, object='response', model=model, created_at=int(time.time()),
                        status='completed', output=[dict(type='message', role='assistant',
                            content=[dict(type='output_text', text='fixture-ok', annotations=[])])],
                        usage=dict(input_tokens=100, output_tokens=5, total_tokens=105))
            if cached is not None:
                data['usage']['input_tokens_details'] = dict(cached_tokens=cached)
            if stream:
                send(dict(type='response.created', response=dict(data, output=[], status='in_progress')))
                send(dict(type='response.output_text.delta', delta='fixture-ok', output_index=0, content_index=0))
                send(dict(type='response.completed', response=data))
                return
        self.wfile.write(encode(data).encode())


def verify_cache(base, scope, db, mock):
    """Exercise the same relay, journal and account report used in production."""
    relay, trust = scope
    end = time.monotonic()+15
    checks, expected = {}, {}
    with requests.Session() as client:
        client.trust_env = False
        while time.monotonic() < end:
            try:
                ready = client.get(base+'/api/status', timeout=2).json()['data']['v7_readiness']
                if ready['routable'] == ready['armed'] == 6:
                    break
            except requests.ConnectionError:
                pass
            time.sleep(.1)
        else:
            raise AssertionError('six isolated plans were not ready')
        api = administrator(base)
        client.verify = trust
        for group, key in keys.items():
            for name in MODELS:
                mixed = name == MODELS[1]
                cases = [None, 0, 30, 90] if mixed else [{'R': None, 'F': 0, 'K': 90}[group]]*4
                expected[group, name] = [v for v in cases if v is not None]
                for i, value in enumerate(cases):
                    mock.reported_cache = value
                    chat = i < 2
                    route = 'chat/completions' if chat else 'responses'
                    payload = dict(model=name, stream=bool(i%2))
                    if chat:
                        payload['messages'] = [dict(role='user', content='fixture')]
                    else:
                        payload['input'] = 'fixture'
                    resp = client.post(relay+'/v1/'+route, headers={'Authorization':'Bearer sk-'+key},
                                       json=payload, timeout=10)
                    assert resp.status_code == 200 and 'fixture-ok' in resp.text
                    checks[resp.headers['X-Oneapi-Request-Id']] = (group, name, value)
    assert len(checks) == len(visits) == 24
    end = time.monotonic()+8
    while db.execute("select count(*) from pool_records where kind='final'").fetchone()[0] < len(checks):
        assert time.monotonic() < end
        time.sleep(.1)
    for rid, (group, name, value) in checks.items():
        doc, = db.execute("select document from pool_records where kind='final' and request_id=?", (rid,)).fetchone()
        row = json.loads(doc)
        assert row['pool_id'] == group and row['model'] == name and row['user_outcome'] == 'completed'
        assert row['input_tokens'] == (0 if value is None else 100)
        assert row['cache_read_tokens'] == (value or 0)
        assert db.execute('select count(*) from logs where type=2 and quota>0 and request_id=?', (rid,)).fetchone() == (1,)
    for (group, name), values in expected.items():
        stats = api(group, '/summary?window=60m&model='+name)['stats']
        assert stats['delivered'] == 4 and stats['trusted'] == len(values)
        assert sum(m['cache_samples'] for m in stats['measurements'].values()) == len(values)
        assert stats['usage_coverage_pct'] == len(values)*25
        assert stats['cache_pct'] == (sum(values)/len(values) if values else None)
        if not values:
            assert all(m.get('cache_pct') is None for m in stats['measurements'].values())
    print('24 cache samples: absent, zero, positive and mixed coverage matched final records, quota logs and six summaries')


def assert_scopes(client, base, db, group, index):
    # Each restriction is exercised using a fresh fixture key in its own
    # non-privileged account. A denied call must not reach any upstream.
    auth = {'Authorization': 'Bearer sk-'+keys[group]}
    data = dict(model=MODELS[0], input='offline boundary')
    uri = base+'/v1/'
    original = len(visits)
    uid = index+10
    responses = []

    def denied(method, route, headers=auth, body=None):
        resp = client.request(method, uri+route, headers=headers, json=body, timeout=6)
        responses.append(resp.status_code)
        assert 400 <= resp.status_code < 500 and len(visits) == original, (group, route, resp.status_code)
    denied('GET', 'models', {'Authorization': 'Bearer sk-'+secrets.token_hex(24)})
    denied('GET', 'models', dict(auth, **{'X-Sub-Group-Id': str([58, 92, 42][index-1])}))
    denied('GET', 'models', {'Authorization': auth['Authorization']+'-1'})
    denied('GET', 'models?group=auto')
    denied('POST', 'responses', body=dict(data, model='disabled-fixture'))
    denied('POST', 'responses', dict(auth, **{'X-Sub-User-Id': 'isolated'}), data)
    denied('POST', 'embeddings', body=dict(data))
    denied('POST', 'messages', body=dict(data))
    denied('GET', 'models/'+MODELS[0])
    # Preserve the owner and the original balance between independent cases.
    quota, = db.execute('select remain_quota from tokens where id=?', (uid,)).fetchone()
    for field, bad, good in [('status', 2, 1), ('remain_quota', 0, quota),
                             ('expired_time', NOW//1000-60, -1), ('model_limits', MODELS[1], ','.join(MODELS)),
                             ('cross_group_retry', 1, 0)]:
        db.execute('update tokens set '+field+'=? where id=?', (bad, uid))
        db.commit()
        try:
            denied('POST', 'responses', body=data)
        finally:
            db.execute('update tokens set '+field+'=?, status=1 where id=?', (good, uid))
            db.commit()
    check = client.get(uri+'models', headers=auth, timeout=4)
    assert check.ok and len(visits) == original
    print('fixed scopes', group, 'rejected', responses, 're-enabled', check.status_code)


def administrator(base):
    client = requests.Session()
    client.trust_env = False
    enc = client.get(base+'/api/user/login/encryption-key', timeout=5).json()['data']
    public_key = serialization.load_pem_public_key(enc['public_key'].encode())
    ciphertext = public_key.encrypt(admin_password.encode(), padding.OAEP(
        mgf=padding.MGF1(algorithm=hashes.SHA256()), algorithm=hashes.SHA256(), label=None))
    payload = dict(username='isolated', encryption_key_id=enc['kid'],
                   password_encrypted=base64.b64encode(ciphertext).decode())
    login = client.post(base+'/api/user/login', json=payload, timeout=6).json()
    assert login['success'] and login['data']['user']['role'] == 100
    client.headers.update({'Authorization': 'Bearer '+login['data']['access_token'],
                           'New-Api-User': str(login['data']['user']['id'])})

    def api(group, path='', method='GET', body=None, nonce=None, expect=True, code=None):
        url = base+'/api/channel/scheduler/v7'+('/pools/'+group if group else '')+path
        headers = {'Idempotency-Key': nonce or str(uuid.uuid4())} if method != 'GET' else {}
        resp = client.request(method, url, json=body, headers=headers, timeout=10)
        if code is not None:
            assert resp.status_code == code
        value = resp.json()
        assert (resp.status_code < 500 or not expect) and value['success'] == expect, (method, path, resp.status_code, value.get('code'))
        return value.get('data')
    return api


def assert_placement_links(data, replay, events):
    """Check every isolated normal placement, including plan handovers."""
    assert replay['counts']['normal'] == len(events)
    assert 'missing_dispatch' not in replay['gaps']
    accounts = {a['channel_id']: a['id'] for a in data['accounts']}
    assert len(accounts) == len(data['accounts'])  # These fixtures never rotate credentials.
    starts = [row['at'] for row in replay['rows']]
    counts, totals, overlaps = Counter(), Counter(), {}
    for event in events:
        when = event['stamp_ms']
        i = bisect_right(starts, when) - 1
        assert i >= 0 and when < data['to_ms']
        account = accounts[event['channel_id']]
        counts[i, account] += 1
        totals[i] += 1
        if replay['rows'][i].get('plan_id') != event['plan_id']:
            key = (i, account, event['plan_id'], event['config_version'])
            overlaps.setdefault(key, []).append(when)
    for i, row in enumerate(replay['rows']):
        for lane in row['lanes']:
            assert lane['sent'] == counts.pop((i, lane['id']), 0)
            if lane['sent']:
                assert lane['total'] == totals[i]
        for part in row.get('overlap', []):
            times = overlaps.pop((i, part['id'], part['plan_id'], part['routing_version']))
            assert part['sent'] == len(times)
            assert part['plan_at_ms'] <= part['first_ms'] == min(times)
            assert part['last_ms'] == max(times)
            assert 0 < part['planned'] <= 100
    assert not counts and not overlaps


def assert_real_replay(api, db):
    # Reconcile the exact first placements. A retry or continuation is
    # shown separately, and is excluded from this denominator.
    for group in GROUPS:
        cfg = api(group, '/quality/config')
        plans = api(group, '/plans?limit=6')['items']
        assert plans and all('planning_context' not in row for row in plans), 'private solver context in history'
        info = api(group)
        assert info['fixed_gateway'] and info['token_valid'] and info['gateway_models'] == MODELS
        assert not info['binding'].get('token_id') and 'quality_mappings' not in info
        api(group,'/binding','PUT',dict(base_version=cfg['version'], reason='Isolated binding check',
            token_id=66, hc_group='disabled', station_id='internal',sub_group_id=99),expect=False)
        assert api(group)['version'] == cfg['version']
        for model in MODELS:
            query = {'from': iso(NOW-3_600_000), 'to': iso(int(time.time()*1000)), 'model': model}
            data = api(group, '/quality/history', 'POST', query)
            assert data['source'] == 'dmit_v2' and data['dual_cadence'] and len(data['accounts']) == 2
            request = dict(data_id=data['data_id'], base_version=data['version'], seq=1,
                           policy=cfg['group'], profile=cfg['profile'])
            replay = api(group, '/quality/replay', 'POST', request)
            # Changing no constraints must reproduce the original frozen
            # solution, including both Rapid demands and exact reserve costs.
            for scope in ('model', 'group'):
                trial = dict(request, rules=rules(group), rules_scope=scope, seq=2 if scope == 'model' else 3)
                recomputed = api(group, '/quality/replay', 'POST', trial)
                assert len(recomputed['rows']) == len(replay['rows'])
                assert 'missing_rule_inputs' not in recomputed['gaps']
                paired = 0
                for orig, simulated in zip(replay['rows'], recomputed['rows']):
                    assert orig.get('plan_id') == simulated.get('plan_id')
                    assert orig.get('overlap') == simulated.get('overlap')
                    if not orig.get('plan_id'):
                        continue
                    for a, b in zip(orig['lanes'], simulated['lanes']):
                        assert a['id'] == b['id']
                        if a.get('planned') is None:
                            continue
                        paired += 1
                        assert abs(a['planned'] - b['adjusted']['feasible']) < 1e-6
                assert paired > 0
            print('frozen rules agree', group, model, paired)
            events = [json.loads(row[0]) for row in db.execute(
                "select document from pool_records where kind='dispatch' and pool_id=? and model=?", (group, model))]
            expected = [e for e in events if e['decision'] == 'normal' and e['attempt_no'] == 1]
            desk = api(group)
            targets = desk['published_plans']
            assert set(targets) == set(MODELS)
            assert all(p['config_version'] == desk['routing_version'] and p['short_quality_applied']
                       for p in targets.values())
            assert all('inputs' not in p for p in targets.values())
            stats = api(group, '/summary?window=24h&model='+model)['stats']
            recent = api(group, '/summary?window=60m&model='+model)['stats']
            assert recent['window'] == '60m' and stats['window'] == '24h'
            assert recent['measurements'] == stats['measurements']
            amounts = list((stats.get('measurements') or {}).values())
            assert amounts and sum(m['attempts'] for m in amounts)==len(events), 'missing per-credential measurements'
            assert all(m.get('cache_pct')==90 for m in amounts if m['delivered']>0)
            assert all(m['latency_p95_ms'] is not None for m in amounts)
            assert abs(sum(m['first_share'] for m in amounts)-100) < 1e-6
            print('observed',group,model,[(m['attempts'],m['delivered'],m['cache_pct'],m['success_pct']) for m in amounts])
            sent = sum(lane['sent'] for row in replay['rows'] for lane in row['lanes'])
            print('replay', group, model, 'sent', sent, 'ledger', len(expected), 'gaps', replay['gaps'])
            assert sent == len(expected) and sent >= 2
            assert all(lane['current'].get('feasible') == lane['adjusted'].get('feasible')
                       for row in replay['rows'] for lane in row['lanes'])
            assert_placement_links(data, replay, expected)
            if group == 'R' and model == MODELS[0]:
                print('traffic classes', replay.get('counts'))
                assert replay['counts']['retry'] == 2
    return data['data_id']


def assert_policy_change(api, db):
    path = '/quality/'
    pool = 'K'
    config = api(pool, path+'config')
    initial = api(pool)
    assert initial['version'] == config['version']
    first_version = config['version']
    model = MODELS[1]
    trial = config['presets']['conservative']
    custom = copy.deepcopy(config['rule_defaults'])
    custom['weights']['cost'] = 1.25
    custom['thresholds']['cache_ideal_pct'] = 91.5
    cmd = dict(base_version=first_version, operation='save', model=model, policy=trial,
               profile='conservative', rules=custom)
    for k in ('missing', 'null', 'invalid'):
        incorrect = copy.deepcopy(cmd)
        if k == 'missing':
            del incorrect['rules']['thresholds']['cache_pct']
        elif k == 'null':
            incorrect['rules']['weights']['cost'] = None
        else:
            incorrect['rules']['limits']['cumulative_pct'] = [0, 40, 25, 35]
        api(pool, path+'preview', 'POST', incorrect, expect=False)
    preview = api(pool, path+'preview', 'POST', cmd)
    assert api(pool)['version'] == first_version
    save = dict(cmd, reason='Isolated regression', input_digest=preview['input_digest'])
    api(pool, path+'policy', 'PUT', dict(save, input_digest='stale'), expect=False)
    assert api(pool)['version'] == first_version
    # Fail the second plan insert in this version. Neither the first plan
    # nor the policy, operation key, audit or runtime view may advance.
    db.execute("""create trigger reject_second before insert on pool_records when
        NEW.kind='plan' and NEW.pool_id='K' and NEW.version>1 and
        exists (select 1 from pool_records where kind='plan' and pool_id='K' and version=NEW.version)
        begin select raise(abort,'isolated plan write failure'); end""")
    db.commit()
    nonce = str(uuid.uuid4())
    try:
        api(pool, path+'policy', 'PUT', save, nonce, expect=False)
        assert api(pool)['version'] == first_version
        assert db.execute("select count(*) from pool_records where pool_id='K' and version>1").fetchone()[0] == 0
        print('plan write failure retained prior version')
    finally:
        db.execute('drop trigger reject_second')
        db.commit()
    # A rejected mutation must not consume the successful operation's ID.
    changed = api(pool, path+'policy', 'PUT', save, nonce)
    assert api(pool, path+'policy', 'PUT', save, nonce) == changed
    api(pool, path+'policy', 'PUT', save, expect=False)
    updated = api(pool, path+'config')
    assert updated['version'] == first_version + 1 and sorted(updated['applied']) == MODELS
    assert db.execute("select count(distinct model) from pool_records where kind='plan' and pool_id='K' and version=?",
                      (updated['version'],)).fetchone()[0] == 2
    assert updated['overrides'][model] == trial and updated['profile_overrides'][model] == 'conservative'
    assert updated['group'] == config['group'] and updated['profile'] == config['profile']
    assert model not in api('F', path+'config')['overrides']
    current = api(pool)['models']
    saved = current[model]['current']
    assert not saved['inherit'] and saved['weights']['cost'] == 1.25
    assert current[MODELS[0]]['current']['inherit']
    published = api(pool, '/summary?model='+model+'&window=24h')['plan']
    assert published['rules'] == custom
    assert published['profile'] == 'conservative'
    assert 'planning_context' not in published
    assert all(abs(lane['share'] - expected) < 1e-7
               for lane, expected in zip(published['lanes'], preview['shares'][model]))
    print('live, preview and custom rules agree', pool, model)
    for _ in range(40):
        if model in api(pool, path+'config')['applied']:
            break
        time.sleep(.25)
    restore = dict(base_version=updated['version'], operation='rollback', model=model, target_version=first_version)
    preview = api(pool, path+'preview', 'POST', restore)
    api(pool, path+'policy', 'PUT', dict(restore, reason='Isolated rollback', input_digest=preview['input_digest']))
    after = api(pool, path+'config')
    assert model not in after['overrides'] and model not in after['profile_overrides']
    assert after['version'] == first_version + 2 and after['group'] == config['group']
    assert api(pool)['models'][model]['current']['inherit']
    assert api(pool, '/summary?model='+model+'&window=24h')['plan']['rules'] == initial['defaults']
    audit = db.execute("select count(*) from pool_records where kind='audit' and pool_id=? and reason='short-policy'",
                       (pool,)).fetchone()[0]
    assert audit == 2
    print('policy atomic change, stale rejection, idempotency, rollback, audits', audit)


def assert_mapping_periods(api, db):
    path = '/quality/mappings'
    model = MODELS[0]
    before = api('F', path)
    version = before['version']
    first = [e for e in before['links'] if e['model'] == model and not e['until_ms']]
    assert len(first) == 2
    edits = []
    for a, b in zip(first, first[::-1]):
        edits.append(dict(channel_id=a['channel_id'], model=model, actual_model=model,
                          credential_revision=a['credential_revision'], remote_channel_id=b['remote_channel_id'],
                          remote_revision=b['remote_revision'], confirm=True))
    edits[0]['quality_only'] = True
    command = dict(base_version=version, reason='Local verified reassignment', edits=edits)
    # A stale revision, unconfirmed pair or collision rejects the whole change.
    for change in (dict(remote_revision='unknown'), dict(credential_revision='replaced'), dict(confirm=False)):
        invalid = copy.deepcopy(command)
        invalid['edits'][1].update(change)
        api('F', path, 'PUT', invalid, expect=False)
    api('F', path, 'PUT', dict(command, edits=edits[:1]), expect=False)
    again = api('F', path)
    assert again['links'] == before['links'] and again['version'] == version
    nonce = str(uuid.uuid4())
    saved = api('F', path, 'PUT', command, nonce)
    assert saved == api('F', path, 'PUT', command, nonce)
    new = api('F', path)
    assert new['version'] == version+1
    changed = [e for e in new['links'] if e['model'] == model]
    fresh = [e for e in changed if not e['until_ms']]
    past = [e for e in changed if e['until_ms']]
    assert len(fresh) == len(past) == 2
    assert {e['until_ms'] for e in past} == {e['from_ms'] for e in fresh} and len({e['from_ms'] for e in fresh}) == 1
    assert {(e['channel_id'],e['remote_channel_id']) for e in fresh} == {(21,22),(22,21)}
    assert [e['channel_id'] for e in fresh if e.get('quality_only')] == [edits[0]['channel_id']]
    assert all(e['remote_revision'] == 'remote-v1' for e in fresh)
    deadline = time.monotonic()+12
    while time.monotonic()<deadline:
        found = db.execute("""select document from pool_records where pool_id='F' and model=?
                 and kind='plan' and version=? order by id desc limit 1""", (model, new['version'])).fetchone()
        if found:
            new_plan = json.loads(found[0])
            break
        time.sleep(.15)
    else:
        raise AssertionError('mapping publication timeout')
    assert new_plan['plan'] is None and not new_plan.get('short_quality_applied')
    assert all(l.get('q_pct') is None and not l.get('quality_n') for l in new_plan['lanes'])
    shared = next(l for l in new_plan['lanes'] if l['channel_id'] == edits[0]['channel_id'])
    assert shared['cost_status'] != 'dmit_key_rate'
    assert api('F')['effective_modes'][model] == 'off'
    assert api('F')['effective_modes'][MODELS[1]] == 'active'
    current = new['version']
    unbind = dict(base_version=current, reason='Local removal', edits=[
        dict(model=model, channel_id=e['channel_id'], credential_revision=e['credential_revision'],
             actual_model=model, unbind=True) for e in fresh])
    api('F', path, 'PUT', unbind)
    removed = api('F',path)
    assert removed['version'] == current+1
    assert len([e for e in removed['links'] if e['model']==model and e['until_ms']])==4
    assert len([e for e in removed['links'] if not e['until_ms']])==2
    api('F',path,'PUT',command,expect=False)
    print('two-way rebind, revisions, no evidence carry-over, sibling isolation, unbind, mapping periods passed')
    return removed['version']



def verify(base, db, folder, scope=None):
    client = requests.Session()
    client.trust_env = False
    for _ in range(60):
        if db.execute("select count(*) from pool_records where kind='plan'").fetchone()[0] >= 6:
            try:
                if client.get(base+'/api/status', timeout=1).ok:
                    break
            except requests.ConnectionError:
                pass
        time.sleep(.25)
    relay = base
    if scope:
        relay, client.verify = scope
        assert client.get(relay+'/api/status', timeout=3).status_code == 404
        print('loopback HTTPS certificate verified, admin endpoint excluded')
    plans = db.execute("select document from pool_records where kind='plan'").fetchall()
    for row in plans:
        plan = json.loads(row[0])
        print('plan', plan['pool_id'], plan['model'], plan['status'], plan.get('short_quality_applied'),
              [(l['channel_id'], round(l['share'],4),l['reason']) for l in plan['lanes']])
        assert plan.get('short_quality_applied') and plan['status'] in ('ready', 'target_shortfall')
    assert len(plans) >= 6
    receipts=[]
    for n, (group, key) in enumerate(keys.items(), 1):
        auth = dict(Authorization='Bearer sk-'+key)
        uri = relay+'/v1/'
        catalog = client.get(uri+'models', headers=auth, timeout=3)
        assert catalog.status_code == 200 and sorted(m['id'] for m in catalog.json()['data']) == MODELS
        for route in ('chat/completions', 'responses'):
            for streaming in (False, True):
                model = MODELS[int(streaming)]
                data = dict(model=model, stream=streaming)
                if route == 'responses':
                    data['input'] = 'fixture-input'
                else:
                    data['messages'] = [dict(role='user', content='fixture-input')]
                before = len(visits)
                result = client.post(uri+route, headers=auth, json=data, timeout=10)
                print(group, route, streaming, result.status_code, visits[before:])
                if not result.ok:
                    detail = result.json().get('error', {})
                    print('Error code', detail.get('code'), detail.get('type'))
                assert result.status_code == 200 and 'fixture-ok' in result.text
                receipts.append(result.headers['X-Oneapi-Request-Id'])
                assert len(visits) == before+1 and visits[-1][0]//10 == n
                assert visits[-1][2:] == (model, streaming)
                if group=='R' and route=='responses' and not streaming:
                    previous = result.json()['id']
                    original = visits[-1][0]
                if streaming:
                    assert 'text/event-stream' in result.headers.get('Content-Type','')
    time.sleep(1)
    dispatches = [json.loads(r[0]) for r in db.execute("select document from pool_records where kind='dispatch' order by id")]
    assert len(dispatches)==12
    for event, visit in zip(dispatches,visits):
        print('V7',event['pool_id'],event['mode'],event['decision'],event['plan_id'][:8],event['request_id'][-8:],event['channel_id'])
        assert event['mode']=='active' and event['decision']=='normal'
        assert event['plan_id'] and event['channel_id']==visit[0] and event['model']==visit[2]
        plan=json.loads(db.execute("select document from pool_records where kind='plan' and plan_id=?",(event['plan_id'],)).fetchone()[0])
        assert plan['config_version']==event['config_version'] and plan['short_quality_applied']
        assert any(l['channel_id']==visit[0] and l['share']>0 for l in plan['lanes'])
    assert len({e['request_id'] for e in dispatches})==12
    assert [d['request_id'] for d in dispatches] == receipts, 'response and ledger identifiers differ'
    for ev in dispatches:
        billed=db.execute('select channel_id,quota from logs where type=2 and request_id=?',(ev['request_id'],)).fetchall()
        assert len(billed)==1 and billed[0][0]==ev['channel_id'] and billed[0][1]>0, 'missing matched consumption log'
    print('12 response IDs matched to attempts and consumption logs')
    assert db.execute("select count(*) from tokens where id>10 and used_quota>0 and remain_quota+used_quota=50000000").fetchone()[0]==3
    for row in db.execute("select kind,count(*) from pool_records group by kind"):
        print('ledger', *row)
    print('meter', db.execute('select id,used_quota from tokens where id>10').fetchall())
    for i, group in enumerate(keys, 1):
        assert_scopes(client, relay, db, group, i)
    auth = dict(Authorization='Bearer sk-'+keys['R'])
    resume = dict(model=MODELS[0],input='fixture continuation',previous_response_id=previous)
    before=len(visits)
    result=client.post(uri+'responses',headers=auth,json=resume,timeout=10)
    print('resume',result.status_code,visits[before:])
    assert result.ok and len(visits)==before+1 and visits[-1][0]==original
    before=len(visits)
    def denied(response):
        print('denied',response.status_code)
        assert 400<=response.status_code<500 and len(visits)==before
    denied(client.post(uri+'responses',headers=dict(Authorization='Bearer sk-'+keys['F']),json=resume,timeout=4))
    denied(client.get(uri+'models',headers=dict(Authorization='Bearer sk-'+secrets.token_hex(24)),timeout=4))
    denied(client.get(uri+'models',headers=dict(auth, **{'X-Sub-Group-Id':'58'}),timeout=4))
    denied(client.post(uri+'responses',headers=auth,json=dict(model='disabled-model',input='test'),timeout=4))
    db.execute('update tokens set status=2 where id=11')
    db.commit()
    denied(client.get(uri+'models',headers=auth,timeout=4))
    db.execute('update tokens set status=1 where id=11')
    db.commit()
    failures.extend([503,503])
    result=client.post(uri+'chat/completions',headers=auth,json=dict(model=MODELS[0],messages=[dict(role='user',content='retry in pool')]),timeout=12)
    print('retry',result.status_code,visits[before:])
    if not result.ok:
        time.sleep(1)
        print('result error code', result.json().get('error',{}).get('code'))
        for body,kind in db.execute("select document, kind from pool_records where pool_id='R' and model=? order by id desc limit 12", (MODELS[0],)):
            ev=json.loads(body)
            if kind=='plan':
                print('replan',[(l['channel_id'], round(l['share'],4),l['reason']) for l in ev['lanes']])
            else:
                print('event',kind,[(k,ev[k]) for k in ('channel_id','reason_code','decision','mode','attempt_no','binding_state','excluded') if k in ev])
    assert result.ok and len(visits)==before+3 and {v[0] for v in visits[before:]}=={11,12}
    api = administrator(base)
    for _ in range(40):
        if db.execute("select count(*) from pool_records where kind='dispatch'").fetchone()[0] == len(visits):
            break
        time.sleep(.25)
    retried_id = result.headers['X-Oneapi-Request-Id']
    retried = sorted((json.loads(value) for value, in db.execute(
        "select document from pool_records where kind='dispatch' and request_id=?", (retried_id,))),
        key=lambda ev: ev['attempt_no'])
    assert [e['attempt_no'] for e in retried]==[1,2,3]
    assert [e['channel_id'] for e in retried]==[v[0] for v in visits[before:]]
    assert all(e['pool_id']=='R' and e['mode']=='active' and e['plan_id'] for e in retried)
    assert all(e['decision']=='retry' for e in retried[1:])
    billed = db.execute("select channel_id,token_id,quota from logs where type=2 and request_id=?",(retried_id,)).fetchall()
    assert len(billed)==1 and billed[0][:2]==(retried[-1]['channel_id'],11) and billed[0][2]>0
    print('Two upstream 503s, three same-pool attempts, only the completed retry was billed')
    assert_real_replay(api, db)
    assert_policy_change(api, db)
    version = assert_mapping_periods(api, db)
    assert_key_lifecycle(client, relay, db)
    previous_plan = verify_interruption(folder, MODELS[1], db, base, api, keys, visits, client, relay)
    return version, previous_plan


def assert_key_lifecycle(client, relay, db):
    db.execute("insert into options(key,value) values('V7Bootstrap','offline')")
    db.commit()
    count = len(visits)
    for group in keys:
        old = 'sk-'+keys[group]
        new = 'sk-'+secrets.token_hex(24)
        def catalog(key):
            return client.get(relay+'/v1/models',headers={'Authorization':'Bearer '+key},timeout=5).status_code
        request = dict(group=group, current=old)
        before = transact(db,dict(request,action='status'))
        assert before['owner_file_matches']
        assert transact(db,dict(request,action='disable'))['changed']
        assert 400 <= catalog(old) < 500
        assert transact(db,dict(request,action='enable'))['changed']
        assert catalog(old) == 200
        rotation = dict(request,action='rotate',replacement=new)
        assert transact(db,rotation)['changed']
        assert not transact(db,rotation)['changed']
        assert 400 <= catalog(old) < 500 and catalog(new) == 200
        keys[group] = new[3:]
        after = transact(db,dict(group=group,current=new,action='status'))
        assert after == before and len(visits) == count
        assert all(catalog('sk-'+key)==200 for key in keys.values())
        print('lifecycle', group, 'disable/enable/rotate/repeat, quota and other groups unchanged')
    assert db.execute('select count(*) from hcv7_key_audit').fetchone()[0]==9


@contextlib.contextmanager
def edge_fixture(executable, port, folder):
    if executable is None:
        yield None
        return
    with subprocess.Popen([str(executable.resolve()),'-test.run=^TestOfflineListener$'],
                          cwd=folder,env=dict(HC_OFFLINE_PORT=str(port)),
                          stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True) as edge:
        try:
            address = edge.stdout.readline().strip()
            assert address.startswith('https://127.0.0.1:')
            yield address, str(folder/'loopback.pem')
        finally:
            edge.stdin.close()
            try:
                edge.wait(timeout=5)
            except subprocess.TimeoutExpired:
                edge.terminate()
                edge.wait(timeout=5)
            assert edge.returncode == 0


def main():
    global NOW
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binary', type=Path)
    parser.add_argument('--edge-test',type=Path)
    parser.add_argument('--sdk', action='store_true', help='Optional OpenAI Python 2.x client and --edge-test integration')
    parser.add_argument('--cache', action='store_true', help='Verify reported, zero and missing cache counters')
    parser.add_argument('--concurrent', action='store_true', help='Exercise all 24 public inference combinations concurrently')
    parser.add_argument('--migration', action='store_true', help='Exercise affinity and same-pool quality migration')
    parser.add_argument('--intake', action='store_true', help='Verify the private account inbox against an isolated socket')
    parser.add_argument('--expiry', action='store_true', help='Verify fixed-group dispatch as all six plans expire')
    parser.add_argument('--handoff',action='store_true',help='Run the concentrated delivery test in a fresh fixture')
    args = parser.parse_args()
    binary = args.binary.resolve()
    with tempfile.TemporaryDirectory() as tmp, MockServer(('127.0.0.1', 0), Upstream) as mock:
        folder = Path(tmp)
        threading.Thread(target=mock.serve_forever, daemon=True).start()
        tenant = secrets.token_hex(32)
        env = dict(BIND_ADDRESS='127.0.0.1', GOMAXPROCS='2', MEMORY_CACHE_ENABLED='true',
                   SQLITE_PATH=str(folder/'gateway.sqlite')+'?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)',
                   SQLITE_MAX_OPEN_CONNS='5', SQLITE_BUSY_TIMEOUT_MS='3500',
                   CHANNEL_SCHEDULER_STATE_PATH=str(folder/'scheduler.json'), SESSION_SECRET=secrets.token_hex(32),
                   PASSWORD_LOGIN_ENCRYPTION_ENABLED='true',
                   UPSTREAM_QUARANTINE_STATE_PATH=str(folder/'quarantine.json'), HC_V7_DISABLE_PROBES='true',
                   HC_V7_JOURNAL=str(folder/'journal'), HC_V7_OPERATIONS='true', HC_V7_REQUIRE_ACTIVE='true',
                   HC_V7_DIRECT_GROUP_KEYS='true', HC_V7_TENANT_SECRET=tenant, HC_V7_SHORT_QUALITY_POOLS='R,F,K',
                   QUALITY_REPLAY_PATH=str(folder/'gateway.json'), QUALITY_PRESSURE_PATH=str(folder/'pressure'),
                   HC_V7_QUALITY_MIGRATION_POOLS='R,F,K')
        command = [str(binary), '--log-dir=']
        subprocess.run(command, env=dict(env, HC_V7_INIT_DB_ONLY='true'), cwd=tmp, check=True,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if args.intake:
            NOW = int(time.time()*1000)-72000
        db = seed(folder, 'http://127.0.0.1:'+str(mock.server_port), tenant)
        # Choose a port after database preparation. Do not leave it unclaimed
        # while a second concurrent fixture is starting its own HTTPS edge.
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            port = sock.getsockname()[1]
        env['PORT'] = str(port)
        if args.expiry:
            cutoff = stage_expiry(folder)
        if args.intake:
            from offline_intake import verify_intake
            try:
                verify_intake(folder, db, command, env, 'http://127.0.0.1:'+str(port), administrator, stream, MODELS)
            finally:
                mock.shutdown()
                db.close()
            return
        with subprocess.Popen(command, env=env, cwd=tmp, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as gateway:
            try:
                base = 'http://127.0.0.1:'+str(port)
                # A plan in SQLite may predate HTTP readiness. In particular
                # an ephemeral TLS listener can otherwise take the unused port.
                with requests.Session() as client:
                    client.trust_env = False
                    deadline = time.monotonic()+15
                    while time.monotonic() < deadline and gateway.poll() is None:
                        try:
                            status = client.get(base+'/api/status', timeout=2, allow_redirects=False)
                            if status.status_code == 200 and status.json()['data']['v7_readiness']['published']:
                                break
                        except requests.ConnectionError:
                            pass
                        time.sleep(.05)
                    else:
                        raise AssertionError('Offline gateway not ready')
                with edge_fixture(args.edge_test, port, folder) as scope:
                    if args.handoff or args.migration or args.concurrent or args.sdk or args.expiry or args.cache:
                        try:
                            if args.cache:
                                verify_cache(base, scope or (base, True), db, mock)
                            elif args.expiry:
                                verify_expiry(MODELS, db, scope or (base, True), keys, visits, cutoff)
                            elif args.sdk:
                                from offline_recovery import verify_sdk
                                verify_sdk(MODELS, db, scope, keys, visits)
                            elif args.concurrent:
                                verify_concurrency(MODELS, db, scope or (base, True), keys, visits)
                            elif args.migration:
                                verify_migration(folder, MODELS[1], db, scope or (base, True), keys, visits, lambda: administrator(base))
                            else:
                                verify_handoff(folder, MODELS[1], db, scope or (base, True), keys['F'], visits)
                        finally:
                            mock.shutdown()
                            db.close()
                        return
                    mapping_version, previous_plan = verify(base, db, folder, scope)
            finally:
                gateway.terminate()
                gateway.wait(timeout=12)
        with subprocess.Popen(command, env=env, cwd=tmp, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as resumed:
            try:
                for _ in range(80):
                    try:
                        if requests.get(base+'/api/status', timeout=1).ok:
                            break
                    except requests.ConnectionError:
                        pass
                    time.sleep(.25)
                api = administrator(base)
                directory = api('F', '/quality/mappings')
                assert directory['version'] == mapping_version
                assert len([e for e in directory['links'] if e['until_ms']]) == 4
                assert len([e for e in directory['links'] if e['until_ms'] and e.get('quality_only')]) == 1
                assert api('K', '/quality/config')['version'] == 3
                assert api('K')['models'][MODELS[1]]['current']['inherit']
                ready_by = time.monotonic()+35
                observed = None
                while True:
                    c = api('R')
                    status = c['leader'], c['ledger_ready'], c['effective_modes']
                    if status != observed:
                        print('restart readiness', status)
                        observed = status
                    if all(status[2][m] == 'active' for m in MODELS):
                        detail = requests.get(base+'/api/status', timeout=2).json()['data']['v7_readiness']
                        assert all(detail[k] for k in ('published','ledger','leader'))
                        assert detail['armed'] == 6 and detail['routable'] == 5 and detail['protected'] == 5
                        break
                    assert time.monotonic()<ready_by
                    time.sleep(.5)
                print('restart preserved mapping history, policy inheritance and effective modes')
                verify_recovery(folder, MODELS[1], db, previous_plan)
            finally:
                resumed.terminate()
                resumed.wait(timeout=12)
                mock.shutdown()
                db.close()


if __name__ == '__main__':
    main()
