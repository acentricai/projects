#!/usr/bin/env bash
# build.sh appends the compressed release after the last line.
set -euo pipefail
umask 022
[[ $(uname -sm) = 'Linux x86_64' ]] || { echo 'Requires Linux x86-64' >&2; exit 1; }
root=/opt/projects
if [[ ${1:-} = --user && $EUID != 0 ]]; then
    shift
    root=$HOME/.local/share/projects
elif [[ $EUID != 0 ]]; then
    echo 'Use sudo for a system installation or --user for development' >&2
    exit 1
fi
mkdir -p "$root/releases"
stage=$(mktemp -d "$root/releases/.stage.XXXXXXXX")
trap 'rm -rf "$stage" "$stage.tar.gz"' EXIT
line=$(awk '/^# PAYLOAD$/{print NR+1; exit}' "$0")
tail -n +"$line" "$0" > "$stage.tar.gz"
echo "@DIGEST@  $stage.tar.gz" | sha256sum --check --quiet
tar --no-same-owner -C "$stage" -xzf "$stage.tar.gz"
rm "$stage.tar.gz"
chmod -R a+rX,go-w "$stage"
if ! command -v curl >/dev/null || ! python3 -I -c 'import sqlite3, tarfile'; then
    [[ $EUID = 0 ]] || { echo 'Install curl and Python 3 first' >&2; exit 1; }
    apt-get update
    apt-get install -y --no-install-recommends curl python3
fi
cd "$(dirname "$0")" # providers/ is next to projects.run
bash "$stage/manage.sh" install "$@"
exit 0
# PAYLOAD
