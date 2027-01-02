#!/usr/bin/env bash
# TEMPORARY, see core/internal/gateway/import.go. test.sh calls this on its fresh server:
# nobody pairs again when Gateway moves into Core, and a failed upgrade can be taken back.
# Removes everything.
set -euo pipefail
old=$1 new=$2
root=/opt/projects
fail() { echo "$*" >&2; exit 1; }

origin=http://127.0.0.1:8788
# Prints the status, for a browser with the given cookie.
browser() {
    local token=$1 method=$2 path=$3
    shift 3
    curl -qsS --noproxy '*' --max-time 10 -o "$work/answer" -w '%{http_code}' -X "$method" "$@" \
        -H "Host: ${origin#*//}" -H "Origin: $origin" -H 'Content-Type: application/json' \
        -H "Cookie: projects-dev=$token; __Host-projects=$token" "http://127.0.0.1:8788$path"
}
expect() {
    local want=$1 got
    shift
    got=$(browser "$@")
    [[ $got = "$want" ]] || fail "line ${BASH_LINENO[0]}: $3 answers $got, not $want"
}
# Sets token and id.
pair() {
    local key
    key=$("$@" pair -key-only)
    expect 201 none POST /api/pair -D "$work/headers" -d "{\"key\":\"$key\",\"name\":\"Test\"}"
    token=$(sed -nE 's/^set-cookie: [^=]+=([^;]+);.*/\1/Ip' "$work/headers")
    id=$(sed -nE 's/.*"id":"([^"]+)".*/\1/p' "$work/answer")
    [[ -n $token && -n $id ]] || fail 'Not paired'
}
old_runs() {
    [[ -x $root/current/gateway ]]
    for unit in core gateway; do
        systemctl is-active --quiet "projects-$unit"
        systemctl is-enabled --quiet "projects-$unit"
    done
}
new_runs() {
    [[ ! -e $root/current/gateway ]]
    systemctl is-active --quiet projects-core
    systemctl is-enabled --quiet projects-core
    if systemctl is-active --quiet projects-gateway || systemctl is-enabled --quiet projects-gateway 2>/dev/null; then
        fail 'The old Gateway still runs'
    fi
    if compgen -G '/var/lib/projects-core/gateway-import.db*' >/dev/null; then fail 'The copy is still there'; fi
}
files() { (cd /var/lib/projects-gateway && find . -type f -exec sha256sum {} + | sort); }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bash "$old"
old_runs
pair "$root/current/gateway"; laptop=$token
pair "$root/current/gateway"; phone=$token phone_id=$id
pair "$root/current/gateway"; tablet=$token
expect 204 "$laptop" DELETE "/api/devices/$id"
expect 401 "$tablet" GET /api/session

# Upgrades to the new release, but with the given program as Core.
broken_upgrade() {
    local stage
    stage=$(mktemp -d "$root/releases/.stage.XXXXXXXX")
    tail -n +"$(awk '/^# PAYLOAD$/{print NR+1; exit}' "$new")" "$new" | tar --no-same-owner -C "$stage" -xz
    chmod -R a+rX,go-w "$stage"
    printf '%040d\n' "$1" > "$stage/commit"
    printf '%s\n' "$2" > "$stage/core"
    if (cd "$(dirname "$new")" && bash "$stage/manage.sh" install) >"$work/output" 2>&1; then fail 'Broken upgrade succeeded'; fi
    [[ -e /var/lib/projects-core/gateway-import.db ]] || fail 'It failed before the browsers were copied'
}
old_browsers() {
    expect 200 "$laptop" GET /api/session
    expect 200 "$phone" GET /api/session
    expect 401 "$tablet" GET /api/session
}

# An upgrade that fails before it has changed the database goes back by itself.
# shellcheck disable=SC2016
broken_upgrade 1 '#!/bin/sh
[ "$1" = try ]'
old_runs
old_browsers

# One that has changed it stops both programs, and the command on the screen leads back.
broken_upgrade 2 '#!/usr/bin/python3 -I
import sqlite3, sys
if sys.argv[1] == "try":
    sys.exit()
sqlite3.connect("/var/lib/projects-core/core.db").execute("PRAGMA user_version=1000")
sys.exit(1)'
for unit in core gateway; do
    if systemctl is-active --quiet "projects-$unit"; then fail "projects-$unit runs on newer data"; fi
done
sed -n 's/^  sudo //p' "$work/output" > "$work/steps"
[[ $(wc -l < "$work/steps") = 1 ]]
bash -e "$work/steps"
old_runs
old_browsers

bash "$new"
new_runs
before=$(files)
expect 200 "$laptop" GET /api/session
expect 200 "$phone" GET /api/session
expect 401 "$tablet" GET /api/session
release=$(readlink "$root/current")
backup=(/var/backups/projects/*.tar.gz)
tar -tzf "${backup[0]}" var/lib/projects-gateway/gateway.db >/dev/null
systemctl start projects-backup.service
daily=(/var/backups/projects/daily-*.tar.gz)
tar -xzf "${daily[0]}" -C "$work" var/lib/projects-core/core.db
[[ $(python3 -I -c 'import sqlite3, sys; print(*sqlite3.connect(sys.argv[1]).execute("SELECT count(*) FROM devices").fetchone())' "$work/var/lib/projects-core/core.db") = 2 ]]

# The next upgrade does not bring the old list back.
expect 204 "$laptop" DELETE "/api/devices/$phone_id"
pair "$root/current/core"; later=$token
origin=https://projects.example.test # Another setting makes another release.
bash "$new" --no-tls projects.example.test
new_runs
[[ $(readlink "$root/current") != "$release" ]]
expect 200 "$laptop" GET /api/session
expect 200 "$later" GET /api/session
expect 401 "$phone" GET /api/session
expect 401 "$tablet" GET /api/session
[[ $(files) = "$before" ]] || fail 'The old directory has changed'

# After a successful upgrade, the release before can't read the data. It changes nothing.
if bash "$old" >"$work/output" 2>&1; then fail 'The release before runs on newer data'; fi
grep -q 'Nothing was changed' "$work/output"
new_runs
expect 200 "$laptop" GET /api/session
expect 401 "$phone" GET /api/session

systemctl disable --now projects-backup.timer projects-core
rm -rf "$root" /var/lib/projects-{core,gateway}{,.*} /var/lib/projects-caddy /var/backups/projects /etc/systemd/system/projects-*
systemctl daemon-reload
systemctl reset-failed
for user in core gateway caddy; do userdel "projects-$user"; done
echo 'Upgrade test passed'
