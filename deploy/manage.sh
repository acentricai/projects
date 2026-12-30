#!/usr/bin/env bash
# A release includes its own unit files, web bundle and readiness check.
set -euo pipefail
root=/opt/projects
units=(projects-core.service projects-gateway.service)

healthy() {
    local rev
    rev=$(cat "$root/current/commit")
    local probe=(curl -qfs --max-time 2 --noproxy '*')
    for _ in {1..30}; do
        if systemctl is-active --quiet projects-core && systemctl is-active --quiet projects-gateway &&
            "${probe[@]}" --unix-socket /var/lib/projects-core/operator.sock http://localhost/v1/status | grep -q "${rev:0:12}" &&
            "${probe[@]}" -o /dev/null http://127.0.0.1:8788/pair; then
            return 0
        fi
        sleep 1
    done
    echo 'Startup check failed; see journalctl -u projects-core -u projects-gateway' >&2
    return 1
}

backup() (
    local file
    install -d -m 0700 /var/backups/projects
    file=$(mktemp /var/backups/projects/"$(date -u +%Y%m%dT%H%M%SZ)".XXXXXXXX)
    trap 'rm -f "$file"' EXIT
    tar -C / -czf "$file" var/lib/projects-core var/lib/projects-gateway "${previous#/}"
    mv "$file" "$file.tar.gz"
    echo "Backup: $file.tar.gz"
)

select_release() {
    if [[ $(readlink "$root/current" || :) != "$1" ]]; then
        ln -sfn "$1" "$root/next"
        mv -Tf "$root/next" "$root/current"
    fi
    systemctl daemon-reload
    for unit in "${units[@]}"; do
        if systemctl is-failed --quiet "$unit"; then
            systemctl reset-failed "$unit"
        fi
    done
    systemctl restart "${units[@]}"
    bash "$root/current/manage.sh" healthy
}

recover() {
    if [[ -n $previous ]]; then
        echo "Restoring $previous" >&2
        select_release "$previous"
    else
        systemctl disable --now "${units[@]}" || :
        rm -f "$root/current"
    fi
}

case ${1:-} in
    healthy) healthy; exit ;;
    install|backup) ;;
    *) echo "Usage: sudo bash $0 backup" >&2; exit 2 ;;
esac
umask 022
exec 9>"$root/lock"
flock -n 9 || { echo 'Install or backup already running' >&2; exit 1; }
previous=$(readlink "$root/accepted" || :)
if [[ $(readlink "$root/current" || :) != "$previous" ]]; then
    echo 'Recovering interrupted activation' >&2
    recover
fi
if [[ $1 = backup ]]; then
    [[ -n $previous ]]
    trap 'systemctl start "${units[@]}"' EXIT
    systemctl stop "${units[@]}"
    backup
    exit 0
fi

stage=$(dirname "$(realpath "$0")")
[[ $stage = "$root/releases/".stage.* ]]
rev=$(cat "$stage/commit")
[[ $rev =~ ^[a-f0-9]{40}$ ]]
release=$root/releases/$rev
# Publish only complete, verified runtimes under the deployment lock. No copy
# into later releases (or their backups), and no download on the server.
mkdir -p "$root/runtimes"
while read -r digest file; do
    runtime=$root/runtimes/$digest
    if [[ ! -d $runtime ]]; then
        [[ -f providers/$file ]] || { echo "Copy providers/$file next to projects.run" >&2; exit 1; }
        cp "providers/$file" "$stage/archive"
        echo "$digest  $stage/archive" | sha256sum --check --quiet
        mkdir "$stage/runtime"
        tar --no-same-owner -C "$stage/runtime" -xzf "$stage/archive"
        rm "$stage/archive"
        mv "$stage/runtime" "$runtime"
    fi
    target=${file%.tar.gz}
    if [[ $target == claude ]]; then target=claude/node_modules; fi
    ln -sfn "$runtime" "$stage/providers/$target"
done < "$stage/providers.sha256"
if [[ ! -d $release ]]; then
    mv "$stage" "$release"
fi
for unit in "${units[@]}"; do
    user=${unit%.service}
    id "$user" >/dev/null 2>&1 || useradd --system --user-group --home-dir "/var/lib/$user" --shell /usr/sbin/nologin "$user"
    ln -sfn "$root/current/$unit" "/etc/systemd/system/$unit"
done

trap recover EXIT
trap 'exit 1' HUP TERM INT
if [[ -n $previous && $release != "$previous" ]]; then
    systemctl stop "${units[@]}"
    backup
fi
select_release "$release"
systemctl enable "${units[@]}"
ln -sfn "$release" "$root/next"
mv -Tf "$root/next" "$root/accepted"
trap - EXIT
echo "Running $rev"
