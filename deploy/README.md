# Install or upgrade one server

Target: a dedicated Ubuntu 24.04 x86-64 server with systemd. The server needs
no repository access, build tools or provider credentials to start. The
installer adds curl with apt if missing.

1. On GitHub, run the **release** workflow on `main` and download its artifact.
   Tags starting with `v` run it too. Or run `./deploy/build.sh` in a clean
   Linux checkout with the [development tools](../README.md#develop); the
   output is in `dist/`. Build on Linux x86-64 with glibc. The build never deploys.
2. Copy `projects.run`, `SHA256SUMS` and the adjacent `providers/` directory
   from a trusted build to the server. Check `sha256sum -c SHA256SUMS`.
   **For upgrades with unchanged runtimes, omit `providers/`.** If a new
   archive is needed, the installer names it before stopping any service. It
   checks each supplied runtime against the digest embedded in `projects.run`.
3. For HTTPS, point a DNS hostname and `*.preview.` under it at the server.
   Allow TCP 443 through without terminating TLS. For a private installation,
   omit the hostname and use `ssh -L 8788:127.0.0.1:8788 SERVER` to reach
   `http://127.0.0.1:8788`.

   ```sh
   sudo bash projects.run projects.example.com
   ```

4. Pair the first browser with the link shown in your terminal. It works once,
   for ten minutes. To get another, or if you installed non-interactively:

   ```sh
   sudo /opt/projects/current/gateway pair
   ```

Run `sudo bash projects.run` for upgrades. Without arguments, the installer
keeps the previous settings. It checks Core's operator socket, the Gateway
pairing page and that Caddy started, not external DNS or certificate issuance.
Check `sudo journalctl -u projects-core -u projects-gateway -u projects-caddy`
for startup issues. Never put a pairing link in logs or scripts.

The bundled Caddy uses TLS-ALPN on TCP 443, not HTTP on port 80. The
[Caddyfile](Caddyfile) sends `/machine/*` and `/webhooks/*` directly to Core
and asks Gateway before issuing a preview certificate. With an existing
HTTPS proxy, pass `--no-tls projects.example.com` instead: set up the same
routes, preserving the public Host header. Keep 8787 and 8788 private.
Core generates personal Machine links only with a configured HTTPS origin.
A loopback-only installation intentionally cannot issue them.

## Connect a Mac

In **Account Settings → Personal machines → Connect machine**, copy the
one-time command. Run it in Terminal as the logged-in user, **without sudo**.
Only do this for a Core you trust: it gets shell and file access as that user.
The installer downloads Host into `~/.projects-host` and starts a LaunchAgent.
Look for `Machine connected.` and an online Machine. To update, run a fresh
command. The Host runs while you are logged in, not as a system service.

macOS may notify you of a new background item. The Host isn't signed with a
Developer ID or notarized. The Terminal installer uses `curl`; a quarantined
download or a managed Mac can behave differently. Don't disable Gatekeeper.

To uninstall, finish running commands and **Disconnect** the unused Machine
in Account Settings. That revokes access but leaves local files and the service.
Stop it in Terminal:

```sh
launchctl bootout "gui/$(id -u)/projects-host-projects"
```

Then remove `~/Library/LaunchAgents/projects-host-projects.plist` and
`~/.projects-host` (including its identity and command logs).

## Without root (development only)

Use a regular login with curl and a working `systemctl --user`, including
namespace support. Enable lingering to run while logged out. **All services
share your account. This is not the security boundary of a system install.**

```sh
bash projects.run --user projects.example.com
```

Forward public TCP 443 unchanged to port 8443 (override with `--tls-port PORT`
before the hostname). `--no-tls` and private installations work here too.
For upgrades use `bash projects.run --user`. Files including backups live in
`~/.local/share/projects` and state in the user systemd state directory. To pair:

```sh
~/.local/share/projects/current/gateway pair -state "$(systemd-path user-state-private)/projects-gateway"
```

## One certificate for all previews (optional)

By default, Caddy requests a certificate only when someone opens a particular
preview. Many new preview addresses may hit the issuer's weekly limits. If
Cloudflare hosts your DNS, the bundled Caddy can instead obtain and renew
one wildcard for `*.preview.<hostname>` using DNS-01. The main hostname
still uses TLS-ALPN. Keep the DNS records and port forwarding from step 3:
use **DNS only** (no proxy) for both records. Preview addresses do not change.

1. Create a Cloudflare API token limited to this zone, with **Zone:DNS:Edit**
   and **Zone:Zone:Read**. This gives write access to the whole zone, not
   just `_acme-challenge.preview.<hostname>`. Treat it as a secret.
2. Before installation or upgrade, put only the token on one line in a regular
   file, not a symlink, with mode `0600`. For a system install use
   `/etc/projects-dns-token` owned by root. For `--user` development use
   `~/.config/projects-dns-token` owned by the installing user. Use a secure
   editor or secret manager, not a command line or environment variable.
3. Run the normal installer. It checks for the file on every install with
   built-in HTTPS. Only Caddy gets a systemd credential. The release, site
   settings and backups contain no token. Check the Caddy journal for DNS or
   issuance failures; the startup check does not wait for public DNS.

To rotate the token, replace the file with the same permissions and restart
`projects-caddy`. To return to per-address certificates, remove the file and
rerun the installer. Restore the file before rolling back to a wildcard
release. Private installations and `--no-tls` ignore the file.

## Provider runtimes

`deploy/providers.sh` reads Node's `.node-version` and the pins in
`core/internal/provider/versions.go`. When changing a pin, also update the
upstream download checksum and, for agy, the artifact suffix. Claude uses
its production npm lockfile. No Node installation or npm access is needed on
the server.

The installer unpacks each runtime once in `runtimes/` beside `releases/`.
Releases link to the matching content by digest. Backups preserve those links,
not the runtime contents or Caddy certificate store. Keep the matching build
artifacts including `providers/` for disaster recovery.

## Recovery and backups

An upgrade stops Core and Gateway briefly. It backs up both private state
directories and the previous release, including Host files, before
switching `/opt/projects/current`. A failed startup switches the programs
and systemd units back and checks them again. `/opt/projects/accepted` tracks
the last successful release. After a hard interruption run the installer
again: it recovers an unfinished switch before trying the new release.

Gateway also serves the script files of earlier releases in
`/opt/projects/releases`, because tabs that were open during an upgrade still
ask for them. Once a release is deleted, such a tab offers a reload instead.

Rollback **does not rewind state**: that could repeat a command or a paid
operation. Keep schema changes compatible with the previous release. Never
edit a schema file already applied to a server you want to keep.

```sh
sudo bash /opt/projects/current/manage.sh backup
```

This also stops both services while copying. Keep the root-only archives in
`/var/backups/projects` as private as credentials. Copy them off the machine
securely. Monitor space: backups and `/opt/projects/releases` are not pruned.

For disaster recovery only, on an isolated fresh server:

1. Install the matching `projects.run` to create the service users.
2. Stop `projects-gateway` and `projects-core` and move their newly created
   `/var/lib/projects-{core,gateway}` directories aside.
3. Restore from a trusted archive with
   `sudo tar -C / -xzf BACKUP.tar.gz var/lib/projects-core var/lib/projects-gateway`.
4. Check owner names and permissions, then start the services. Reconcile any
   external effects since the backup before reconnecting. Never run two copies
   of the same state.

## Testing

The release workflow also tests a real LaunchAgent on an Apple Silicon runner.
Select **Test the macOS Host without building the Linux release** when running
it manually to test just the Mac. It uses a temporary home and a local Core
with a scripted provider; no account or external server is required.

On a **disposable, clean** Ubuntu server, `sudo bash deploy/test.sh dist/projects.run`
installs the real programs, exercises contention and recovery and leaves them
running. The release workflow does this before publishing the artifact.

With built-in HTTPS, opening a preview for the first time can take up to
three minutes. Gateway waits for a verified TLS handshake on Caddy's local
port before the browser visits the new address. Listing ports never requests
certificates. For a timeout, check the `projects-caddy` journal for ACME
errors such as rate limits: the TLS handshake does not report those details.
`--no-tls` skips this check, including behind an external HTTPS proxy.
