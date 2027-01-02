#!/usr/bin/env bash
# Run only on a fresh, disposable Ubuntu server. Leaves the release installed.
set -euo pipefail
root=/opt/projects
[[ $EUID = 0 && ! -e $root && ! -e /var/lib/projects-core && ! -e /var/lib/projects-gateway ]]
fail() { echo "$*" >&2; exit 1; }

# Only the first installation needs a copy of the large runtime archives.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$1" "$work/projects.run"
mkdir "$work/providers"
echo damaged > "$work/providers/agy.tar.gz"
if bash "$work/projects.run"; then fail 'Installed a corrupted runtime'; fi
[[ ! -e $root/current ]]
bash "$1"
bash "$work/projects.run"
release=$(readlink "$root/current")
(
    cd "$release/providers/claude"
    ../node/bin/node --input-type=module -e 'await import("@modelcontextprotocol/sdk/server/index.js"); await import("@anthropic-ai/claude-agent-sdk")'
)
assert_running() {
    [[ $(readlink "$root/current") = "$release" ]]
    [[ $(readlink "$root/accepted") = "$release" ]]
    for unit in core gateway; do
        systemctl is-enabled --quiet "projects-$unit"
        pid=$(systemctl show -p MainPID --value "projects-$unit")
        [[ /proc/$pid/exe -ef $release/$unit ]]
    done
    bash "$release/manage.sh" healthy
}
assert_running
link=(curl -qsS --unix-socket /var/lib/projects-core/operator.sock -X POST -H 'Projects-Client: deploy-test' -H 'Idempotency-Key: test-link' http://localhost/v1/machine-links)
[[ $("${link[@]}" -o /dev/null -w '%{http_code}') = 503 ]]
if runuser -u projects-gateway -g projects-core -- test -w /var/lib/projects-core/operator.sock; then
    fail 'Gateway can open the operator socket'
fi

# Installation and backup use the same lock.
if flock "$root/lock" bash "$1"; then fail 'Concurrent install succeeded'; fi
assert_running

# A distinct candidate that fails after the services have been stopped.
touch /var/lib/projects-core/test-attachment
stage=$(mktemp -d "$root/releases/.stage.XXXXXXXX")
cp -a "$release/." "$stage/"
printf '%040d\n' 1 > "$stage/commit"
rm "$stage/gateway"
if bash "$stage/manage.sh" install; then fail 'Broken upgrade succeeded'; fi
assert_running
backup=(/var/backups/projects/*.tar.gz)
[[ $(stat -c %a "${backup[0]}") = 600 ]]
tar -tzf "${backup[0]}" var/lib/projects-core/{core.db,test-attachment} var/lib/projects-gateway "${release#/}/hosts" >/dev/null

# Candidates that cannot change the database, or not even copy it, stop nothing.
running=$(systemctl show -p MainPID --value projects-core projects-gateway)
for part in core backup.py; do
    stage=$(mktemp -d "$root/releases/.stage.XXXXXXXX")
    cp -a "$release/." "$stage/"
    printf '%040d\n' 2 > "$stage/commit"
    case $part in
        core) printf '#!/bin/sh\necho "no such column" >&2\nexit 1\n' > "$stage/core" ;;
        backup.py) echo 'raise SystemExit("not enough space")' > "$stage/backup.py" ;;
    esac
    if bash "$stage/manage.sh" install >"$work/output" 2>&1; then fail 'An upgrade without a working database succeeded'; fi
    grep -q 'Nothing was changed' "$work/output"
    [[ $(systemctl show -p MainPID --value projects-core projects-gateway) = "$running" ]]
    [[ -z $(find /var/lib -maxdepth 1 -name '.projects-try.*') ]]
    rm -rf "$root/releases/$(printf '%040d' 2)"*
done
assert_running

# Upgrades the accepted release to one whose Core never gets ready and runs the
# given Python code when it is stopped. The previous release must not start on what
# that leaves behind, and the command on the screen must lead back.
return_from() {
    local previous stage
    previous=$(readlink "$root/accepted")
    stage=$(mktemp -d "$root/releases/.stage.XXXXXXXX")
    cp -a "$previous/." "$stage/"
    printf '%040d\n' 3 > "$stage/commit"
    echo "$newer_data" > "$stage/data"
    { printf '#!/usr/bin/python3 -I\nchange = """%s"""\n' "$1"; cat <<'CORE'; } > "$stage/core"
import signal, sqlite3, sys
from pathlib import Path
if sys.argv[1] == 'try':
    sys.exit(not Path(sys.argv[2], 'core.db').is_file())
db = Path('/var/lib/projects-core/core.db')
signal.pthread_sigmask(signal.SIG_BLOCK, [signal.SIGTERM])
signal.sigwait([signal.SIGTERM])
exec(change)
CORE
    if bash "$stage/manage.sh" install >"$work/output" 2>&1; then fail 'A release that fails to start succeeded'; fi
    if systemctl is-active --quiet projects-core; then fail 'The previous release runs on newer data'; fi
    [[ $(readlink "$root/accepted") = "$previous" && $(readlink "$root/current") != "$previous" ]]
    if bash "$previous/manage.sh" backup; then fail 'Backed up an unfinished upgrade'; fi
    if systemctl is-active --quiet projects-core; then fail 'A backup started the previous release on newer data'; fi
    sed -n 's/^  sudo //p' "$work/output" > "$work/steps"
    [[ $(wc -l < "$work/steps") = 1 ]]
    bash -e "$work/steps"
    [[ $(readlink "$root/current") = "$previous" && $(readlink "$root/accepted") = "$previous" ]]
    bash "$previous/manage.sh" healthy
}
newer_data=$(($(cat "$root/accepted/data") + 1))
return_from "sqlite3.connect(db).execute('PRAGMA user_version=$newer_data')"
assert_running
newer=(/var/lib/projects-core.*)
if runuser -u projects-core -- "$release/core" -state "${newer[0]}" -client /run/none 2>"$work/refused"; then fail 'Opened newer data'; fi
grep -q 'a newer version has changed this database' "$work/refused"
rm -rf /var/lib/projects-{core,gateway}.*

# State after a hard interruption between the two atomic renames.
ln -sfn "$root/releases/$(printf '%040d' 1)" "$root/current"
bash "$release/manage.sh" backup
assert_running

# Seed local-only project data without signing in or renting a Machine.
systemctl stop projects-gateway projects-core
runuser -u projects-core -- python3 -I - <<'PY'
import sqlite3
from pathlib import Path
root = Path('/var/lib/projects-core')
profile = root / 'accounts' / ('a-' + 'a' * 26)
profile.mkdir(mode=0o700)
(profile / 'fixture').write_text('profile')
(root / 'attachments' / 'fixture').write_text('attachment')
with sqlite3.connect(root / 'core.db') as db:
    db.execute("INSERT INTO accounts(id,provider,name,created) VALUES(?,'codex','fixture',1)", (profile.name,))
    db.execute("INSERT INTO projects(id,name,timezone,created) VALUES('pr-test','Restore me','UTC',1)")
    db.execute("INSERT INTO machines(id,host,state) VALUES('m-test','h-test','attached')")
    db.execute("INSERT INTO members(id,project,role,name,creator,machine,account,created) VALUES('mb-test','pr-test','manager','Manager','human','m-test',?,1)", (profile.name,))
    db.execute("INSERT INTO agents(id,member,model,reasoning,persistent,instructions,cwd,created) VALUES('ag-test','mb-test','fixture','',0,'','',1)")
PY
systemctl start projects-core projects-gateway
assert_running
api() { curl -qfsS --unix-socket /var/lib/projects-core/operator.sock "http://localhost/v1/$1"; }
projects=$(api projects)
[[ $projects == *'Restore me'* ]]
identity=$(api hosts/key)
pids() { systemctl show -p MainPID --value projects-core projects-gateway; }
before=$(pids)
systemctl is-enabled --quiet projects-backup.timer
systemctl is-active --quiet projects-backup.timer
systemctl start projects-backup.service
systemctl start projects-backup.service
[[ $(pids) = "$before" ]]
daily=(/var/backups/projects/daily-*.tar.gz)
[[ ${#daily[@]} = 1 && $(stat -c %a "${daily[0]}") = 600 ]]

# A sparse file larger than the disk should be refused before compression.
large=/var/lib/projects-core/attachments/oversized
truncate -s "$(df -B1 --output=size /var/backups/projects | tail -1 | tr -d ' ')" "$large"
if bash "$release/manage.sh" daily >"$work/output" 2>&1; then fail 'No space check'; fi
grep -q 'not enough space' "$work/output"
rm "$large"
[[ $(pids) = "$before" ]]

# Restore just the archive into empty state paths. No old DB, WAL or key.
systemctl stop projects-gateway projects-core
mv /var/lib/projects-{core,gateway} "$work/"
tar -C / -xzf "${daily[0]}" var/lib/projects-core var/lib/projects-gateway
systemctl start projects-core projects-gateway
assert_running
[[ $(api projects) = "$projects" && $(api hosts/key) = "$identity" ]]
cmp "$work/projects-core/attachments/fixture" /var/lib/projects-core/attachments/fixture
cmp "$work"/projects-core/accounts/*/fixture /var/lib/projects-core/accounts/*/fixture

# Serve the public origin through the actual proxy. Never request a public
# certificate or install a trust root on the runner.
stage=$(mktemp -d "$root/releases/.stage.XXXXXXXX")
cp -a "$release/." "$stage/"
sed -i '/cert_issuer acme {/,/^\s*}/c\	local_certs\n\tskip_install_trust' "$stage/Caddyfile"
grep -q local_certs "$stage/Caddyfile"
script=$(basename "$(find "$release/web/assets" -name '*.js' -print -quit)")
rm "$stage/web/assets/$script"
bash "$stage/manage.sh" install --tls-port 18443 projects.example.test
probe=(curl -ksS --noproxy '*' --max-time 5 --connect-to projects.example.test:443:127.0.0.1:18443 -o /dev/null -w '%{http_code}')
[[ $("${probe[@]}" https://projects.example.test/pair) = 200 ]]
[[ $("${probe[@]}" https://projects.example.test/machine/connect) = 403 ]]
# Also with the proxy, and if nobody can tell what happened to the database.
return_from 'db.rename(db.with_name("gone"))'
[[ $("${probe[@]}" https://projects.example.test/pair) = 200 ]]
# A tab from before the upgrade still gets its script files.
[[ $("${probe[@]}" "https://projects.example.test/assets/$script") = 200 ]]
# Check that a Host release resolves and uses the public address. Never print the link.
"${link[@]}" -f | grep -qF https://projects.example.test/machine/install
