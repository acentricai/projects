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

# State after a hard interruption between the two atomic renames.
ln -sfn "$root/releases/$(printf '%040d' 1)" "$root/current"
bash "$release/manage.sh" backup
assert_running
