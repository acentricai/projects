# deploy

Step 3. Release build, installers, Caddy, systemd, backup. The rules in [README](README.md) apply.

## Paths

- `deploy/`
- `.github/workflows/release.yml`

## Inventory

None. The inventory covers installation under `hosts`.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A clean server installs with one command; a failed upgrade returns to the previous version.
