"""One-time, local proof of origin for V7 channels previously approved by the owner.

Run next to the V7 deployment on BWH2. Never consult SUB here. The stopped
import is needed only for installation. A later channel, an unconfirmed group
or a rotated credential cannot acquire the cache history of its predecessor.
"""
import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import secrets
import sqlite3
import sys

GROUPS = {'rapid': 42, 'flagship': 58, 'official_k': 92}


def manifest(approval, source):
    salt = secrets.token_hex(32)
    pairs = []
    for key, item in approval['channels'].items():
        channel = int(key)
        row = source.execute('SELECT id,remark,base_url,"key","group" FROM channels WHERE id=?',
                             (channel,)).fetchone()
        origin = re.match(r'^Sub #([1-9][0-9]{0,14}) \| ', row[1] or '') if row else None
        if not origin or int(origin[1]) != channel:
            raise ValueError('Unverified original SUB account')
        data = row[2].strip().rstrip('/').encode() + b'\0' + row[3].encode()
        proof = json.dumps(['credential', channel, hashlib.sha256(data).hexdigest()],
                           separators=(',', ':')).encode()
        marker = hmac.digest(approval['tenant'].encode(), proof, 'sha256').hex()
        if not hmac.compare_digest(item['marker'], marker):
            raise ValueError('Approval no longer matches the V7 source')
        for name in row[4].split(','):
            pairs.append(dict(id=channel, gid=GROUPS[name], revision=item['revision'],
                              proof=hashlib.sha256(salt.encode() + data).hexdigest()))
    if not 1 <= len(pairs) <= 96 or len(set((p['gid'], p['id']) for p in pairs)) != len(pairs):
        raise ValueError('Invalid import scope')
    return dict(salt=salt, pairs=pairs)


def main():
    os.umask(0o077)
    if os.geteuid() or os.uname().nodename != 'admired-ponies-2.localdomain':
        return 2
    approval = json.loads(Path('/etc/hcv7prod/approved.json').read_bytes())
    source = Path(approval['spec']['source'])
    if (not source.is_file() or source.is_symlink() or source.parent != Path('/var/lib/new-api-v7')
            or source.with_name(source.name + '-wal').exists()):
        return 2
    db = sqlite3.connect(source.as_uri() + '?mode=ro&immutable=1', uri=True)
    try:
        policy = manifest(approval, db)
    finally:
        db.close()
    with Path(sys.argv[1]).open('x') as f:
        json.dump(policy, f, separators=(',', ':'))
    print('Verified V7 import scope:', len(policy['pairs']), 'account/group pairs')
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except (KeyError, ValueError, OSError, TypeError, sqlite3.Error):
        sys.exit('Could not verify the approved V7 import')
