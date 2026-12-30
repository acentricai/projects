#!/usr/bin/env bash
# build.sh appends the compressed release after the last line.
set -euo pipefail
umask 022
[[ $EUID = 0 && $(uname -sm) = 'Linux x86_64' ]] || {
    echo 'Run as root on Linux x86-64' >&2
    exit 1
}
root=/opt/projects
mkdir -p "$root/releases"
stage=$(mktemp -d "$root/releases/.stage.XXXXXXXX")
trap 'rm -rf "$stage" "$stage.tar.gz"' EXIT
line=$(awk '/^# PAYLOAD$/{print NR+1; exit}' "$0")
tail -n +"$line" "$0" > "$stage.tar.gz"
echo "@DIGEST@  $stage.tar.gz" | sha256sum --check --quiet
tar --no-same-owner -C "$stage" -xzf "$stage.tar.gz"
rm "$stage.tar.gz"
chmod -R a+rX,go-w "$stage"
if ! command -v curl >/dev/null; then
    apt-get update
    apt-get install -y --no-install-recommends curl
fi
cd "$(dirname "$0")" # providers/ is next to projects.run
bash "$stage/manage.sh" install
exit 0
# PAYLOAD
