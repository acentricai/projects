# web-pane

Step 3. Terminal and browser pane. The rules in [README](README.md) apply.

## Paths

- `web/src/pane/`

## Inventory

UI-48 to 55.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- Browser journeys.

## Reconnection

The active terminal retries after a temporary outage. It does not automatically
replace an attachment in another window or repeat a new-shell request whose
answer may have been lost. This updates UI-54.

Known limit: the Host replays raw output, not the original terminal dimensions.
After reconnecting at a different width, old lines with cursor movement can
look garbled. Clear the screen to redraw at the current width.
