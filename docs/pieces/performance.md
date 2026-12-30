# performance

Measurements and targeted optimizations across Core, Gateway, Host and the web client. Every change proves its gain with before-and-after measurements on the same machine and preserves the single writer, table ownership, the single event stream and crash recovery. The rules in [README](README.md) apply.

## Paths

- `docs/pieces/performance.md`

## Inventory

None.

## Done

- Each pull request carries before-and-after measurements on the same machine, passes `make check`, and passes the race and crash tests of the packages it touches.
- No new dependency, cache or background job without the Manager's agreement.
