# Install or upgrade one server

Target: a dedicated Ubuntu 24.04 x86-64 server with systemd. The server needs
no repository access, build tools or provider credentials to start. The
installer adds curl with apt if missing.

1. On GitHub, run the **release** workflow on `main` and download its artifact.
   Tags starting with `v` run it too. Or run `./deploy/build.sh` in a clean
   Linux checkout with the [development tools](../README.md#develop); the
   output is in `dist/`. The build never deploys.
2. Copy `projects.run` and `SHA256SUMS` from a trusted build to the server.
   Check the transfer with `sha256sum -c SHA256SUMS`.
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

## Recovery and backups

An upgrade stops Core and Gateway briefly. It backs up both private state
directories and the whole previous release, including Host files (not the Caddy certificate store), before
switching `/opt/projects/current`. A failed startup switches the programs
and systemd units back and checks them again. `/opt/projects/accepted` tracks
the last successful release. After a hard interruption run the installer
again: it recovers an unfinished switch before trying the new release.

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

On a **disposable, clean** Ubuntu server, `sudo bash deploy/test.sh dist/projects.run`
installs the real programs, exercises contention and recovery and leaves them
running. The release workflow does this before publishing the artifact.
