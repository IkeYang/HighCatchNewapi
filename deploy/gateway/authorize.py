"""Record the operator's approved V7-only import before the first launch."""
import hashlib
import hmac
import json
import os
import pathlib
import secrets
import sqlite3
import sys
import time
import urllib.parse
import uuid


def check(ok, msg):
    if not ok:
        raise ValueError(msg)


def encode(obj):
    return json.dumps(obj, separators=(',', ':'), ensure_ascii=False)


def marker(secret, row):
    base = row['base_url'].strip().rstrip('/')
    digest = hashlib.sha256((base + '\0' + row['key']).encode()).hexdigest()
    return hmac.digest(secret.encode(), encode(['credential', row['id'], digest]).encode(), 'sha256').hex()


def open_source(path):
    check(path.is_absolute() and path.is_file() and not path.is_symlink() and
          not path.with_name(path.name + '-wal').exists(), 'expected stopped V7 source')
    db = sqlite3.connect(path.as_uri() + '?mode=ro&immutable=1', uri=True)
    db.row_factory = sqlite3.Row
    return db


def authorize(directory, spec):
    now = int(time.time() * 1000)
    check(directory.stat().st_mode & 0o077 == 0, 'private directory required')
    record = directory / 'approved.json'
    check(not record.exists(), 'approval already recorded')
    db = open_source(pathlib.Path(spec['source']))
    feed = json.loads(pathlib.Path(spec['feed']).read_text())
    check(feed['remote_feed'] and 0 <= now-feed['synced_ms'] <= 180000, 'refresh monitor first')
    tenant = secrets.token_hex(32)
    channels = {}
    links = []
    for ident in spec['channels']:
        row = db.execute('select * from channels where id=?', (ident,)).fetchone()
        url = urllib.parse.urlsplit(row['base_url'])
        check(row['status'] == 1 and row['type'] == 1 and url.scheme == 'https'
              and url.hostname and not url.username and not url.query and not url.fragment
              and row['key'] and not row['header_override'] and not row['param_override']
              and not json.loads(row['channel_info']).get('is_multi_key'), 'unexpected upstream')
        channels[str(ident)] = dict(marker=marker(tenant, row), revision=str(uuid.uuid4()))
    for remote, ident in spec['confirmed'].items():
        check(str(ident) in channels, 'unapproved channel')
        for stream in feed['streams']:
            if str(stream['channel_id']) != remote or stream['until_ms']:
                continue
            model = stream['actual_model']
            if model in spec['models']:
                links.append(dict(remote=int(remote), channel=ident, model=model,
                                  revision=stream['credential_revision']))
    check(len(links) == spec['expected_pairs'], 'monitor list changed, review before continuing')
    with record.open('x') as output:
        json.dump(dict(at=now, tenant=tenant, channels=channels, links=links, spec=spec), output)
    print('Approval recorded', now, 'enabled channels', len(channels), 'confirmed pairs', len(links))


if __name__ == '__main__':
    os.umask(0o077)
    authorize(pathlib.Path(sys.argv[1]), json.load(sys.stdin))
