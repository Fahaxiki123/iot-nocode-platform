#!/bin/sh
set -eu
exec node "$(dirname "$0")/snapshot.mjs" backup --compress --archive "$@"
