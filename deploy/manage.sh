#!/usr/bin/env bash
# A release includes its own unit files, site settings and readiness check.
set -euo pipefail
root=/opt/projects
state=/var/lib
backups=/var/backups/projects
unitdir=/etc/systemd/system
port=443
token=/etc/projects-dns-token
ctl=(systemctl)
if (( EUID != 0 )); then
    export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$EUID}
    root=$HOME/.local/share/projects
    state=$(systemd-path user-state-private)
    backups=$root/backups
    unitdir=$(systemd-path user-configuration)/systemd/user
    port=8443
    token=$HOME/.config/projects-dns-token
    ctl+=(--user)
fi
units=(projects-core.service)

fail() { echo "$*" >&2; exit 1; }

# Only validated values go into site.env. Reuse the accepted settings when
# upgrading without arguments; they roll back with the release, not the state.
site() {
    local host=127.0.0.1:8788 origin=http://127.0.0.1:8788
    if (( $# == 0 )); then
        if [[ -n $previous && -f $previous/site.env ]]; then
            local PROJECTS_HOST PROJECTS_ORIGIN PROJECTS_PORT
            # shellcheck disable=SC1091
            source "$previous/site.env"
            host=$PROJECTS_HOST origin=$PROJECTS_ORIGIN port=$PROJECTS_PORT
        else
            port=
        fi
    else
        case $1 in
            --no-tls) port=; shift ;;
            --tls-port)
                port=${2:-}
                [[ $port =~ ^[1-9][0-9]{0,4}$ && $port -le 65535 ]] || fail 'Invalid TLS port'
                shift 2 ;;
        esac
        host=${1:-}
        local label='[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
        [[ $# == 1 && ${#host} -le 253 && $host =~ ^($label\.)+$label$ ]] ||
            fail 'Expected [--no-tls | --tls-port PORT] hostname (lowercase DNS name)'
        origin=https://$host
    fi
    printf 'PROJECTS_HOST=%s\nPROJECTS_ORIGIN=%s\nPROJECTS_PORT=%s\n' "$host" "$origin" "$port"
    # Private installations expose only the address for browsers, not /machine/*.
    local machine=
    if [[ $origin == https:* ]]; then machine=$origin; fi
    printf 'PROJECTS_MACHINE_ORIGIN=%s\n' "$machine"
}

healthy() {
    local rev PROJECTS_HOST PROJECTS_PORT
    rev=$(cat "$root/current/commit")
    # shellcheck disable=SC1091
    source "$root/current/site.env"
    local probe=(curl -qfs --max-time 2 --noproxy '*')
    for _ in {1..30}; do
        if "${ctl[@]}" is-active --quiet projects-core &&
            { [[ -z $PROJECTS_PORT ]] || "${ctl[@]}" is-active --quiet projects-caddy; } &&
            "${probe[@]}" --unix-socket "$state/projects-core/operator.sock" http://localhost/v1/status | grep -q "${rev:0:12}" &&
            "${probe[@]}" -H "Host: $PROJECTS_HOST" -o /dev/null http://127.0.0.1:8788/pair; then
            return 0
        fi
        sleep 1
    done
    fail 'Startup check failed; see journalctl -u projects-core -u projects-caddy'
}

# Whether the previous release may run again. Only if the database could be read
# and has not been changed for good. The new release may be changing it right now,
# so it is stopped first. Releases from before there were data numbers read the
# first one. Every step is checked here: in a condition, Bash ignores "set -e".
can_go_back() {
    local have reads
    stop_core || return 1
    have=$(python3 -I - "$state/projects-core/core.db" <<'PY'
import sqlite3, sys
from pathlib import Path
print(sqlite3.connect(Path(sys.argv[1]).as_uri() + '?mode=ro', uri=True).execute('PRAGMA user_version').fetchone()[0])
PY
    ) || return 1
    reads=$(cat "$previous/data" 2>/dev/null || echo 1)
    [[ $have =~ ^[0-9]+$ && $reads =~ ^[0-9]+$ ]] && (( have <= reads ))
}

# The new release changes a copy of the database first. Nothing is stopped yet.
# Never call it in a condition: it relies on "set -e".
rehearse() (
    copy=$(mktemp -d "$state/.projects-try.XXXXXXXX")
    trap 'rm -rf "$copy"' EXIT
    as=()
    if (( EUID == 0 )); then
        chown projects-core: "$copy"
        as=(runuser -u projects-core --)
    fi
    backup copy "$copy"
    "${as[@]}" "$release/core" try "$copy"
)

backup() {
    python3 -I "${release:-$previous}/backup.py" "${1:-backup}" "$state" "$backups" "${2:-$previous}"
}

# TEMPORARY, with everything here that names Gateway, backup.py and test-upgrade.sh. See
# core/internal/gateway/import.go. Until January 2027 Gateway was a program of its own, and
# a release from then needs it when we go back.
has_gateway() { [[ -n $1 && -x $1/gateway ]]; }

stop_core() {
    "${ctl[@]}" stop projects-core || return 1
    [[ ! -e $unitdir/projects-gateway.service ]] || "${ctl[@]}" stop projects-gateway
}

# The old database stays where it is, so that going back works. Core gets a copy, but only
# from a release that still used it. Later, Core knows better who was removed.
copy_browsers() {
    local suffix core=$state/projects-core old=$state/projects-gateway/gateway.db
    rm -f "$core"/gateway-import.db{,-wal,-shm}
    for suffix in '' -wal; do
        [[ -f $old$suffix && ! -L $old$suffix ]] || continue
        install -m 600 -o "$(stat -c %u "$core")" -g "$(stat -c %g "$core")" "$old$suffix" "$core/gateway-import.db$suffix"
    done
}

select_release() {
    local unit
    units=(projects-core.service)
    unit=$unitdir/projects-gateway.service
    if has_gateway "$1"; then
        units+=(projects-gateway.service)
    elif [[ -L $unit ]]; then
        # Its installer stops this unit before it goes back, so systemd must know it.
        local old
        old=$(readlink -e "$unit" || :)
        "${ctl[@]}" disable --now projects-gateway.service || :
        rm -f "$unit"
        if [[ -n $old ]]; then ln -s "$old" "$unit"; fi
    fi
    if [[ -f $1/site.env ]] && grep -q '^PROJECTS_PORT=.' "$1/site.env"; then
        units+=(projects-caddy.service)
    elif [[ -L $unitdir/projects-caddy.service ]]; then
        "${ctl[@]}" disable --now projects-caddy.service
    fi
    if [[ ! -f $1/projects-backup.timer && -L $unitdir/projects-backup.timer ]]; then
        # Rolling back to a release from before there was a timer.
        "${ctl[@]}" disable --now projects-backup.timer
        rm -f "$unitdir"/projects-backup.{service,timer}
    fi
    if [[ $(readlink "$root/current" || :) != "$1" ]]; then
        ln -sfn "$1" "$root/next"
        mv -Tf "$root/next" "$root/current"
    fi
    mkdir -p "$unitdir"
    for unit in "${units[@]}"; do
        ln -sfn "$root/current/$unit" "$unitdir/$unit"
    done
    if [[ -f $1/projects-backup.timer ]]; then
        for unit in projects-backup.{service,timer}; do
            ln -sfn "$root/current/$unit" "$unitdir/$unit"
        done
    fi
    "${ctl[@]}" daemon-reload
    # A sequence of deliberate restarts (install, rollback, restore) can hit
    # systemd's start limit even for a healthy service. Fresh units may not be
    # loaded yet, so only the restart below is required to succeed.
    "${ctl[@]}" reset-failed "${units[@]}" 2>/dev/null || :
    "${ctl[@]}" restart "${units[@]}"
    bash "$root/current/manage.sh" healthy
    "${ctl[@]}" enable "${units[@]}"
    if [[ -f $1/projects-backup.timer ]]; then
        "${ctl[@]}" enable --now --force projects-backup.timer
    fi
}

recover() {
    if [[ -z $previous ]]; then
        "${ctl[@]}" disable --now projects-backup.timer || :
        "${ctl[@]}" disable --now "${units[@]}" || :
        rm -f "$root/current"
    elif can_go_back; then
        echo "Restoring $previous" >&2
        select_release "$previous"
        rm -f "$root/before-upgrade"
    else
        "${ctl[@]}" stop "${units[@]}" || :
        how_to_return >&2
    fi
}

how_to_return() {
    local sudo='sudo '
    if (( EUID != 0 )); then sudo=; fi
    echo "
The new release did not start, and the previous one can't work with the database
as it is now. Both are stopped. Nothing is lost.

Either install a release that fixes this, in the usual way."
    if [[ -f $root/before-upgrade ]]; then
        echo "
Or return to the previous release and the copy from just before the upgrade. What
happened after that is lost, and commands and paid work from then may run again:

  ${sudo}bash ${release:-$(readlink "$root/current")}/manage.sh return
"
    fi
}

# Everything that can fail for lack of space comes before the first change, and it
# can be repeated after an interruption.
return_to_copy() {
    local copy name stamp names=(projects-core)
    if has_gateway "$previous"; then names+=(projects-gateway); fi
    [[ -n $previous && -f $root/before-upgrade ]] || fail 'There is no failed upgrade to return from'
    copy=$(mktemp -d "$state/.projects-return.XXXXXXXX")
    # shellcheck disable=SC2064
    trap "rm -rf '$copy'" EXIT
    tar -C "$copy" -xzf "$(cat "$root/before-upgrade")" "${names[@]/#/${state#/}/}"
    stop_core
    stamp=$(date -u +%Y%m%dT%H%M%SZ)
    for name in "${names[@]}"; do
        if [[ -e $state/$name ]]; then mv "$state/$name" "$state/$name.$stamp"; fi
        mv "$copy/${state#/}/$name" "$state/$name"
    done
    select_release "$previous"
    rm "$root/before-upgrade"
    echo "Running $previous again. The state of the failed upgrade is in $state/projects-*.$stamp"
}

case ${1:-} in
    healthy) healthy; exit ;;
    install|backup|daily|return) ;;
    *) fail "Usage: bash $0 backup|daily|return" ;;
