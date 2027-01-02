"""End-to-end inbox lifecycle for offline_relay.py --intake.

All credential data is disposable, generated in this process. The socket and
New API listen on one machine. The fixture makes no external model requests.
"""
import contextlib
import json
import secrets
import socketserver
import subprocess
import threading
import time
import uuid

import requests


@contextlib.contextmanager
def mock_source(folder, models):
    received = []

    class Enrol(socketserver.StreamRequestHandler):
        def handle(self):
            self.request.settimeout(3)
            refs = json.loads(self.rfile.read(16385))
            answer = []
            for item in refs:
                assert item['id'] in (93, 94) and item['revision'] == 'remote-v1'
                received.append(item['id'])
                answer.append(dict(item, key=secrets.token_hex(24), base='https://fixture.invalid/v1',
                                   models=models if item['id'] == 93 else models[1:]))
            self.wfile.write(json.dumps(answer).encode())

    path = folder/'intake.sock'
    (folder/'intake.json').write_text(json.dumps(dict(after=90, approved=[])))
    with socketserver.UnixStreamServer(str(path), Enrol) as srv:
        worker = threading.Thread(target=srv.serve_forever, daemon=True)
        worker.start()
        try:
            yield str(path), received
        finally:
            srv.shutdown()
            worker.join(timeout=2)


