#!/bin/sh
# make dev: Core, Gateway and the web client on this computer. Ctrl-C stops all.
set -eu
cd "$(dirname "$0")/.."
umask 077
mkdir -p .local/bin .local/state
go build -o .local/bin ./core/cmd/core-dev ./gateway/cmd/gateway ./host/cmd/host
[ web/node_modules/.package-lock.json -nt web/package-lock.json ] || (cd web && npm ci --ignore-scripts --no-audit --no-fund)

pids=
trap 'kill $pids 2>/dev/null; wait' EXIT
trap 'exit 130' INT TERM
.local/bin/core-dev -state .local/state -client .local/client.sock &
pids="$pids $!"
.local/bin/gateway -listen 127.0.0.1:8788 -core .local/client.sock &
pids="$pids $!"
(cd web && exec node_modules/.bin/vite) &
pids="$pids $!"
wait