esac
umask 022
exec 9>"$root/lock"
flock -n 9 || fail 'Install or backup already running'
previous=$(readlink "$root/accepted" || :)
if [[ $1 = daily ]]; then
    [[ -n $previous && $(readlink "$root/current") = "$previous" ]] || fail 'Backup skipped: install incomplete'
    for unit in "${units[@]}"; do "${ctl[@]}" is-active --quiet "$unit" || fail "Backup skipped: $unit is down"; done
    backup daily
    exit 0
fi
if [[ $1 = return ]]; then
    return_to_copy
    exit 0
fi
if [[ $(readlink "$root/current" || :) = "$previous" ]]; then
    rm -f "$root/before-upgrade" # Of an upgrade that is over.
elif [[ -z $previous ]] || can_go_back; then
    echo 'Recovering interrupted activation' >&2
    recover
elif [[ $1 = backup ]]; then
    how_to_return >&2
    fail 'Backup skipped: the last upgrade did not finish'
fi
if [[ $1 = backup ]]; then
    [[ -n $previous ]]
    trap '"${ctl[@]}" start "${units[@]}"' EXIT
    "${ctl[@]}" stop "${units[@]}"
    backup
    exit 0
fi
shift
stage=$(dirname "$(realpath "$0")")
[[ $stage = "$root/releases/".stage.* ]]
rev=$(cat "$stage/commit")
[[ $rev =~ ^[a-f0-9]{40}$ ]]
site "$@" > "$stage/site.env"
release=$root/releases/$rev
# Publish only complete, verified runtimes under the deployment lock. No copy
# into later releases (or their backups), and no download on the server.
mkdir -p "$root/runtimes"
while read -r digest file; do
    runtime=$root/runtimes/$digest
    if [[ ! -d $runtime ]]; then
        [[ -f providers/$file ]] || fail "Copy providers/$file next to projects.run"
        cp "providers/$file" "$stage/archive"
        echo "$digest  $stage/archive" | sha256sum --check --quiet
        mkdir "$stage/runtime"
        tar --no-same-owner -C "$stage/runtime" -xzf "$stage/archive"
        rm "$stage/archive"
        mv "$stage/runtime" "$runtime"
    fi
    target=${file%.tar.gz}
    if [[ $target == claude ]]; then
        # Node resolves transitive imports from the physical node_modules.
        target=claude/node_modules
        runtime+=/node_modules
    fi
    ln -sfn "$runtime" "$stage/providers/$target"
