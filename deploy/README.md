# Install or upgrade one server

Target: a dedicated Ubuntu 24.04 x86-64 server with systemd. The server needs
no repository access, build tools or provider credentials to start. The
installer adds curl with apt if missing.

**There is no public address yet.** Gateway pairs browsers, but it is set up for
`http://127.0.0.1:8788` only, and the included [Caddyfile](Caddyfile) is not in
use. Reach it with `ssh -L 8788:127.0.0.1:8788 SERVER`. The bundle includes the
web build and four Host binaries; enrolling Machines comes with hosts. No
providers run yet.

1. On GitHub, run the **release** workflow on `main` and download its artifact.
   Tags starting with `v` run it too. Or run `./deploy/build.sh` in a clean
   Linux checkout with the [development tools](../README.md#develop); the
   output is in `dist/`. The build never deploys.
2. Copy `projects.run` and `SHA256SUMS` from a trusted build to the server.
   Check the transfer with `sha256sum -c SHA256SUMS`.
3. For a first install or an upgrade, run:

   ```sh
   sudo bash projects.run
   ```

4. Pair the first browser. The key works once, for ten minutes:

   ```sh
   sudo /opt/projects/current/gateway pair
   ```

The installer prints the commit after checking Core's operator socket and that
Gateway answers. Check again on the server:

```sh
sudo curl -fsS --unix-socket /var/lib/projects-core/operator.sock http://localhost/v1/status
curl -fsS -o /dev/null http://127.0.0.1:8788/pair && echo Gateway runs
sudo journalctl -u projects-core -u projects-gateway -n 50
```

## Recovery and backups

An upgrade stops both services briefly. It backs up both private state
directories and the whole previous release, including Host files, before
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
