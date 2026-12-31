"""Owner's CLI for the three independent V7 fixed-group API keys.

Run on the owner's Linux host: business.py status [R|F|K], or
business.py disable R / enable R / rotate R. No key arguments or output.
A pending rotation is safe to retry after loss of an SSH acknowledgement.
This backend is specific to the standalone V7 SQLite installation (no Redis).
"""
import argparse
import fcntl
import json
import os
from pathlib import Path
import re
import secrets
import sqlite3
import stat
import subprocess
import sys
import tempfile
import time

GROUPS = {'R': 'rapid', 'F': 'flagship', 'K': 'official_k'}
MODELS = {'gpt-6.2-sol', 'gpt-6.3-astra'}
PATH = Path('/var/lib/hcv7prod/gateway.sqlite')
ACTIONS = ('status', 'enable', 'disable', 'rotate')
REMOTE = ('ssh', '-T', '-oBatchMode=yes', '-oStrictHostKeyChecking=yes', '-oConnectTimeout=8',
          '-oServerAliveInterval=5', '-oServerAliveCountMax=2',
          'bwh2', 'test "$(hostname)" = "$(cat /etc/hcv7prod/host)" && '
          'exec runuser -u hcv7prod -- python3 -IB /opt/hcv7prod/ops/business.py --local-store')


def check(ok):
    if not ok:
        raise ValueError('invalid V7 scope or credential state')


def private(path, directory=False):
    info = path.lstat()
    check(info.st_uid == os.getuid() and stat.S_IMODE(info.st_mode) == (0o700 if directory else 0o600))
    check((stat.S_ISDIR(info.st_mode) if directory else stat.S_ISREG(info.st_mode) and info.st_nlink == 1)
          and path.resolve() == path)


def valid(key):
    return isinstance(key, str) and re.fullmatch('sk-[0-9a-f]{48}', key) is not None


def scope(db, group):
    i = tuple(GROUPS).index(group)+1
    name = GROUPS[group]
    row = db.execute("""SELECT t.key,t.status,t.remain_quota,t.used_quota,t.model_limits,
                u.quota,u.used_quota,u.request_count FROM tokens t JOIN users u ON u.id=t.user_id
                WHERE t.id=? AND t.user_id=? AND t.name=? AND t."group"=? AND u."group"=?
                AND u.username=? AND u.role=1 AND u.status=1 AND u.deleted_at IS NULL
                AND t.deleted_at IS NULL AND t.expired_time=-1 AND t.model_limits_enabled=1
                AND t.cross_group_retry=0 AND t.unlimited_quota=0 AND coalesce(t.auto_groups,'')=''
                AND NOT EXISTS(SELECT 1 FROM pool_tokens WHERE token_id=t.id)""",
                (i+10, i+200, 'V7-'+group, name, name, 'v7-key-'+group)).fetchone()
    check(row and set(row[4].split(',')) == MODELS)
    check(db.execute("SELECT 1 FROM options WHERE key='V7Bootstrap'").fetchone())
    return i+10, row


def transact(db, req):
    op, group = req['action'], req['group']
    check(op in ACTIONS and group in GROUPS and valid(req['current']))
    db.execute('BEGIN' if op == 'status' else 'BEGIN IMMEDIATE')
    try:
        tid, row = scope(db, group)
        matched = secrets.compare_digest(row[0], req['current'][3:])
        changed = False
        if op != 'status':
            check(row[1] in (1, 2))
            if op == 'rotate':
                new = req['replacement']
                check(valid(new) and new != req['current'])
                if not secrets.compare_digest(row[0], new[3:]):
                    check(matched)
                    check(db.execute('UPDATE tokens SET key=? WHERE id=? AND key=?',
                                     (new[3:], tid, row[0])).rowcount == 1)
                    changed = True
                matched = True
            else:
                check(matched)
                target = 1 if op == 'enable' else 2
                check(target == 2 or row[2] > 0 and row[5] > 0)
                if row[1] != target:
                    check(db.execute('UPDATE tokens SET status=? WHERE id=? AND status=?',
                                     (target, tid, row[1])).rowcount == 1)
                    changed = True
            if changed:
                db.execute("""CREATE TABLE IF NOT EXISTS hcv7_key_audit
                    (id INTEGER PRIMARY KEY, stamp INTEGER NOT NULL, pool TEXT NOT NULL,
                    operation TEXT NOT NULL, token_id INTEGER NOT NULL)""")
                db.execute('INSERT INTO hcv7_key_audit(stamp,pool,operation,token_id) VALUES(?,?,?,?)',
                           (int(time.time()), group, op, tid))
                tid, row = scope(db, group)
        result = dict(group=group, bound=GROUPS[group], status=row[1], changed=changed,
                      owner_file_matches=matched, quota_remaining=row[2], quota_used=row[3],
                      owner_remaining=row[5], owner_used=row[6], requests=row[7], models=sorted(MODELS))
        db.commit()
        return result
    except BaseException:
        db.rollback()
        raise


