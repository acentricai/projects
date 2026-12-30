# previews

Step 3. Hostnames, tickets, cookies, proxy. The rules in [README](README.md) apply.

Block service workers by the header `Service-Worker` and the destination `serviceworker`, with a test. Today's code checks `Service-Member`, a mistake from renaming Worker to Member.

## Paths

- `gateway/internal/previews/`

## Inventory

VM-61 to 65, HTTP-22, HTTP-75 to 79.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- Service workers are blocked; a borrowed Machine's old cookie does not work in another project.