@contextlib.contextmanager
def process(folder, command, env, base, administrator):
    with subprocess.Popen(command, env=env, cwd=folder, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as proc:
        try:
            end = time.monotonic()+45
            while time.monotonic() < end:
                assert proc.poll() is None
                live = None
                try:
                    live = requests.get(base+'/api/status', timeout=2).json()['data']['v7_readiness']
                except requests.ConnectionError:
                    pass
                if live and live['leader'] and live['routable'] == 6:
                    yield administrator(base)
                    return
                time.sleep(.25)
            raise AssertionError('Isolated gateway not ready')
        finally:
            proc.terminate()
            proc.wait(timeout=12)


def current(api, state, ident=93):
    end = time.monotonic()+23
    while time.monotonic() < end:
        data = api(None, '/accounts')
        for row in data['rows']:
            assert not {'key', 'base_url', 'revision', 'marker', 'local_revision'}.intersection(row)
            if row['monitor_id'] == ident and row['state'] == state and data['fresh'] and data['writable']:
                assert data['configured']
                return row
        time.sleep(.5)
    raise AssertionError(('Expected state', ident, state))


def change(api, row, action, ids=None, **kwargs):
    body = {k: row[k] for k in ('monitor_id', 'channel_id', 'input_digest')}
    return api(None, '/accounts', 'PUT', dict(body, action=action, confirm=True, pools=ids or []), **kwargs)


def verify_intake(folder, db, command, env, base, administrator, stream, models, browser=None):
    path = folder/'gateway.json'
    original = json.loads(path.read_text())
    start = original['synced_ms']

    pending = {(i, name): stream(i, name) for i in (93, 94) for name in models}

    def publish(offset, lost=False):
        snapshot = dict(original, synced_ms=start+offset, streams=list(original['streams']))
        for ident in (93, 94):
            for model in (models if ident == 93 else models[1:]):
                item = pending[ident, model].copy()
                item['latest']['name'] = 'Fixture '+str(ident)
                if lost:
                    item['until_ms'] = start+8000
                    del item['latest']
                snapshot['streams'].append(item)
        tmp = folder/'new.json'
        tmp.write_text(json.dumps(snapshot))
        tmp.replace(path)

    with mock_source(folder, models) as (endpoint, received):
        env.update(CREDENTIALS_DIRECTORY=str(folder), HC_V7_INTAKE_SOCKET=endpoint)
        publish(0)
        with process(folder, command, env, base, administrator) as api:
            row = current(api, 'waiting')
            other = current(api, 'waiting', 94)
            cid = row['channel_id']
            assert cid != other['channel_id'] and not row['pools']
            assert sorted(received) == [93, 94]
            assert db.execute('SELECT status, "group" FROM channels WHERE id=?', (cid,)).fetchone() == (2, 'v7_unassigned')
            assert not db.execute('SELECT 1 FROM abilities WHERE channel_id=?', (cid,)).fetchone()
            print('Disabled pending accounts, no abilities, no double enrolment')
            change(api, row, 'delete', expect=False, code=409)
            change(api, row, 'assign', ['F', 'F'], expect=False)
            change(api, row, 'assign', [], expect=False)
            change(api, dict(row, input_digest='0'*64), 'assign', ['R'], expect=False, code=409)
            if browser:
                browser('assign')
            else:
                nonce = str(uuid.uuid4())
                result = change(api, row, 'assign', ['R', 'F'], nonce=nonce)
                assert change(api, row, 'assign', ['R', 'F'], nonce=nonce) == result
                change(api, row, 'assign', ['K'], nonce=nonce, expect=False, code=409)
            linked = current(api, 'assigned')
            assert sorted(linked['pools']) == ['F', 'R']
            assert db.execute('select count(*) from abilities where channel_id=? and enabled=1', (cid,)).fetchone()[0] == 4
            for group in 'RFK':
                info = api(group)
                assert info['version'] == (1 if group == 'K' else 2)
                assert all(info['effective_modes'][name] == 'active' for name in models)
                for name in models:
                    plan = info['published_plans'][name]
                    lanes = [l for l in plan['lanes'] if l['channel_id'] == cid]
                    assert len(lanes) == (0 if group == 'K' else 1)
                    if lanes:
                        assert lanes[0]['share'] == 0 and lanes[0].get('q_pct') is None
                mapping = [m for m in api(group, '/quality/mappings')['links'] if m['channel_id'] == cid]
                assert len(mapping) == len(lanes)*len(models)
                assert all(m['source'] == 'monitor_enrolment' and m['from_ms'] > start for m in mapping)
            print('Explicit R/F placement, K isolated, six active plans, no pre-binding intelligence or traffic')
            original_links = {g: [m for m in api(g, '/quality/mappings')['links'] if m['channel_id'] == cid]
                              for g in 'RF'}
            change(api, linked, 'reassign', [], expect=False)
            change(api, linked, 'reassign', ['F', 'R'], expect=False, code=409)
            change(api, linked, 'reassign', ['K', 'K'], expect=False)
            change(api, other, 'reassign', ['K'], expect=False, code=409)
            if browser:
                browser('reassign')
            else:
                nonce = str(uuid.uuid4())
                result = change(api, linked, 'reassign', ['F', 'K'], nonce=nonce)
                assert change(api, linked, 'reassign', ['K', 'F'], nonce=nonce) == result
                assert result['pools'] == ['F', 'K']
            change(api, linked, 'reassign', ['R'], expect=False, code=409)
            moved = current(api, 'assigned')
            assert sorted(moved['pools']) == ['F', 'K']
            assert moved['input_digest'] != linked['input_digest']
            assigned = db.execute('select "group", model from abilities where channel_id=? and enabled=1', (cid,))
            assert set(assigned) == {(g, model) for model in models for g in ('flagship', 'official_k')}
            assert db.execute('select status, "group" from channels where id=?', (cid,)).fetchone() == (1, 'flagship,official_k')
            histories = {}
            for group in 'RFK':
                info = api(group)
                assert info['version'] == (3 if group == 'R' else 2)
                for name in models:
                    assert info['effective_modes'][name] == 'active'
                    lanes = [l for l in info['published_plans'][name]['lanes'] if l['channel_id'] == cid]
                    assert len(lanes) == (0 if group == 'R' else 1)
                    if group == 'K':
                        assert lanes[0]['share'] == 0 and lanes[0].get('q_pct') is None
                histories[group] = [m for m in api(group, '/quality/mappings')['links'] if m['channel_id'] == cid]
                assert len(histories[group]) == len(models)
            assert histories['F'] == original_links['F']
            cutover = histories['K'][0]['from_ms']
            assert all(m['until_ms'] == cutover and m['from_ms'] < cutover for m in histories['R'])
            assert all(m['from_ms'] == cutover and not m['until_ms'] and m['source'] == 'monitor_reassignment'
                       for m in histories['K'])
            audits = db.execute("select pool_id from pool_records where kind='audit' and reason='intake-reassign' and channel_id=?", (cid,))
            assert sorted(audits) == [('K',), ('R',)]
            print('R/F to F/K committed once, F preserved, R closed, K eligible only for new evidence')
        with process(folder, command, env, base, administrator) as api:
            assert sorted(current(api, 'assigned')['pools']) == ['F', 'K']
            assert sorted(received) == [93, 94]
            for group in 'RFK':
                after = [m for m in api(group, '/quality/mappings')['links'] if m['channel_id'] == cid]
                assert after == histories[group]
                info = api(group)
                for name in models:
                    assert info['effective_modes'][name] == 'active'
                    assert any(l['channel_id'] == cid for l in info['published_plans'][name]['lanes']) == (group in 'FK')
            print('Restart restored F/K membership, history and all six active plans')
            publish(10000, True)
            current(api, 'checking')
            publish(32000, True)
            current(api, 'checking')
            publish(65000, True)
            removed = current(api, 'removed')
            retained = current(api, 'removed', 94)
            assert db.execute('select count(*) from channels where id in (?,?)', (cid, other['channel_id'])).fetchone()[0] == 2
            if browser:
                browser('decide')
            else:
                change(api, retained, 'keep')
                change(api, removed, 'delete')
            current(api, 'kept', 94)
            current(api, 'deleted')
            assert not db.execute('select 1 from channels where id=?', (cid,)).fetchone()
            assert not db.execute('select 1 from abilities where channel_id=?', (cid,)).fetchone()
            assert not db.execute('select 1 from pool_credentials where channel_id=?', (cid,)).fetchone()
            assert db.execute('select status from channels where id=?', (other['channel_id'],)).fetchone() == (2,)
            for group in 'RFK':
                links = [m for m in api(group, '/quality/mappings')['links'] if m['channel_id'] == cid]
                assert len(links) == 2 and all(m['until_ms'] > m['from_ms'] for m in links)
                if group == 'R':
                    assert links == histories['R']
            print('Missing roster confirmation, explicit keep/delete, closed links and retained history')
        with process(folder, command, env, base, administrator) as again:
            current(again, 'deleted')
            current(again, 'kept', 94)
            assert sorted(received) == [93, 94]
            print('Independent process restart preserves both decisions, original six scopes ready')
