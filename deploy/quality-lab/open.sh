#!/usr/bin/env bash
# This is an administrator's optional browser forward. Nothing runs here on behalf of BWH2.
set -eu
port=${1:-19190}
[[ $port =~ ^[1-9][0-9]{3,4}$ && $port -ge 1024 && $port -le 65535 && $port != 4186 ]]
echo "HighCatch V7  http://127.0.0.1:$port/   Ctrl+C closes this forward."
exec ssh -NT -o StrictHostKeyChecking=yes -o ExitOnForwardFailure=yes \
  -o ServerAliveInterval=15 -o ServerAliveCountMax=3 -o ControlMaster=no \
  -o ControlPath=none -L "127.0.0.1:$port:127.0.0.1:19190" bwh2
