"""DMIT1 launcher. The registry belongs to a numeric container UID without
a host login. Pass only systemd's sealed input descriptors and drop privileges
before executing any application code or examining the request.
"""
import os
import stat

if __name__ == '__main__':
    uid = 24386
    directory = os.environ['CREDENTIALS_DIRECTORY']
    if os.getuid() != 0 or not stat.S_ISSOCK(os.fstat(0).st_mode):
        raise SystemExit(1)
    for n, name in enumerate(('policy.json', 'registry.key', 'bindings.json'), 3):
        try:
            fd = os.open(os.path.join(directory, name), os.O_RDONLY | os.O_NOFOLLOW)
        except FileNotFoundError:
            if n == 5:
                break
            raise
        if fd != n or not stat.S_ISREG(os.fstat(fd).st_mode):
            raise SystemExit(1)
        os.set_inheritable(fd, True)
    os.setgroups([])
    os.setresgid(uid, uid, uid)
    os.setresuid(uid, uid, uid)
    if os.getresuid() != (uid,)*3 or os.getresgid() != (uid,)*3 or os.getgroups():
        raise SystemExit(1)
    node = '/opt/hcv7share/node'
    os.execve(node, [node, '--jitless', '--no-warnings', '/opt/hcv7share/current/enrol.mjs'], {})