def exchange(request):
    # Reuse only this owner's dedicated management tunnel when it is open.
    path = Path.home()/'.config'/'highcatch-v7'/'console.sock'
    command = REMOTE
    if path.exists():
        private(path.parent, True)
        info = path.lstat()
        check(stat.S_ISSOCK(info.st_mode) and info.st_uid == os.getuid())
        command = (REMOTE[0], '-S', str(path), *REMOTE[1:])
    result = subprocess.run(command, input=json.dumps(request).encode(), stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, timeout=25, check=True)
    obj = json.loads(result.stdout)
    check(obj['group'] == request['group'] and obj['bound'] == GROUPS[obj['group']])
    check(set(obj['models']) == MODELS and len(result.stdout) <= 1024)
    return obj


def load(path):
    private(path)
    data = json.loads(path.read_text())
    check(set(data) == set(GROUPS) and all(valid(k) for k in data.values()) and len(set(data.values())) == 3)
    return data


def manage(folder, group, action, send=exchange):
    check(group in GROUPS and action in ACTIONS)
    private(folder, True)
    owner = folder/'business.json'
    pending = folder/('.business-'+group+'.pending')
    fd = os.open(folder, os.O_DIRECTORY | os.O_RDONLY | os.O_NOFOLLOW)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        data = load(owner)
        request = dict(group=group, action=action, current=data[group])
        if action != 'status':
            for p in folder.glob('.business-*.pending'):
                check(action == 'rotate' and p == pending)
        if action == 'rotate':
            if not pending.exists():
                candidate = {**data, group: 'sk-'+secrets.token_hex(24)}
                with tempfile.NamedTemporaryFile(mode='w', dir=folder, delete=False) as temp:
                    json.dump(candidate, temp, indent=2)
                    temp.write('\n')
                    temp.flush()
                    os.fsync(temp.fileno())
                os.replace(temp.name, pending)
                os.fsync(fd)
            candidate = load(pending)
            check(all(data[g] == candidate[g] for g in GROUPS if g != group))
            request['replacement'] = candidate[group]
        result = send(request)
        if action == 'rotate':
            check(result['owner_file_matches'])
            os.replace(pending, owner)
            os.fsync(fd)
        return result
    finally:
        os.close(fd)


def main():
    os.umask(0o077)
    if sys.argv[1:] == ['--local-store']:
        private(PATH.parent, True)
        private(PATH)
        req = json.loads(sys.stdin.buffer.read(1024))
        mode = 'ro' if req['action'] == 'status' else 'rw'
        db = sqlite3.connect(PATH.as_uri()+'?mode='+mode, uri=True, timeout=2)
        try:
            print(json.dumps(transact(db, req)))
        finally:
            db.close()
        return
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=ACTIONS)
    parser.add_argument('group', nargs='?', choices=GROUPS)
    args = parser.parse_args()
    if not args.group and args.action != 'status':
        parser.error('choose one group')
    folder = Path.home()/'.config'/'highcatch-v7'
    for g in ([args.group] if args.group else GROUPS):
        result = manage(folder, g, args.action)
        print(json.dumps(result, sort_keys=True))
        check(result['owner_file_matches'])


if __name__ == '__main__':
    try:
        main()
    except Exception:
        sys.exit('V7 operation incomplete. Check SSH, scope and private files. Retry a pending rotation with the same group.')
