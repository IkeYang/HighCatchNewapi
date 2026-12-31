"""Bootstrap only a new, stopped V7 gateway SQLite. Secrets never go to stdout."""
import hashlib
import json
import os
from pathlib import Path
import secrets
import sqlite3
import sys
import time

from authorize import check, encode, marker, open_source

GROUPS = {'R': ('rapid', 42), 'F': ('flagship', 58), 'K': ('official_k', 92)}


def digest(value):
    return hashlib.sha256(encode(value).encode()).hexdigest()


def import_channels(db, source, approved):
    channels = {}
    for key, credential in approved['channels'].items():
        ident = int(key)
        row = source.execute('select * from channels where id=?', (ident,)).fetchone()
        check(row and row['status'] == 1 and row['type'] == 1 and
              marker(approved['tenant'], row) == credential['marker'], 'upstream changed since approval')
        groups = row['group'].split(',')
        check(set(groups) <= {g[0] for g in GROUPS.values()}, 'unexpected group')
        models = sorted(set(row['models'].split(',')) - {'gpt-5.6-luna', 'gpt-6-luna'})
        check(models and not json.loads(row['model_mapping'] or '{}'), 'review model mapping')
        db.execute('insert into channels(id,type,key,status,name,base_url,models,"group",model_mapping,'
                   'channel_info,weight,priority,created_time,setting,settings,auto_ban) '
                   "values(?,1,?,1,?,?,?,?,'{}','{}',?,?,?,'{}','{}',?)",
                   (ident, row['key'], row['name'], row['base_url'], ','.join(models),
                    row['group'], row['weight'], row['priority'], int(time.time()), row['auto_ban']))
        db.execute('insert into pool_credentials(channel_id,marker,revision) values(?,?,?)',
                   (ident, credential['marker'], credential['revision']))
        db.executemany('insert into abilities("group",model,channel_id,enabled,priority,weight) values(?,?,?,1,?,?)',
                       [(group, name, ident, row['priority'], row['weight']) for group in groups for name in models])
        channels[ident] = (groups, models, credential['revision'])
    return channels


def import_pools(db, source, approved, channels, owner, flags):
    stage = flags['stage']
    check(stage in ('shadow', 'active'), 'invalid rollout')
    spec = approved['spec']
    feed = json.loads(Path(spec['feed']).read_text())
    check(0 <= int(time.time()*1000)-feed['synced_ms'] <= 180000, 'stale feed')
    current = {(r['channel_id'], r['actual_model'], r['credential_revision'])
               for r in feed['streams'] if not r['until_ms']}
    links = {(m['channel'], m['model']): m for m in approved['links']}
    bound = set()
    for i, (pool, (group, gid)) in enumerate(GROUPS.items(), 1):
        cfg = json.loads(source.execute('select document from pool_controls where scope=?', (pool,)).fetchone()[0])
        binding = cfg['binding']
        check(binding['hc_group'] == group and binding['sub_group_id'] == gid
              and binding['station_id'] == 'sub-main', 'unexpected pool binding')
        binding.update(token_id=i, generation=1)
        cfg['version'] += 1
        cfg['routing_version'] += 1
        cfg['quality_mappings'] = []
        for model, mc in list(cfg['models'].items()):
            policy = mc['current']
            check(not mc.get('draft') and policy['model'] == model, 'review outstanding draft')
            members = []
            for m in policy['members']:
                cid = m['channel_id']
                if cid not in channels:
                    continue
                groups, models, rev = channels[cid]
                if model not in models or group not in groups:
                    continue
                m['credential_revision'] = rev
                members.append(m)
                link = links.get((cid, model))
                if link is not None:
                    check((link['remote'], model, link['revision']) in current, 'monitor credential changed')
                    cfg['quality_mappings'].append(dict(
                        channel_id=cid, account_id='V7-'+str(cid), model=model, actual_model=model,
                        credential_revision=rev, remote_channel_id=link['remote'], remote_revision=link['revision'],
                        generation=1, binding_version=cfg['version'], from_ms=approved['at'], until_ms=0,
                        source='owner_confirmed', confirmed_by=owner))
                    bound.add((cid, model))
            if not members:
                check(model not in spec['models'], 'no authorized destinations')
                del cfg['models'][model]
                continue
            policy['members'] = members
            mc.update(mode='off', rollout_bp=0, on_evidence=False)
            if model in spec['models']:
                check(policy['strategy'] == 'auto', 'automatic policy required')
                mc.update(mode=stage, rollout_bp=10000 if stage == 'active' else 0, on_evidence=True)
        db.execute('insert into pool_controls(scope,version,document) values(?,?,?)',
                   (pool, cfg['version'], encode(cfg)))
        db.execute('insert into pool_tokens(token_id,pool_id,revoked) values(?,?,0)', (i, pool))
        print(pool, len(cfg['models']), 'policies', len(cfg['quality_mappings']), 'links', stage)
        for row in source.execute("select document,stamp from pool_facts where kind='pool_inputs' and pool_id=?", (pool,)):
            op = json.loads(row['document'])
            for value in op['values'].values():
                cid = value['channel_id']
                check(cid in channels and group in channels[cid][0], 'unapproved override')
                prior = source.execute('select revision from pool_credentials where channel_id=?', (cid,)).fetchone()
                check(prior and prior[0] == value['credential_revision'], 'expired override')
                value['credential_revision'] = channels[cid][2]
            op['generation'] = 1
            db.execute("insert into pool_facts(fact_id,kind,pool_id,stamp,document) values(?,'pool_inputs',?,?,?)",
                       (digest(['pool_inputs', pool]), pool, row['stamp'], encode(op)))
    check(bound == set(links), 'unmatched operator confirmation')


