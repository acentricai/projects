#!/bin/sh
# make check: the one required check, the same here and on GitHub. Go skips the
# tests of packages that a change does not affect, so it stays short.
set -eu
cd "$(dirname "$0")/.."
base=${BASE:-origin/main}

changed=$(git diff --name-only "$base...HEAD"; git ls-files --modified --deleted --others --exclude-standard)
# CHECK_ALL=1 runs every step, whatever has changed.
touched() { [ -n "${CHECK_ALL:-}" ] || printf '%s\n' "$changed" | grep -Eq "$1"; }
step() {
	start=$(date +%s)
	echo "→ $*"
	"$@"
	echo "  $(($(date +%s) - start)) s"
}

formatted() {
	files=$(gofmt -l core dev gateway host internal test)
	[ -z "$files" ] || { echo "run make fmt for:"; echo "$files"; exit 1; }
}
# An installation has these files in its database. See "Schema files" in docs/architecture.md.
frozen() {
	files=$(git diff --name-only --no-renames --diff-filter=MDT "$(git merge-base "$base" HEAD)" -- '*/schema/*.sql')
	[ -z "$files" ] || { echo "never change a schema file, add the next number:"; echo "$files"; exit 1; }
}
web() (
	cd web
	[ node_modules/.package-lock.json -nt package-lock.json ] || npm ci --ignore-scripts --no-audit --no-fund
	npm run --silent check
	npm run --silent test
	npm run --silent build -- --logLevel warn
)

step formatted
step frozen
step go vet ./...
step go test ./...
if touched '\.(go|sql)$|^go\.(mod|sum)$'; then
	SYSTEM_TESTS=1 step go test -count=1 -run '^TestSmoke$' ./test
fi
if touched '^web/|^core/api/'; then
	step web
fi
step go run ./dev/piececheck -base "$base"
