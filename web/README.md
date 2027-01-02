# Web client

React, built by Vite, served by Gateway. [The architecture](../docs/architecture.md) explains how it reaches Core.

| Command, in `web/` | What it does |
|---|---|
| `npm run check`, `npm test` | Types and unit tests, part of `make check` |
| `npm run journeys` | Browser tests against a fake Gateway and Core. They need Chrome, or its path in `CHROME_BIN`. `SCREENSHOTS=/tmp/shots` saves pictures. They run after every merge. |
| `npm run system` | The first hour of a new user with the real Core, Gateway and Host, on Linux. Only provider sign-in, models, GitHub and Boat are stand-ins (`core-dev -stand-ins`). It needs Go and Chrome, takes about 20 seconds, and also runs after every merge. |
| `npm run fake` and `npx vite` | The client without the Go programs. Open the pairing link that the first command prints. |

## Where code goes

| Directory | What is in it |
|---|---|
| `src/chat/` | The Manager, the crew and topics in the sidebar, the Crew page, conversations, composer, model picker |
| `src/start/` | Setup and "Create project". `useCreation.ts` explains how the first project is created only once. |
| `src/account/` | Account settings, devices, the sign-in screens and the form for the Boat key |
| `src/project/` | The four pages of project settings |
| `src/pane/` | Terminal and browser beside the Manager |
| `src/app/` | Pairing or product, the frame, the menus, addresses, the current project |
| `src/pair/` | The pairing screen |
| `src/api/` | Calls, the change stream, the session |
| `src/data/` | Queries that several areas show: projects and the owner |
| `src/ui/` | Components and styles that several areas use |

**`chat`, `start`, `account`, `project` and `pane` are areas with one door each, their `index.tsx`.** The frame renders what it exports. Everything else in the directory is private.

- An area imports only `api/`, `data/`, `ui/`, `app/route.ts` and `app/selection.ts`. `start/` may also use `account/` (sign-in), `project/` (access to models) and `chat/` (model picker), because creating a project shows the same controls. `src/areas.test.ts` checks this.
- Styles that only one area uses go into its own directory, with class names that say so.
- Browser tests of an area are `*.journey.ts` files in its directory. They add what they need from Core with `fake.routes`, in a file of its own beside `journeys/fake.ts`. `journeys/chat.ts` has members and models. `withAccounts` in `journeys/accounts.ts` adds accounts with their models, GitHub, Boat, own computers and the creation of projects. The devices and pairing keys of Gateway are in `journeys/fake.ts`. All areas can use them.
- A `*.system.ts` file tests what a fake cannot show. `startReal` in `journeys/real.ts` starts the real programs with a script for the models. Prefer a journey, because it is faster.

## Showing data

```tsx
const members = (project: string): Query<Member[]> => ({
  key: "members/" + project,
  load: (signal) => call("GET /v1/projects/{project}/members", { params: { project }, signal }),
  changedBy: ({ kind }) => kind === "member",
});

const { value, error } = useLive(members(project.id));
```

`useLive` reads it, shares it with everyone who uses the same key, and reads again when a change arrives. **No screen needs its own polling, and no screen may rely on one event arriving.** Everything on screen is also read again on every new connection, on focus, when the page becomes visible, and every minute. `useLiveAll` does the same for a list of queries, such as one per account. A query that many changes hit, such as the list of members, can set `coalesce` to read at most once in that many milliseconds. After a failure the old value stays, `error` is set, and the next try follows after 3 seconds.

After saving a change, call `live.edit(query, …)` from `useLiveStore()` to show the result at once. A read that began earlier cannot undo it. For objects with a `revision`, `useEdits` in `data/use-edits.ts` does that: it sends one edit after the other and shows the current object after a conflict.

## Calls that change something

- `call("DELETE /v1/github/{account}", { params: { account }, query: { next } })` fills in the path and the query. Names in `query` are not checked against the route.
- `call` fails with a `CallError`. `explain(error, { conflict: "This name is taken." })` gives the text to show, in the screen's own words where that helps. After a conflict about a `revision`, `error.current` is the object as it is now.
- The limit is 30 seconds. Give a longer `timeout` where Core itself may take longer: 65 s for creating a project and for saving or refreshing a resource, 90 s for shells, ports and previews, 180 s for uploads.
- Routes with a request key need the same key again when the person repeats the same thing.
- Nobody has to handle `signed_out`. The app shows the pairing screen.
