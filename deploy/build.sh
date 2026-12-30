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
for platform in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
    GOOS=${platform%-*} GOARCH=${platform#*-} build -o "$out/hosts/$platform/host" ./host/cmd/host
done
(
    cd web
    npm ci --ignore-scripts --no-audit --no-fund
    npm run build
)
cp -R web/dist "$out/web"
cp deploy/{projects-*.service,Caddyfile,backup.sh} "$out/"

tar -C "$out" -czf "$work/payload" .
# The installer checks the compressed payload before it changes any services.
sed "s/@DIGEST@/$(sha256sum "$work/payload" | cut -d' ' -f1)/" deploy/install.sh > "$work/projects.run"
cat "$work/payload" >> "$work/projects.run"
mv "$work/projects.run" dist/
(cd dist && sha256sum projects.run | tee SHA256SUMS)
