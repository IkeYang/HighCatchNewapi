#!/usr/bin/python3
"""Socket-activated reader for the BWH2 V7 instance.

Runs once per bounded request. Request and response are kernel pipes; the web
process has neither a database password, Docker access nor a network client.
The deployer owns the SQL file, both pipes and their parent. No shell commands
or SQL identifiers, URLs, record bodies or connection options come from V7.
"""
from pathlib import Path
import os
import re
import resource
import signal
import stat
import subprocess
import sys
import time

GROUPS = {b"R": "42", b"F": "58", b"K": "92"}
BASE = Path(__file__).resolve().parent
REQUEST = re.compile(rb"([a-f0-9]{32}) ([RFK]) (-|[1-9][0-9]{0,14}(?:,[1-9][0-9]{0,14}){0,31})\n")
PG = ("-c default_transaction_read_only=on -c statement_timeout=1400 "
      "-c lock_timeout=200 -c application_name=hc_v7_sub_read "
      "-c max_parallel_workers_per_gather=0 -c work_mem=1MB -c jit=off")


def idle_sample():
    cpu = list(map(int, Path("/proc/stat").read_text().splitlines()[0].split()[1:9]))
    return sum(cpu), cpu[3]


def headroom():
    memory = Path("/proc/meminfo").read_text().split("MemAvailable:")[1].split()[0]
    if int(memory) < 4 * 1024 * 1024 or os.getloadavg()[0] > os.cpu_count() * .75:
        return False
    total, idle = idle_sample()
    time.sleep(.18)
    end, free = idle_sample()
    return (free - idle) >= max(1, end - total) * .25


def query(pool, ids):
    if not headroom():
        return b"busy"
    selected = ids.decode("ascii") if ids != b"-" else ""
    if selected and len(set(selected.split(","))) != len(selected.split(",")):
        return b"invalid"
    args = ["/usr/bin/docker", "exec", "-i", "-e", "PGOPTIONS=" + PG,
            "bwh2-production-migration-postgres16", "psql", "-X", "-w", "-qAt",
            "-v", "ON_ERROR_STOP=1", "-v", "gid=" + GROUPS[pool],
            "-v", "ids={" + selected + "}", "-d", "sub2api"]
    with (BASE / "sub-read.sql").open("rb") as sql:
        result = subprocess.run(args, stdin=sql, stdout=subprocess.PIPE,
                                stderr=subprocess.DEVNULL, timeout=5, check=False,
                                env={"PATH": "/usr/bin:/bin", "HOME": "/nonexistent",
                                     "LANG": "C.UTF-8", "DOCKER_HOST": "unix:///var/run/docker.sock"})
    body = result.stdout.strip()
    if result.returncode != 0 or not body.startswith(b"{") or b"\n" in body or len(body) > 2_000_000:
        return b"unavailable"
    return body


def main():
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    signal.alarm(8)
    if os.geteuid() != 0 or os.getenv("LISTEN_PID") != str(os.getpid()) or os.getenv("LISTEN_FDS") != "1":
        return 2
    if not stat.S_ISFIFO(os.fstat(3).st_mode):
        return 2
    packet = REQUEST.fullmatch(os.read(3, 4096))
    if not packet:
        return 0
    nonce, pool, ids = packet.groups()
    path = os.environ["V7_FEED_DIR"]
    if path not in ("/run/new-api-v7-source", "/run/new-api-v7-source-trial"):
        return 2
    fd = os.open(path + "/reply", os.O_WRONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC)
    try:
        meta = os.fstat(fd)
        if not stat.S_ISFIFO(meta.st_mode) or meta.st_uid != 0 or meta.st_mode & 0o037:
            return 2
        os.set_blocking(fd, True)
        try:
            data = query(pool, ids)
        except (OSError, subprocess.SubprocessError, ValueError):
            data = b"unavailable"
        payload = memoryview(nonce + b" " + data + b"\n")
        while payload:
            payload = payload[os.write(fd, payload):]
    finally:
        os.close(fd)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, KeyError):
        # Client cancellation or disabled host adapter. Never print upstream data.
        sys.exit(0)
