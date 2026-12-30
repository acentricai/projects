# dropped

Behavior that we do not carry over. Section 8 of [the architecture](../architecture.md) gives the reasons, and lists parts of other entries that are dropped too. This is not a piece to build.

## Paths

None.

## Inventory

Dropped: RUN-26, RUN-64, AC-02, AC-28, VM-55 to 56, EV-21, EV-58, HTTP-18 to 21, HTTP-26, HTTP-28, HTTP-34, HTTP-85.

Nothing to build: UI-47.

## Partial drops

- CLI-67: a Manager may think and reply during provisioning, like any member. Only Bash waits for the Machine. A setup failure makes the wait fail; a retry is explicit. There is no second readiness flag in the project.
- RUN-66 and CLI-48: the old web client never read the owner's extra notice record. Instead, project and member responses use the failure reason already stored with the Machine. A Manager that created a member still gets one notice when its Machine fails.
- CLI-69 and CLI-70: project deletion no longer requires manually removing every member first. There is no browser action for that. Confirming the exact name archives everyone, including the Manager, before Core tries to remove them together. A conflict or a crash between commits leaves the team intact and archived. The owner can retry deletion or reopen an agent by direct message. An unknown outcome by itself cannot prevent removal of a member or project permanently, but an active turn, recovery or export still blocks it. Sandbox commands are lost with the sandbox; running commands on a personal computer still block release.
