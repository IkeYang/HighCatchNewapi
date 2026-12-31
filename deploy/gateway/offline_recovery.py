"""Recovery and admission cases for the disposable loopback gateway only."""
from collections import Counter
import concurrent.futures
import datetime
import json
import threading
import time
import uuid

import requests


def as_time(stamp):
    return datetime.datetime.fromtimestamp(stamp/1000, datetime.timezone.utc).isoformat()


def monitoring_open(stamp):
    # DMIT1 uses UTC+8. A night break resets streaks even in an offline process.
    return 1 <= (stamp // 3600000) % 24 < 18


def state(db, model, expected, since=0, good=None, why=None):
    deadline = time.monotonic()+18
    last = None
    while time.monotonic() < deadline:
        record = db.execute("""select document from pool_records where kind='plan' and
           pool_id='F' and model=? order by id desc limit 1""", (model,)).fetchone()
        if record:
            plan = json.loads(record[0])
            lane = next(l for l in plan['lanes'] if l['channel_id']==21)
            s = (lane.get('short_quality') or {}).get('state') or {}
            last = (s.get('mode'),s.get('h'),s.get('why'),s.get('good'),lane['share'])
            if (plan['as_of_ms']>=since and s.get('h')==expected and
                    (why is None or last[2]==why) and (good is None or last[3]==good)):
                assert plan['short_quality_applied'] and s.get('x')==100
                if expected == 0:
                    assert lane['share']==0 and last[0]=='stop'
                print('observed F',model,plan['plan_id'][:8],*last)
                return plan
        time.sleep(.25)
    raise AssertionError(('quality publication timeout', expected, good, last))


def publish(folder, model, event, channel=21):
    path = folder/'gateway.json'
    data = json.loads(path.read_bytes())
    line = next(s for s in data['streams'] if s['channel_id']==channel and s['actual_model']==model)
    latest = line['latest']
    at = int(time.time()*1000)-2
    identity = str(uuid.uuid4())
    row = dict(probe_id=identity,status='unknown',observed_ms=at,available_ms=at,
               seen_ms=at+1,alert=False,review=event=='review',in_monitoring_window=True)
    if event in ('gold','failed'):
        passed = event == 'gold'
        row.update(scope='both', status='ok', valid_until_ms=at+2700000, policy_version='pelican-final-v2',
                   fingerprint=True, pelican=passed, x=100 if passed else 0)
        latest.update(probe_id=identity, valid_until=as_time(at+2700000), score=int(passed),
                      pelican='pass' if passed else 'alert')
    else:
        row.update(scope='state',for_probe_id=latest['probe_id'])
    latest.update(mode='review' if row['review'] else 'normal')
    line['events'].append(row)
    data['synced_ms']=at+2
    temp = folder/'next.json'
    temp.write_text(json.dumps(data))
    temp.replace(path)
    return at


def verify_interruption(folder, model, db, base, api, keys, visits, client, relay):
    at = publish(folder, model, 'review')
    hold = state(db, model, 0, at, good=0, why='awaiting_clearance')
    assert api('F')['effective_modes'][model]=='active'
    query = {'from':as_time(at-3600000),'to':as_time(int(time.time()*1000)-1),'model':model}
    cfg = api('F','/quality/config')
    frozen = api('F','/quality/history','POST',query)
    cmd = dict(data_id=frozen['data_id'],base_version=frozen['version'],
               policy=cfg['group'],profile=cfg['profile'],seq=1)
    original = api('F','/quality/replay','POST',cmd)
    last = original['rows'][-1]
    assert last['plan_id']==hold['plan_id']
    assert any(l.get('review') and l['current'].get('h')==0 and l.get('planned')==0 for l in last['lanes'])
    def request():
        before = len(visits)
        headers = dict(Authorization='Bearer sk-'+keys['F'])
        start = time.monotonic()
        response = client.post(relay+'/v1/responses', headers=headers, timeout=7,
                               json=dict(input='isolated recovery',model=model))
        duration = time.monotonic()-start
        assert response.ok and 'fixture-ok' in response.text
        assert len(visits)==before+1 and visits[-1][0]==22
        return duration
    flag = folder/'pressure'
    flag.touch()
    try:
        api('F','/quality/replay','POST',cmd,expect=False,code=429)
        api('F','/summary?window=24h&model='+model,expect=False,code=429)
        print('pressure rejected reports; admitted healthy sibling',round(request()*1000,2),'ms')
    finally:
        flag.unlink()
    path = folder/'gateway.json'
    bad = folder/'truncated.json'
    bad.write_text('{"streams":[')
    saved = folder/'retained.json'
    path.replace(saved)
    bad.replace(path)
    try:
        gate = threading.Barrier(2,timeout=5)
        def replay():
            gate.wait()
            for seq in range(2,10):
                again = api('F','/quality/replay','POST',dict(cmd,seq=seq))
                assert again['rows']==original['rows']
        with concurrent.futures.ThreadPoolExecutor(max_workers=1) as worker:
            future = worker.submit(replay)
            gate.wait()
            duration = request()
            future.result(timeout=12)
        # Wait through a real watcher tick and verify the committed hold survives.
        deadline=time.monotonic()+6
        while time.monotonic()<deadline:
            time.sleep(min(.25,max(0,deadline-time.monotonic())))
        state(db,model,0,good=0,why='awaiting_clearance')
        assert requests.get(base+'/api/status',timeout=3).json()['data']['v7_readiness']['leader']
        print('truncated feed, eight frozen replays and healthy dispatch',round(duration*1000,2),'ms')
    finally:
        saved.replace(path)
    return hold['plan_id']


def verify_recovery(folder,model,db,previous):
    assert state(db,model,0,good=0)['plan_id']!=previous
    at=publish(folder,model,'clear')
    state(db,model,0,at,good=0,why='waiting_full_scores')
    for sample in (1,2,3):
        stamp=publish(folder,model,'gold')
        if not monitoring_open(stamp):
            state(db,model,0,stamp,good=1)
            print('overnight fixture does not accumulate a recovery streak')
            return
        state(db,model,(sample-1)*50,stamp,good=sample)
    print('review retained across restart, same-ID clear held, independent recovery 0/50/100')


def stage_expiry(folder):
    """Give the existing local probes a shared, sub-second expiration."""
    path = folder / 'gateway.json'
    data = json.loads(path.read_bytes())
    cutoff = int(time.time()) + 12
    for i, stream in enumerate(data['streams']):
        # Reproduce the 805 ms gap observed between the whole-second
        # plan cutoff and the final natural evidence expiration.
        until = cutoff * 1000 + 805 - i * 20
        assert until > cutoff * 1000
        last = stream['events'][-1]
        assert last['probe_id'] == stream['latest']['probe_id']
        last['valid_until_ms'] = until
        stream['latest']['valid_until'] = as_time(until)
    path.write_text(json.dumps(data))
    return cutoff


def verify_expiry(models, db, scope, keys, visits, cutoff):
    """Exercise the planner timer without writing the feed or a config again."""
    base, cert = scope
    assert base.startswith(('http://127.0.0.1:', 'https://127.0.0.1:'))
    scopes = [(group, model) for group in keys for model in models]
    assert len(scopes) == 6

    def latest():
        rows = db.execute("""select document from pool_records where id in
            (select max(id) from pool_records where kind='plan' group by pool_id,model)""")
        plans = [json.loads(value) for value, in rows]
        return {(p['pool_id'], p['model']): p for p in plans}

    while set(before := latest()) != set(scopes):
        assert time.time() < cutoff, 'gateway did not finish startup'
        time.sleep(.1)
    assert all(p['valid_until'] == cutoff and p['short_quality_applied'] for p in before.values())
    assert time.time() < cutoff
    barrier = threading.Barrier(len(scopes), timeout=8)

    def send(pair):
        group, model = pair
        with requests.Session() as client:
            client.trust_env = False
            barrier.wait()
            response = client.post(base + '/v1/chat/completions', verify=cert, timeout=7,
                headers={'Authorization': 'Bearer sk-' + keys[group]},
                json={'model': model, 'messages': [{'role': 'user', 'content': 'expiry fixture'}]})
            assert response.status_code == 200 and 'fixture-ok' in response.text, (pair, response.status_code)
            return response.headers['X-Oneapi-Request-Id']

    time.sleep(max(0, cutoff + .02 - time.time()))
    with concurrent.futures.ThreadPoolExecutor(max_workers=len(scopes)) as worker:
        ids = list(worker.map(send, scopes))
    assert len(visits) == len(set(ids)) == len(scopes)
    deadline = time.monotonic() + 8
    while True:
        dispatch = dict(db.execute("select request_id, document from pool_records where kind='dispatch'"))
        settled = db.execute("select count(*) from pool_records where kind='final'").fetchone()[0]
        if set(ids) == set(dispatch) and settled == len(ids):
            break
        assert time.monotonic() < deadline, 'incomplete rollover ledger'
        time.sleep(.1)
    after = latest()
    for pair, request_id in zip(scopes, ids):
        plan = after[pair]
        event = json.loads(dispatch[request_id])
        assert (event['pool_id'], event['model']) == pair
        assert event['plan_id'] == plan['plan_id'] != before[pair]['plan_id']
        assert event['mode'] == 'active' and event['decision'] == 'normal'
        assert plan['as_of_ms'] >= cutoff * 1000 + 805 and not plan.get('short_quality_applied')
        assert plan['as_of_ms'] <= event['stamp_ms'] < plan['valid_until'] * 1000
        print('Rollover', *pair, 'new basis and dispatch ms from cutoff',
              plan['as_of_ms'] - cutoff * 1000, event['stamp_ms'] - cutoff * 1000)
        assert all(l['quality_source'] == 'dmit_window' and l['cost_micros'] is not None
                   and l['cost_until'] > plan['data_as_of'] for l in plan['lanes'] if l['share'] > 0)
    print('All six expired plans replaced without a feed update, new plan and final ledger verified')


def verify_handoff(folder, model, db, scope, key, visits):
    """Exercise a concentrated long-term mix using real gateway accounting."""
    relay, cert = scope
    client = requests.Session()
    client.trust_env = False
    client.verify = cert
    headers = {'Authorization': 'Bearer sk-' + key}

    def read_plan(after, expected):
        deadline = time.monotonic()+20
        while time.monotonic() < deadline:
            row = db.execute("""select document from pool_records where kind='plan' and
              pool_id='F' and model=? order by id desc limit 1""", (model,)).fetchone()
            if row:
                plan=json.loads(row[0])
                a,b=sorted(plan['lanes'],key=lambda x:x['channel_id'])
                if plan['as_of_ms']>=after and b['short_quality']['state']['h']==expected:
                    assert plan['projection_version']==2 and plan['short_quality_applied']
                    assert abs(a['share']+b['share']-1)<1e-8
                    return plan,a,b
            time.sleep(.2)
        raise AssertionError(('missing concentrated plan',expected))

    phases = [(None,100,40),('failed',8,10),('failed',0,5),('gold',0,5),('gold',50,16),('gold',100,32)]
    night_case = False
    for step, (event, expected, count) in enumerate(phases):
        if step == 1:
            # An explicit review is enforceable at all hours. Two artificial
            # overnight scores must never be treated as consecutive failures.
            now = int(time.time()*1000)
            night_case = not monitoring_open(now) or not monitoring_open(now+15000)
        if night_case:
            event, expected = {1: ('review', 0), 2: ('clear', 0), 3: ('gold', 0)}[step]
        at = publish(folder,model,event,22) if event else 1
        overnight = not monitoring_open(at)
        if event=='gold' and overnight:
            expected=0
        plan, a, b = read_plan(at,expected)
        if step==0:
            time.sleep(.6)
        if step in (1,2) and not night_case:
            assert a['low_sample'] and a['reason']=='lower_delivery_tier'
            assert a['short_quality']['standby'] and 'quality_standby' in plan['warnings']
            assert b['short_quality']['base']==1 and abs(b['share']-expected/100)<1e-8
        elif expected == 0:
            assert b['share']==0
        elif step>=4:
            x = b['short_quality']['base']*expected/100
            assert abs(b['share']-x/(x+a['short_quality']['base']))<1e-8
        receipts = {}
        for j in range(count):
            before = len(visits)
            res = client.post(relay+'/v1/chat/completions',headers=headers,timeout=8,
                   json=dict(model=model,messages=[dict(role='user',content=f'isolated-{step}-{j}')],stream=j%2==1))
            assert res.ok and 'fixture-ok' in res.text and len(visits)==before+1
            receipts[res.headers['X-Oneapi-Request-Id']]=visits[-1][0]
            time.sleep(.05)
        assert len(receipts)==count
        selected = Counter(receipts.values())
        assert set(selected).issubset({21,22})
        if step==0:
            assert 0<selected[21]<10 and selected[22]>=20
        if step==1 and not night_case:
            assert 8<=selected[21]<=10
        if expected==0:
            assert selected=={21:count}
        deadline=time.monotonic()+6
        for request_id, channel in receipts.items():
            while True:
                rows=db.execute("select document from pool_records where kind='dispatch' and request_id=?",(request_id,)).fetchall()
                charges=db.execute("select count(*) from logs where type=2 and request_id=? and channel_id=?",(request_id,channel)).fetchone()[0]
                if rows and charges:
                    break
                assert time.monotonic()<deadline
                time.sleep(.1)
            assert len(rows)==charges==1
            ev=json.loads(rows[0][0])
            assert ev['mode']=='active' and ev['pool_id']=='F' and ev['channel_id']==channel
            assert ev['plan_id'] and ev['decision']=='normal' and ev['model']==model
            if step==1 and channel==21:
                assert ev['reason_code']=='quality_standby'
        print('local handoff',step,plan['plan_id'][:8],'H',expected,'target',round(b['share'],6),'verified',dict(selected))
        if event == 'gold' and (night_case or overnight):
            assert b['short_quality']['state']['mode'] == 'stop'
            print('night break: no recovery assumed')
            break


def verify_migration(folder, model, db, scope, keys, visits, login):
    """Follow a real Responses owner before and after a local quality stop."""
    relay, cert = scope
    client = requests.Session()
    client.trust_env = False
    client.verify = cert

    def snapshot(after=0, stopped=False):
        deadline = time.monotonic()+20
        while time.monotonic() < deadline:
            row = db.execute("""select document from pool_records where kind='plan' and
              pool_id='F' and model=? order by id desc limit 1""", (model,)).fetchone()
            if row:
                plan = json.loads(row[0])
                first, second = sorted(plan['lanes'], key=lambda x: x['channel_id'])
                state = first.get('short_quality', {}).get('state', {})
                if plan['as_of_ms'] >= after and state.get('mode') == ('stop' if stopped else 'live'):
                    assert plan['short_quality_applied'] and plan['plan_id']
                    if stopped:
                        assert first['share'] == 0 and state['h'] == 0 and second['share'] == 1
                        assert not second.get('new', False) and not second['low_sample']
                    return plan
            time.sleep(.25)
        raise AssertionError('Missing eligible migration plan')

    def send(pool, session, extra=None, parent=None, expect=True):
        body = dict(model=model, input='Next standalone text message')
        if parent:
            body['previous_response_id'] = parent
        headers = {'Authorization': 'Bearer sk-'+keys[pool], **session, **(extra or {})}
        start = len(visits)
        response = client.post(relay+'/v1/responses', headers=headers, json=body, timeout=10)
        hit = visits[start:]
        if not expect:
            assert response.status_code in (400, 403, 409, 422, 503) and not hit, (response.status_code, hit)
            return
        if not response.ok:
            error = response.json().get('error', {})
            reason = error.get('message', '').split(' (request id')[0]
            public = ('unsafe_continuation', 'relay_route_unavailable', 'upstream_state_owner_identity_changed',
                      'upstream_state_owner_conflict', 'relay_unavailable')
            print('Selection result', pool, start, list(session), response.status_code,
                  reason if reason in public else 'other', error.get('code'))
        assert response.ok and len(hit) == 1, (response.status_code, hit)
        assert hit[0][0]//10 == {'R': 1, 'F': 2}[pool]
        return hit[0][0], response.json()['id'], response.headers['X-Oneapi-Request-Id']

    def receipt(request_id):
        deadline = time.monotonic()+7
        while time.monotonic() < deadline:
            events = {kind: json.loads(value) for kind, value in db.execute(
                'select kind,document from pool_records where request_id=?', (request_id,))}
            if 'final' in events and 'dispatch' in events:
                assert events['dispatch']['mode']=='active' and events['dispatch']['plan_id']
                return events['dispatch'], events['final']
            time.sleep(.1)
        raise AssertionError('Missing attempt receipt')

    snapshot()
    time.sleep(.6)
    headers = ('X-Codex-Session-Id', 'Thread_id', 'Thread-Id', 'Session-Id')
    samples = []
    first_owner = []
    for i in range(40):
        session = {headers[i % len(headers)]: str(uuid.uuid4())}
        cid, response, request_id = send('F', session)
        samples.append((cid, session, response, request_id))
        if cid == 21:
            first_owner.append((session, response))
        time.sleep(.06)
    assert len(first_owner) >= 3 and len(first_owner) < 15
    for cid, session, _, request_id in samples[:4]:
        assert receipt(request_id)[0]['decision'] == 'normal'
        again, _, follow = send('F', session)
        dispatch, _ = receipt(follow)
        assert again == cid and dispatch['decision'] == 'owner', (cid, again, dispatch['decision'])
    shared, original = first_owner[0]
    other, _, rid = send('R', shared)
    assert receipt(rid)[0]['decision'] == 'normal'
    send('R', shared, parent=original, expect=False)
    assert send('F', shared)[0] == 21
    assert send('R', shared)[0] == other
    print('All four Responses session headers kept their owners, same client label isolated between R and F')
    now = int(time.time()*1000)
    night_case = not (monitoring_open(now) and monitoring_open(now+1000))
    if not night_case:
        publish(folder, model, 'failed', 21)
        time.sleep(.01)
        after = publish(folder, model, 'failed', 21)
    else:
        after = publish(folder, model, 'review', 21)
        print('Night fixture uses an explicit review, no synthetic failure streak')
    plan = snapshot(after, True)
    print('F prior owner paused, alternative meets health, sample, quality and cost limits', plan['plan_id'][:8])
    send('F', first_owner[1][0], parent=first_owner[1][1], expect=False)
    send('F', first_owner[2][0], extra={'X-Codex-Turn-State': 'nonportable-fixture'}, expect=False)
    if night_case:
        # A pending review blocks even a portable turn. Only an explicit
        # clearance makes it eligible to move while recovery still needs gold.
        send('F', shared, expect=False)
        after = publish(folder, model, 'clear', 21)
        plan = snapshot(after, True)
        prior = next(lane for lane in plan['lanes'] if lane['channel_id'] == 21)
        assert prior['short_quality']['state']['why'] == 'waiting_full_scores'
    target, _, rid = send('F', shared)
    event, final = receipt(rid)
    assert target == 22 and event['decision'] == 'quality_migration' and not event.get('fresh', False)
    move = final.get('quality_move', {})
    assert move.get('from') == 21 and move.get('to') == 22 and move.get('rebound_ms', 0) >= move['eligible_ms']
    next_target, _, follow = send('F', shared)
    assert next_target == 22 and receipt(follow)[0]['decision'] == 'owner'
    assert send('R', shared)[0] == other
    api = login()
    meta = api('F','/quality/history','POST',dict(model=model,**{'from':as_time(after-600000),'to':as_time(int(time.time()*1000))}))
    cfg = api('F','/quality/config')
    replay = api('F','/quality/replay','POST',dict(data_id=meta['data_id'], base_version=meta['version'],
            policy=cfg['group'], profile=cfg['profile'], seq=1))
    assert any(m['session'] == move['session'] and m['rebound_ms'] == move['rebound_ms'] for m in replay['moves'])
    print('Private references and turn state held. Completed same-group quality migration, replay and next-turn rebinding matched.')


def verify_concurrency(models, db, scope, keys, visits):
    """All 24 combinations enter together. Pair each result with exactly one debit."""
    relay, cert = scope
    deadline = time.monotonic()+18
    while time.monotonic() < deadline:
        if db.execute("select count(*) from pool_records where kind='plan'").fetchone()[0] >= 6:
            break
        time.sleep(.1)
    assert db.execute('pragma journal_mode').fetchone()[0] == 'wal'
    matrix = [(pool, model, endpoint, sse) for pool in keys for model in models
              for endpoint in ('chat/completions', 'responses') for sse in (False, True)]
    together = threading.Barrier(len(matrix), timeout=10)

    def attempt(item):
        pool, model, endpoint, sse = item
        data = dict(model=model, stream=sse)
        if endpoint == 'responses':
            data['input'] = 'Isolated simultaneous first turn'
        else:
            data['messages'] = [dict(role='user', content='Isolated simultaneous first turn')]
        with requests.Session() as client:
            client.trust_env = False
            client.verify = cert
            together.wait()
            before = time.monotonic()
            result = client.post(relay+'/v1/'+endpoint,
                                 headers={'Authorization': 'Bearer sk-'+keys[pool]}, json=data, timeout=16)
            dt = 1000*(time.monotonic()-before)
            if result.ok:
                assert 'fixture-ok' in result.text
                assert sse == ('text/event-stream' in result.headers.get('Content-Type', ''))
            return item, result.status_code, result.headers.get('X-Oneapi-Request-Id'), dt

    with concurrent.futures.ThreadPoolExecutor(max_workers=len(matrix)) as executor:
        results = list(executor.map(attempt, matrix, timeout=32))
    print('Concurrent local OpenAI matrix', dict(Counter(r[1] for r in results)),
          'upstream attempts', len(visits), 'max ms', round(max(r[3] for r in results), 1))
    failures = [(item, status) for item, status, _, _ in results if status != 200]
    assert not failures, failures
    receipts = {r[2] for r in results}
    assert None not in receipts and len(receipts)==len(visits)==len(matrix)
    deadline = time.monotonic()+8
    while time.monotonic() < deadline:
        if db.execute("select count(*) from pool_records where kind='final'").fetchone()[0] == len(results):
            break
        time.sleep(.1)
    actual_visits = Counter(visits)
    phases = dict(db.execute("select kind,count(*) from pool_records group by kind"))
    print('Ledger phases', phases)
    if phases.get('dispatch') != len(results):
        attempts = [json.loads(doc) for doc, in db.execute("select document from pool_records where kind='outcome'")]
        print('Attempt breakdown', dict(Counter((e['attempt_no'], e.get('user_outcome'),
              e.get('attribution'), e.get('health_outcome')) for e in attempts)))
        print('Consumer receipts', db.execute("select count(*),count(distinct request_id) from logs where type=2").fetchone())
        print('Balance reconciliation', db.execute("""
              select id, remain_quota+used_quota,used_quota=(select sum(quota) from logs where token_id=t.id and type=2)
              from tokens t where id>10 order by id""").fetchall())
    assert all(phases.get(k)==len(results) for k in ('intent','dispatch','outcome','final'))
    billed = Counter()
    for (pool, model, path, stream), _, rid, _ in results:
        events = {k:json.loads(doc) for k,doc in db.execute(
            'select kind,document from pool_records where request_id=?',(rid,))}
        assert {'intent','dispatch','outcome','final'} == events.keys()
        event = events['dispatch']
        channel = event['channel_id']
        assert channel//10 == {'R':1,'F':2,'K':3}[pool] and event['pool_id']==pool
        assert event['mode']=='active' and event['decision']=='normal'
        assert event['actual_model']==model and event['model']==model
        plan = json.loads(db.execute("select document from pool_records where kind='plan' and plan_id=?",
                                     (event['plan_id'],)).fetchone()[0])
        assert plan['config_version'] == event['config_version'] and plan['short_quality_applied']
        assert any(l['channel_id']==channel and l['share']>0 for l in plan['lanes'])
        actual_visits[channel, '/v1/'+path, model, stream] -= 1
        rows = db.execute('select channel_id,quota,token_id from logs where type=2 and request_id=?',(rid,)).fetchall()
        assert len(rows)==1 and rows[0][0]==channel and rows[0][1]>0 and rows[0][2]==10+channel//10
        billed[rows[0][2]] += rows[0][1]
    assert not any(actual_visits.values())
    assert len(billed)==3
    for token, total in billed.items():
        balance = db.execute('select t.used_quota,t.remain_quota,u.used_quota,u.quota from tokens t '
                             'join users u on u.id=t.user_id where t.id=?',(token,)).fetchone()
        assert balance==(total,50_000_000-total,total,50_000_000-total), (token,total,balance)
    assert db.execute('pragma quick_check').fetchone()[0]=='ok'
    print('All grouped request IDs, upstream visits, plans, quotas and consumption logs matched')

def verify_sdk(models, db, scope, keys, visits):
    """Optional official client test. Uses the disposable TLS fixture and its own CA."""
    import logging
    import ssl
    logging.disable(logging.CRITICAL)
    import openai
    import httpx

    if not scope or not scope[0].startswith('https://127.0.0.1:'):
        raise ValueError('SDK test requires the local --edge-test listener')
    base, issuer = scope
    trust = ssl.create_default_context(cafile=issuer)
    deadline = time.monotonic()+18
    while time.monotonic() < deadline:
        if db.execute("select count(*) from pool_records where kind='plan'").fetchone()[0] >= 6:
            break
        time.sleep(.1)
    print('Official OpenAI Python SDK', openai.__version__, 'loopback TLS')
    for position, pool in enumerate(keys, 1):
        with httpx.Client(verify=trust, trust_env=False, follow_redirects=False) as http:
            client = openai.OpenAI(base_url=base+'/v1', api_key='sk-'+keys[pool],
                                   http_client=http, organization='', project='', max_retries=0, timeout=10)
            assert sorted(m.id for m in client.models.list().data)==models
            for model in models:
                start = len(visits)
                msg = dict(role='user', content='Local test')
                chat = client.chat.completions.create(model=model, messages=[msg])
                assert chat.choices[0].message.content=='fixture-ok'
                stream = client.chat.completions.create(model=model, messages=[msg], stream=True)
                assert ''.join(c.choices[0].delta.content or '' for c in stream if c.choices)=='fixture-ok'
                answer = client.responses.create(model=model, input='Local test')
                assert answer.output_text=='fixture-ok' and answer.id
                continued = client.responses.create(model=model, input='Local followup', previous_response_id=answer.id)
                assert continued.id != answer.id and continued.output_text=='fixture-ok'
                events = list(client.responses.create(model=model, input='Local SSE', stream=True))
                assert ''.join(e.delta for e in events if e.type=='response.output_text.delta')=='fixture-ok'
                assert events[-1].type=='response.completed'
                sent = visits[start:]
                assert len(sent)==5 and all(hit[0]//10==position and hit[2]==model for hit in sent)
                assert sent[2][0]==sent[3][0]
                print('Verified', pool, model, 'Chat + Responses, stream, non-stream and continuation')
    deadline = time.monotonic()+8
    while time.monotonic() < deadline:
        if db.execute("select count(*) from pool_records where kind='final'").fetchone()[0] == len(visits):
            break
        time.sleep(.1)
    events = [json.loads(s) for s, in db.execute("select document from pool_records where kind='dispatch'")]
    assert len(events)==len(visits)==30
    assert all(e['mode']=='active' and e['plan_id'] for e in events)
    assert Counter(e['decision'] for e in events)=={'owner':6,'normal':24}
    assert db.execute("select count(distinct request_id),count(*) from logs where type=2").fetchone()==(30,30)
    print('30 active V7 dispatches, six owner continuations, 30 distinct usage records')
