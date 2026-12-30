#!/bin/sh
# Parse the entire installer before changing anything, even when piped to sh.
{
set -eu
umask 077
origin=@origin@
public=@public@
auth='Authorization: Bearer @token@'
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) echo "Use macOS or Linux." >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "Use an AMD64 or ARM64 machine." >&2; exit 1 ;;
esac
root=${HOME:?}/.projects-machine
name=projects
scope=user
if [ "$os" = linux ] && [ "$(id -u)" = 0 ]; then scope=system; fi

action=register
if [ -f "$root/.host-options" ]; then
  if [ "$(sed -n '2p' "$root/.host-options")" != "$public" ]; then
    echo 'This computer is already connected to another Core.' >&2
    exit 1
  fi
  action=update
fi

dir=$(mktemp -d)
pending=no
cleanup() {
  status=$?
  trap - EXIT INT TERM HUP
  if [ "$pending" = yes ]; then
    sh "$dir/install-host.sh" rollback "$root" "$name" "$scope" @transaction@ || echo 'Host rollback failed. Retry installation.' >&2
    status=1
  fi
  rm -rf "$dir"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

# Neither the invitation nor the registration may follow a redirect. curl -f
# alone treats 3xx replies as successes. Ignore the user's curl defaults too.
echo "Downloading Host for $os-$arch…"
status=$(curl -q -fsS -H "$auth" -o "$dir/host.tar.gz" -w '%{http_code}' "$origin/machine/package/@version@/$os-$arch")
if [ "$status" != 200 ]; then echo 'Could not download Host.' >&2; exit 1; fi
tar -xzf "$dir/host.tar.gz" -C "$dir"
if [ "$("$dir/host" version)" != "@version@ $os-$arch" ]; then echo 'Unexpected Host release.' >&2; exit 1; fi
sh "$dir/install-host.sh" "$dir/host" "$root" "$name" "$scope" "$public" reverse-ws @address@ @transaction@ >"$dir/registration"
pending=yes
echo "Connecting to $origin…"
send_registration() {
  curl -q -sS --max-time 65 -H "$auth" -H "Origin: $origin" -H 'Content-Type: application/json' \
    --data-binary "@$dir/registration" -o /dev/null -w '%{http_code}' "$origin/machine/$1"
}
status=$(send_registration "$action")
if [ "$action" = update ] && [ "$status" = 404 ]; then
  # Only an absent enrollment can fall back to first registration. Never
  # retry a lost response: Core might already have consumed the invitation.
  status=$(send_registration register)
fi
if [ "$status" != 204 ]; then
  echo "Could not connect. Check Machines in Account Settings and get a fresh command." >&2
  exit 1
fi
# Core accepted the Host. A lost local commit acknowledgement must not undo it.
pending=no
sh "$dir/install-host.sh" commit "$root" "$name" "$scope" @transaction@
echo "Machine connected."
} </dev/null
