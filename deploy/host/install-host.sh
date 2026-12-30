#!/bin/sh
# Trusted provisioner only. An optional transaction ID keeps the old
# installation until Core verifies the new session and calls commit.
# Finalization may be streamed to sh -s. Parse the entire script before
# making changes; the service manager must never read from that stream.
{
set -eu
umask 077
case "$#" in
    7|8) action=install; src=$1 root=$2 name=$3 scope=$4 key=$5 mode=$6 address=$7 token=${8-}
         case "$mode" in
             websocket) case "${address##*:}" in *[1-9]*) ;; *) echo 'a service requires a stable port' >&2; exit 2;; esac ;;
             reverse-ws) ;;
             *) echo 'expected websocket or reverse-ws' >&2; exit 2 ;;
         esac ;;
    5) action=$1 root=$2 name=$3 scope=$4 token=$5
       case "$action" in commit|rollback) ;; *) exit 2;; esac ;;
    *) echo 'usage: install-host.sh BINARY ROOT NAME user|system CORE_PUBLIC_KEY MODE ADDRESS [TRANSACTION]' >&2; exit 2 ;;
esac
if [ "$#" != 7 ]; then
    case "$token" in ''|*[!a-zA-Z0-9_-]*) echo 'invalid transaction' >&2; exit 2;; esac
fi
case "$root" in /*) ;; *) echo 'expected absolute install root' >&2; exit 2;; esac
case "$root" in /|*/|*//*|*/./*|*/.|*[!a-zA-Z0-9_./-]*|*/../*|*/..) echo 'invalid install root' >&2; exit 2;; esac
case "$name" in ''|*[!a-zA-Z0-9_-]*) echo 'invalid instance name' >&2; exit 2;; esac
unit=projects-host-$name
os=$(uname -s)
case "$os/$scope" in
    Linux/system) target=multi-user.target; file=/etc/systemd/system/$unit.service ;;
    Linux/user) target=default.target; file="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/$unit.service" ;;
    Darwin/user) domain=gui/$(id -u); file="$HOME/Library/LaunchAgents/$unit.plist" ;;
    *) echo 'expected Linux user/system or Darwin user service' >&2; exit 2;;
esac
as_service_owner() {
    if [ "$scope" = system ] && [ "$(id -u)" != 0 ]; then sudo -n "$@"; else "$@"; fi
}
ctl() {
    if [ "$scope" = user ]; then systemctl --user "$@"; else as_service_owner systemctl "$@"; fi
}
active() {
    if [ "$os" = Linux ]; then ctl is-active --quiet "$unit.service"
    else launchctl print "$domain/$unit" >/dev/null 2>&1; fi
}
stop() {
    if [ "$os" = Linux ]; then ctl stop "$unit.service" || ! active
    else launchctl bootout "$domain/$unit" || ! active; fi
}
start() {
    if [ "$os" = Linux ]; then
        ctl daemon-reload
        ctl reset-failed "$unit.service" 2>/dev/null || true
        ctl enable --now "$unit.service"
    else launchctl bootstrap "$domain" "$file"; fi
}
binary=$root/libexec/host
state=$root/state
pending=$root/.host-update
lock=$root/.install-lock
# A transfer or preflight failure may precede creation of the install root.
if [ "$action" != install ] && [ ! -d "$pending" ]; then exit 0; fi
if [ -L "$file" ] || { [ -e "$file" ] && ! grep -Fq "ExecStart=$binary run " "$file" && ! grep -Fq "<string>$binary</string>" "$file"; }; then
    echo 'service name is already in use with another install root' >&2
    exit 1
fi
mkdir -p "$root"
if [ ! -O "$root" ] || [ -L "$root" ]; then echo 'install root must belong to the service user' >&2; exit 1; fi
for d in bin libexec state .host-update .install-lock libexec/host state/host.json .host-options .host-registration; do
    if [ -L "$root/$d" ]; then echo 'unexpected install symlink' >&2; exit 1; fi
done
mkdir -p "$root/bin" "$root/libexec"
if ! mkdir "$lock" 2>/dev/null; then
    pid=$(cat "$lock/pid" 2>/dev/null || true)
    case "$pid" in ''|*[!0-9]*) echo 'installation locked' >&2; exit 1;; esac
    if kill -0 "$pid" 2>/dev/null; then echo 'installation in progress' >&2; exit 1; fi
    rm "$lock/pid" && rmdir "$lock" && mkdir "$lock" || exit 1