def users(db, models, flags, now):
    check(flags['admin_hash'].startswith('$argon2id$') and 500_000 <= flags['quota'] <= 500_000_000,
          'invalid bootstrap credentials')
    def user(uid, name, group, role=1, password='!'):
        db.execute('insert into users(id,username,password,display_name,role,status,"group",quota,aff_code,'
                   'created_at,setting) values(?,?,?,?,?,1,?,?,?,?,?)',
                   (uid, name, password, name, role, group, flags['quota'], secrets.token_hex(4), now, '{}'))
    user(1, flags['admin'], 'default', 100, flags['admin_hash'])
    for i, (pool, (group, gid)) in enumerate(GROUPS.items(), 1):
        for local in (False, True):
            uid = (200 if local else 100)+i
            user(uid, ('v7-key-' if local else 'v7-bind-')+pool, group)
            key = flags['keys'][pool] if local else secrets.token_hex(24)
            check(len(key) == 48 and key.isalnum(), 'unexpected key format')
            db.execute('insert into tokens(id,user_id,key,status,name,"group",created_time,accessed_time,'
                       'expired_time,remain_quota,unlimited_quota,model_limits_enabled,model_limits,cross_group_retry) '
                       'values(?,?,?,1,?,?,?,?, -1,?,0,1,?,0)',
                       (i+10 if local else i, uid, key, ('V7-' if local else 'binding-')+pool, group, now, now,
                        flags['quota'], ','.join(models)))


def seed(path, directory, flags):
    check(path.name == 'gateway.sqlite' and path.is_absolute() and not path.is_symlink()
          and path.is_file() and not path.stat().st_mode & 0o077 and path.stat().st_nlink == 1
          and path.parent.stat().st_mode & 0o077 == 0, 'expected private gateway database')
    now = int(time.time())
    db = sqlite3.connect(path.as_uri()+'?mode=rw', uri=True, timeout=2)
    try:
        db.execute('begin immediate')
        check(db.execute('pragma quick_check').fetchone() == ('ok',), 'damaged gateway database')
        if db.execute("select 1 from options where key='V7Bootstrap'").fetchone():
            from business import scope
            for pool in GROUPS:
                _, row = scope(db, pool)
                check(secrets.compare_digest(row[0], flags['keys'][pool]) and row[1] == 1
                      and row[2] > 0 and row[5] > 0, 'review key status')
            print('Existing delivery matches, no change')
            return
        for table in ('users', 'tokens', 'channels', 'abilities', 'pool_tokens', 'pool_facts',
                      'pool_controls', 'pool_credentials', 'pool_records', 'setups'):
            check(not db.execute('select 1 from '+table+' limit 1').fetchone(), 'requires fresh schema')
        approved = json.loads((directory / 'approved.json').read_text())
        spec = approved['spec']
        source = open_source(Path(spec['source']))
        channels = import_channels(db, source, approved)
        users(db, spec['models'], flags, now)
        import_pools(db, source, approved, channels, 1, flags)
        settings = dict(source.execute("select key,value from options where key in "
                        "('GroupRatio','UserUsableGroups','SelfUseModeEnabled','QuotaForNewUser')"))
        check(json.loads(settings['GroupRatio']) == dict(default=1, rapid=1.08, flagship=1.5, official_k=2.18),
              'review group prices')
        settings.update(RegisterEnabled='false', PasswordRegisterEnabled='false', QuotaForNewUser='0',
                        V7Bootstrap=str(approved['at']), ServerAddress=flags['base'], SystemName='HighCatch V7')
        db.executemany('insert or replace into options(key,value) values(?,?)', settings.items())
        db.execute("insert into setups(version,initialized_at) values('v7',?)", (now,))
        check(not db.execute('pragma foreign_key_check').fetchone(), 'broken reference')
        db.commit()
        print('Committed new gateway with', len(channels), 'channels and 3 business keys')
    finally:
        db.close()


if __name__ == '__main__':
    os.umask(0o077)
    seed(Path(sys.argv[1]), Path(sys.argv[2]), json.load(sys.stdin))