done < "$stage/providers.sha256"
if grep -q '^PROJECTS_ORIGIN=https:' "$stage/site.env"; then
    release+=.$(sha256sum "$stage/site.env" | cut -c1-12)
fi
# Choose the policy at install time, even on reinstalling the same commit.
# Only systemd and Caddy read the token; no contents go into the release.
if grep -q '^PROJECTS_PORT=.' "$stage/site.env" && [[ -e $token || -L $token ]]; then
    [[ -f $token && ! -L $token && $(stat -c '%u:%a' "$token") = "$EUID:600" ]] ||
        fail 'The DNS token must be a regular file owned by the installer user, mode 0600'
    release+=.wildcard
    mv "$stage/wildcard.caddy" "$stage/preview.caddy"
    credential=/etc/projects-dns-token
    if (( EUID != 0 )); then credential=%h/.config/projects-dns-token; fi
    sed -i "/^\[Service\]/a LoadCredential=dns-token:$credential" "$stage/projects-caddy.service"
fi
if (( EUID != 0 )); then
    # Hide the user's token and Caddy's private copy in these mount namespaces.
    sed -i '/^\[Service\]/a InaccessiblePaths=-%h/.config/projects-dns-token -%t/credentials/projects-caddy.service' \
        "$stage"/projects-core.service
    # Keep one unit definition per service. The user manager has no accounts,
    # low ports or multi-user.target; %h, %S and %t resolve in its own scope.
    sed -i -e '/^User=/d; /^SupplementaryGroups=/d; /^AmbientCapabilities=/d' \
        -e 's|/opt/projects/|%h/.local/share/projects/|g' -e 's/ProtectHome=yes/ProtectHome=read-only/' \
        -e 's/multi-user.target/default.target/' "$stage"/*.service
else
    for unit in "$stage"/projects-{core,caddy}.service; do
        user=$(basename "$unit" .service)
        id "$user" >/dev/null 2>&1 || useradd --system --user-group --home-dir "/var/lib/$user" --shell /usr/sbin/nologin "$user"
    done
fi
if [[ ! -d $release ]]; then
    mv "$stage" "$release"
fi

if [[ -n $previous && $release != "$previous" ]]; then
    trap 'echo "This release cannot upgrade the database. Nothing was changed" >&2' EXIT
    rehearse
fi
trap recover EXIT
trap 'exit 1' HUP TERM INT
if [[ -n $previous && $release != "$previous" ]]; then
    touch "$previous/.accepted"
    stop_core
    backup
    # A fix for an unfinished upgrade keeps the copy from before the first attempt.
    if [[ ! -f $root/before-upgrade ]]; then
        find "$backups" -name '2*.tar.gz' -printf '%C@ %p\n' | sort -n | tail -1 | cut -d' ' -f2- > "$root/before-upgrade"
    fi
    if has_gateway "$previous"; then copy_browsers; fi
fi
select_release "$release"
ln -sfn "$release" "$root/next"
mv -Tf "$root/next" "$root/accepted"
trap - EXIT
rm -f "$root/before-upgrade"
backup prune "$release" || echo 'Could not prune old releases' >&2
echo "Running $rev"
# Do not issue a credential into CI output or a redirected install log.
if [[ -z $previous && -t 1 ]]; then
    "$release/core" pair -state "$state/projects-core"
fi