fi
echo "$$" >"$lock/pid"
stage=
undo=no
cleanup() {
    status=$?
    trap - EXIT INT TERM HUP
    if [ "$undo" = yes ]; then
        # Keep the journal if even the previous service cannot be restored.
        set +e
        (set -e; rollback) >&2
        restored=$?
        if [ "$restored" -ne 0 ]; then echo 'previous service could not be restored' >&2; status=1; fi
        set -e
    fi
    if [ -n "$stage" ]; then rm -rf "$stage"; fi
    rm -f "$lock/pid"
    rmdir "$lock"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP
stage=$(mktemp -d "$root/.install.XXXXXXXX")

# Check before stopping even an interrupted service. The Host also checks
# the actual grant during init; this preflight avoids disrupting another Core.
if [ "$action" = install ]; then
    for options in "$root/.host-options" "$pending/options"; do
        if [ -f "$options" ] && [ "$(sed -n '2p' "$options")" != "$key" ]; then
            echo 'This computer is already connected to another Core.' >&2
            exit 1
        fi
    done
fi

# Leave identities, trust records, command directories and supervisors intact.
restore() {
    if [ -f "$pending/$1" ]; then
        cp -p "$pending/$1" "$stage/restore"
        mv -f "$stage/restore" "$2"
    else rm -f "$2"; fi
}
finish() {
    mv "$pending" "$stage/finished"
    undo=no
    rm -rf "$stage/finished"
}
rollback() {
    if [ -f "$file" ]; then stop; fi
    restore binary "$binary"
    restore config "$state/host.json"
    restore options "$root/.host-options"
    restore registration "$root/.host-registration"
    for link in tools show; do
        if [ -f "$pending/$link" ]; then ln -sf ../libexec/host "$root/bin/$link"
        else rm -f "$root/bin/$link"; fi
    done
    if [ -f "$pending/service" ]; then
        as_service_owner install -m 644 "$pending/service" "$file"
        start
    elif [ -f "$file" ]; then
        if [ "$os" = Linux ]; then ctl disable "$unit.service"; fi
        as_service_owner rm -f "$file"
        if [ "$os" = Linux ]; then ctl daemon-reload; fi
    fi
    finish
}
if [ -d "$pending" ]; then
    test "$(cat "$pending/owner")" = "$name $scope" || exit 1
    case "$action" in
        install) rollback >&2 ;; # recover an interrupted installation before retry
        commit|rollback)
            test "$(cat "$pending/token")" = "$token" || exit 1
            if [ "$action" = commit ]; then finish; else rollback >&2; fi
            exit 0 ;;
    esac
fi
# Repeated finalization and no-op updates have no journal.
if [ "$action" != install ]; then exit 0; fi
if [ -f "$root/.host-options" ]; then
    test "$(head -1 "$root/.host-options")" = "$name $scope" || { echo 'installation owner changed' >&2; exit 1; }
fi
install -m 700 "$src" "$stage/binary"
printf '%s\n' "$name $scope" "$key" "$mode" "$address" >"$stage/options"
if [ "$os" = Linux ]; then
    owner=
    if [ "$scope" = system ]; then owner="User=$(id -un)"; fi
    cat >"$stage/service" <<UNIT
[Unit]
Description=Machine Host ($name)
After=network.target

[Service]
Type=simple
$owner
ExecStart=$binary run -state $state
Restart=always
RestartSec=2
KillMode=process
UMask=0077

[Install]
WantedBy=$target
UNIT
else
    cat >"$stage/service" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>$unit</string>
<key>ProgramArguments</key><array><string>$binary</string><string>run</string><string>-state</string><string>$state</string></array>
<key>KeepAlive</key><true/>
<key>AbandonProcessGroup</key><true/>
<key>StandardErrorPath</key><string>$root/service.log</string>
</dict></plist>
PLIST
    plutil -lint "$stage/service" >&2
fi

# A user service needs linger to run after logout and start at boot. Never
# prompt or fail the install if the user needs an administrator to enable it.
ensure_linger() {
    if [ "$os/$scope" = Linux/user ] &&
       [ "$(loginctl --no-ask-password show-user "$(id -u)" --property=Linger --value 2>/dev/null)" != yes ] &&
       ! loginctl --no-ask-password enable-linger >/dev/null 2>&1; then
        echo 'To keep Host running after logout and start it at boot, run:' >&2
        echo 'sudo loginctl enable-linger "$(id -un)"' >&2
    fi
}

# The legacy seven-argument installer explicitly requests a reinstall.
if [ "$#" != 7 ] && [ -s "$root/.host-registration" ] &&
   cmp -s "$stage/options" "$root/.host-options" && cmp -s "$stage/service" "$file" &&
   cmp -s "$stage/binary" "$binary" && [ "$(readlink "$root/bin/tools")" = ../libexec/host ] &&
   [ "$(readlink "$root/bin/show")" = ../libexec/host ] && active; then
    ensure_linger
    cat "$root/.host-registration"
    exit 0
fi
mkdir "$stage/backup"
echo "$name $scope" >"$stage/backup/owner"
printf '%s\n' "$token" >"$stage/backup/token"
save() {
    if [ -f "$1" ]; then cp -p "$1" "$stage/backup/$2"; fi
}
save "$binary" binary
save "$state/host.json" config
save "$file" service
save "$root/.host-options" options
save "$root/.host-registration" registration
for link in tools show; do
    if [ -L "$root/bin/$link" ]; then
        test "$(readlink "$root/bin/$link")" = ../libexec/host || exit 1
        touch "$stage/backup/$link"
    elif [ -e "$root/bin/$link" ]; then echo "occupied path for $link" >&2; exit 1; fi
done
mv "$stage/backup" "$pending"
undo=yes
if [ -f "$file" ]; then stop >&2; fi
"$stage/binary" init -state "$state" -core-key "$key" -mode "$mode" -address "$address" >"$stage/registration"
test -s "$stage/registration"
mv -f "$stage/binary" "$binary"
ln -sf ../libexec/host "$root/bin/tools"
ln -sf ../libexec/host "$root/bin/show"
as_service_owner mkdir -p "$(dirname "$file")"
as_service_owner install -m 644 "$stage/service" "$file"
mv -f "$stage/options" "$root/.host-options"
mv -f "$stage/registration" "$root/.host-registration"
start >&2
ensure_linger
if [ "$#" = 7 ]; then finish; fi
cat "$root/.host-registration"
undo=no
} </dev/null
