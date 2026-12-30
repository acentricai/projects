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

# Checking the list alone would let someone edit a released schema and
# regenerate its checksum. Allow new files, never edits, renames or removals.
schemas() {
	from=$(git merge-base "$base" HEAD)
	old=$(git diff --no-renames --name-only --diff-filter=MDT "$from" -- \
		'core/internal/*/schema/*.sql' 'gateway/internal/state/schema/*.sql')
	[ -z "$old" ] || {
		echo "Restore the released schema files and add the next numbered file instead:" >&2
		echo "$old" >&2
		exit 1
	}
}
formatted() {
	files=$(gofmt -l core dev gateway host internal test)
	[ -z "$files" ] || { echo "run make fmt for:"; echo "$files"; exit 1; }
}
web() (
	cd web
	[ node_modules/.package-lock.json -nt package-lock.json ] || npm ci --ignore-scripts --no-audit --no-fund
	npm run --silent check
	npm run --silent test
	npm run --silent build -- --logLevel warn
)

step schemas
step formatted
step go vet ./...
step go test ./...
if touched '\.(go|sql)$|^go\.(mod|sum)$'; then
	SYSTEM_TESTS=1 step go test -count=1 -run '^TestSmoke$' ./test
fi
if touched '^web/|^core/api/'; then
	step web
fi
step go run ./dev/piececheck -base "$base"
