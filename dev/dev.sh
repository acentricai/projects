#!/bin/sh
# make dev: Core, Gateway and the web client on this computer. Ctrl-C stops all.
set -eu
cd "$(dirname "$0")/.."
umask 077
mkdir -p .local/bin .local/state .local/gateway
go build -o .local/bin ./core/cmd/core-dev ./gateway/cmd/gateway ./host/cmd/host
[ web/node_modules/.package-lock.json -nt web/package-lock.json ] || (cd web && npm ci --ignore-scripts --no-audit --no-fund)

pids=
trap 'kill $pids 2>/dev/null; wait' EXIT
trap 'exit 130' INT TERM
.local/bin/core-dev -state .local/state -client .local/client.sock &
pids="$pids $!"
.local/bin/gateway -listen 127.0.0.1:8788 -origin http://127.0.0.1:5191 -core .local/client.sock -state .local/gateway &
pids="$pids $!"
(cd web && exec node_modules/.bin/vite) &
pids="$pids $!"
for _ in 1 2 3 4 5 6 7 8 9 10; do
	.local/bin/gateway pair -state .local/gateway 2>/dev/null && break
	sleep 0.5
done
wait
