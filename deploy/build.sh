#!/usr/bin/env bash
# Build one checkout. No GitHub access or build tools needed on the server.
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ -n $(git status --porcelain) ]]; then
    echo 'Build from a clean checkout' >&2
    exit 1
fi
mkdir -p dist
work=$(mktemp -d dist/.build.XXXXXXXX)
trap 'rm -rf "$work"' EXIT
out=$work/release
mkdir "$out"
git rev-parse HEAD > "$out/commit"

export GOWORK=off CGO_ENABLED=0
build() {
    go build -mod=readonly -buildvcs=true -trimpath -ldflags='-s -w' "$@"
}
GOOS=linux GOARCH=amd64 build -o "$out/" ./core/cmd/core ./gateway/cmd/gateway
# Host archives belong to this release, never to a separately checked-out
# version. Untagged development releases sort by commit time (days, seconds).
version=$(git describe --exact-match --tags --match 'v[0-9]*' HEAD 2>/dev/null || :)
if [[ -z $version ]]; then
    timestamp=$(git show -s --format=%ct HEAD)
    version=v0.$((timestamp / 86400)).$((timestamp % 86400))
fi
printf '%s\n' "$version" > "$out/version"
go run -mod=readonly ./deploy/host -version "$version" -out "$out/hosts"
(
    cd web
    npm ci --ignore-scripts --no-audit --no-fund
    npm run build
)
cp -R web/dist "$out/web"
bash deploy/providers.sh "$work"
cp deploy/{projects-*.service,projects-backup.timer,Caddyfile,manage.sh,backup.py} "$out/"

# Caddy is also used on development servers without root or a package manager.
curl -fsSL --retry 3 https://github.com/caddyserver/caddy/releases/download/v2.11.9/caddy_2.11.9_linux_amd64.tar.gz -o "$work/caddy.tgz"
echo "5b8cb7faf8726a2028ad96a66e54e6e81e8f361bc6175e5d22bbd997cc5177fb  $work/caddy.tgz" | sha256sum --check --quiet
tar -C "$out" -xzf "$work/caddy.tgz" caddy LICENSE
mv "$out/LICENSE" "$out/Caddy-LICENSE"

tar -C "$out" -czf "$work/payload" .
# The installer checks the compressed payload before it changes any services.
sed "s/@DIGEST@/$(sha256sum "$work/payload" | cut -d' ' -f1)/" deploy/install.sh > "$work/projects.run"
cat "$work/payload" >> "$work/projects.run"
rm -rf dist/providers
mv "$work/projects.run" "$work/providers" dist/
(cd dist && sha256sum projects.run | tee SHA256SUMS)
