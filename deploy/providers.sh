#!/usr/bin/env bash
# Build Linux x64 runtime archives alongside the installer. Only the small
# Claude bridge and the checksums go in every server release.
set -euo pipefail
[[ $(uname -sm) = 'Linux x86_64' ]] || { echo 'Build on Linux x86-64' >&2; exit 1; }
work=$(realpath "$1")
out=$work/release
cli=$work/cli
bridge=$out/providers/claude
mkdir -p "$work/providers" "$bridge" "$cli"/{node,codex,agy,claude}

version() {
    awk -v key="$1" '$1 == key { gsub(/"/, "", $3); print $3 }' core/internal/provider/versions.go
}
fetch() {
    curl -fsSL --retry 3 "$1" -o "$work/download"
    echo "$2  $work/download" | "$3" --check --quiet
}

codex=$(version CodexVersion)
fetch "https://registry.npmjs.org/@openai/codex/-/codex-$codex-linux-x64.tgz" \
    27834356eb39a264c22bea2737e6bc28551c5e63f675d737141fc53e292b1907c8539789c8c67fe60bb96efa78f7ef696dbbf1d98c0ee950ccaa64fe6ab73242 sha512sum
tar -C "$cli/codex" -xzf "$work/download" --strip-components=3 package/vendor/x86_64-unknown-linux-musl
ln -s bin/codex "$cli/codex/codex"
[[ $("$cli/codex/codex" --version) = "codex-cli $codex" ]]

agy=$(version AntigravityVersion)
fetch "https://storage.googleapis.com/antigravity-public/antigravity-cli/$agy-5246849309868032/linux-x64/cli_linux_x64.tar.gz" \
    c094bc26f28e5fe1808ad9dc68362cb1e3d3baa02ddbc7431da85aee76a240887556cb34f412810cc953851b32e5cb9667013795d574b1bcfbb637c89f49c96a sha512sum
tar -C "$cli/agy" -xzf "$work/download" antigravity
mv "$cli/agy/antigravity" "$cli/agy/agy"
[[ $(AGY_CLI_DISABLE_AUTO_UPDATE=true "$cli/agy/agy" --version) = "$agy" ]]

# The contract job needs these two binaries, not the distribution archives.
if [[ ${2:-} == --cli-only ]]; then
    exit 0
fi

node_version=$(cat .node-version)
node=node-v$node_version-linux-x64
fetch "https://nodejs.org/dist/v$node_version/$node.tar.xz" \
    6c172a9ab6718f7b801fb5a7bd486af2ee5e32758086a04b84fcce2aa77095e6 sha256sum
tar -C "$cli/node" -xJf "$work/download" --strip-components=1 "$node/bin/node" "$node/LICENSE"

cp core/internal/provider/claude/{*.mjs,package.json,package-lock.json} "$bridge/"
npm ci --prefix "$bridge" --include=optional --ignore-scripts --omit=dev --no-audit --no-fund
mv "$bridge/node_modules" "$cli/claude/"
[[ -x $cli/claude/node_modules/@anthropic-ai/claude-agent-sdk-linux-x64/claude ]]
package_version() { "$cli/node/bin/node" -p 'require(process.argv[1]).version' "$cli/claude/node_modules/$1/package.json"; }
[[ $(package_version @anthropic-ai/claude-agent-sdk) = "$(version ClaudeVersion)" ]]
[[ $(package_version @modelcontextprotocol/sdk) = "$(version ClaudeMCPVersion)" ]]

# Normalize file dates and ownership so a rebuild reuses unchanged runtimes.
for runtime in node codex agy claude; do
    tar -C "$cli/$runtime" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner \
        --mode='u+rwX,go+rX,go-w' -cf - . | gzip -n -1 > "$work/providers/$runtime.tar.gz"
done
(cd "$work/providers" && sha256sum -- *.tar.gz) > "$out/providers.sha256"
