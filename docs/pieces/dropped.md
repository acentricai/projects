# dropped

Behavior that we do not carry over. Section 8 of [the design](https://github.com/acentricai/projects/blob/007d5cbd4a33064435dc79d336696d883265fc42/docs/architecture.md#8-what-to-drop) gives the reasons, and lists parts of other entries that are dropped too. This is not a piece to build.

## Paths

None.

## Inventory

Dropped: RUN-26, RUN-64, AC-02, AC-28, VM-55 to 56, EV-21, EV-58, HTTP-18 to 21, HTTP-23, HTTP-26, HTTP-28, HTTP-34, HTTP-85.

Nothing to build: UI-47.

## Partial drops

- CLI-67: a Manager may think and reply during provisioning, like any member. Only Bash waits for the Machine. A setup failure makes the wait fail; a retry is explicit. There is no second readiness flag in the project.
- RUN-66 and CLI-48: the old web client never read the owner's extra notice record. Instead, project and member responses use the failure reason already stored with the Machine. A Manager that created a member still gets one notice when its Machine fails.
- CLI-69 and CLI-70: project deletion no longer requires manually removing every member first. There is no browser action for that. Confirming the exact name archives everyone, including the Manager, before Core tries to remove them together. A conflict or a crash between commits leaves the team intact and archived. The owner can retry deletion or reopen an agent by direct message. An unknown outcome by itself cannot prevent removal of a member or project permanently, but an active turn, recovery or export still blocks it. Sandbox commands are lost with the sandbox; running commands on a personal computer still block release.
- HTTP-13: refreshing a Host by hand. Core reconnects by itself, and `probe` stays.
- HTTP-16 and EV-47: reading the power of a Machine, preparing it or retrying its setup by its own ID, and joining a network that is not a project. A project prepares its members' Machines, and `POST …/provision` of the project or member retries a setup. A Machine is in the network of its project and in no other.
- HTTP-25: trying out grants that are not saved, checking a choice, and the three reports of token usage. The app checks a choice when it is saved. Usage is recorded as before, and `tools member usage` shows it.
- HTTP-30: archiving and reopening a member. A Manager does it with `tools member archive` and `unarchive`, and a message to an archived member reopens it.
- HTTP-32, EV-32 and EV-34: calling a resource as the owner, granting it to a member as the owner, and choosing the rights of the Manager. The Manager may use every resource of its project and grant it to members with `tools resource grant` and `revoke`. The owner withdraws a resource by deleting it.
- HTTP-23: any Machine's terminal. The terminal of the Manager's Machine stays (HTTP-73).
