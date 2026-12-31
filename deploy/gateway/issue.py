"""Prepare owner-only credentials once. Pipe the bootstrap record to seed.py over SSH."""
from pathlib import Path
import json
import os
import secrets
import sys

from argon2.low_level import hash_secret, Type


def create(path, factory):
    if not path.exists():
        with path.open('x') as f:
            json.dump(factory(), f, indent=2)
            f.write('\n')
    st = path.lstat()
    if path.is_symlink() or not path.is_file() or st.st_uid != os.getuid() or st.st_nlink != 1 or st.st_mode & 0o077:
        raise ValueError('private owner file required')
    return json.loads(path.read_text())


if __name__ == '__main__':
    os.umask(0o077)
    folder = Path(sys.argv[1])
    folder.mkdir(mode=0o700, parents=True, exist_ok=True)
    if folder.is_symlink() or folder.stat().st_mode & 0o077 or sys.stdout.isatty():
        raise ValueError('use private credentials folder and pipe directly to bootstrap')
    admin = create(folder / 'admin.json', lambda: dict(username='v7admin', password=secrets.token_urlsafe(30)))
    keys = create(folder / 'business.json', lambda: {group: 'sk-'+secrets.token_hex(24) for group in 'RFK'})
    hashed = hash_secret(admin['password'].encode(), os.urandom(16), 2, 19456, 1, 32, Type.ID).decode()
    json.dump(dict(base=sys.argv[2], admin=admin['username'], admin_hash=hashed, quota=50_000_000,
                   keys={k: v.removeprefix('sk-') for k, v in keys.items()}, stage='shadow'), sys.stdout)
