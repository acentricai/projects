#!/bin/sh
# make dev: Core and the web client on this computer. Ctrl-C stops all.
set -eu
cd "$(dirname "$0")/.."
umask 077
mkdir -p .local/bin .local/state
go build -o .local/bin ./core/cmd/core-dev ./host/cmd/host
[ web/node_modules/.package-lock.json -nt web/package-lock.json ] || (cd web && npm ci --ignore-scripts --no-audit --no-fund)

pids=
trap 'kill $pids 2>/dev/null; wait' EXIT
trap 'exit 130' INT TERM
.local/bin/core-dev -state .local/state -listen 127.0.0.1:8788 -origin http://127.0.0.1:5191 &
pids="$pids $!"
(cd web && exec node_modules/.bin/vite) &
pids="$pids $!"
for _ in 1 2 3 4 5 6 7 8 9 10; do
	.local/bin/core-dev pair -state .local/state 2>/dev/null && break
	sleep 0.5
done
wait
