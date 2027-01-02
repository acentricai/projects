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
    go build -mod=readonly -trimpath -ldflags='-s -w' "$@"
}
GOOS=linux GOARCH=amd64 build -buildvcs=true -o "$out/" ./core/cmd/core ./gateway/cmd/gateway
"$out/core" data > "$out/data" # What it can read, for a way back.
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
cp deploy/{projects-*.service,projects-backup.timer,Caddyfile,*.caddy,manage.sh,backup.py} "$out/"

# Keep Caddy and its DNS plugin pinned separately from the product's Go modules.
(
    release=$PWD/$out
    cd deploy/caddy
    GOOS=linux GOARCH=amd64 build -buildvcs=false -o "$release/caddy" .
    go mod verify
    "$release/caddy" version | grep -E '^v2\.11\.9 '
    "$release/caddy" list-modules --versions | grep -Fx 'dns.providers.cloudflare v0.2.4'

    # Caddy and caddy-dns/cloudflare use Apache-2.0; libdns/cloudflare uses MIT.
    license=$release/Caddy-LICENSE
    cat "$(go list -mod=readonly -m -f '{{.Dir}}/LICENSE' github.com/caddyserver/caddy/v2)" > "$license"
    printf '\n--- github.com/libdns/cloudflare ---\n\n' >> "$license"
    cat "$(go list -mod=readonly -m -f '{{.Dir}}/LICENSE' github.com/libdns/cloudflare)" >> "$license"
)

bash deploy/test-caddy.sh "$out"

tar -C "$out" -czf "$work/payload" .
# The installer checks the compressed payload before it changes any services.
sed "s/@DIGEST@/$(sha256sum "$work/payload" | cut -d' ' -f1)/" deploy/install.sh > "$work/projects.run"
cat "$work/payload" >> "$work/projects.run"
rm -rf dist/providers
mv "$work/projects.run" "$work/providers" dist/
(cd dist && sha256sum projects.run | tee SHA256SUMS)
