#!/usr/bin/env bash
# Provision both certificate policies offline. No listener or ACME requests.
set -euo pipefail
release=$(realpath "$1")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$release"/{Caddyfile,preview.caddy} "$work"
cd "$work"
export PROJECTS_HOST=projects.example.test PROJECTS_PORT=18443
unset CREDENTIALS_DIRECTORY
validate() {
    "$release/caddy" adapt --config Caddyfile --validate --pretty >config 2>log
}
validate
grep -q '"on_demand": true' config

# Neither the adapted config nor diagnostics may include credential contents.
export CREDENTIALS_DIRECTORY=$work
cp "$release/wildcard.caddy" preview.caddy
printf 'cfut_' >dns-token
head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >>dns-token
validate
grep -q '"name": "cloudflare"' config
if grep -q '"on_demand": true' config || grep -qFf dns-token config log; then exit 1; fi
cp dns-token expected
printf '!' >>dns-token
if validate || grep -qFf expected config log; then exit 1; fi
