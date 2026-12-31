#!/bin/sh
set -eu
[ "$SSH_ORIGINAL_COMMAND" = enrol-v1 ] || exit 1
exec /usr/bin/nc -N -w 7 -U /run/hcv7share/enrol.sock
