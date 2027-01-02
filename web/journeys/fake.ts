// Gateway and Core as the browser sees them, kept in memory. Journeys control it
// from the same process. `npm run fake` starts it for work on screens: use it with
// `npx vite`, and pair with the key that it prints.
import { randomBytes, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { extname, join } from "node:path";
import type { ErrorCode, ObjectKind, Setup } from "../src/api/generated.ts";
import type { Device } from "../src/api/session.ts";
import type { Owner } from "../src/data/owner.ts";
import type { Project } from "../src/data/projects.ts";
import { parseRoute, pathOf } from "../src/app/route.ts";
import { fakeChat } from "./chat.ts";

const dist = join(import.meta.dirname, "../dist");
const cookie = "projects-dev";
const types: Record<string, string> = {
  ".css": "text/css",
  ".html": "text/html",
  ".js": "text/javascript",
  ".svg": "image/svg+xml",
  ".woff2": "font/woff2",
};
// What Gateway sends. See pagePolicy there.
const policy = (previews: string) =>
  `default-src 'self'; style-src 'self' 'unsafe-inline'; connect-src ${`'self' ${previews}`.trim()}; frame-src https:; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'`;

type Answer = { status: number; body?: unknown; headers?: Record<string, string> };
export type Call = { params: Record<string, string>; query: URLSearchParams; body: unknown; key?: string };
type Handler = (call: Call) => unknown;

const base32 = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
const failed = (status: number, code: string, message?: string): Answer => ({ status, body: { code, message } });
const statuses: Partial<Record<ErrorCode, number>> = { invalid: 400, denied: 403, not_found: 404, conflict: 409, unavailable: 503 };

/** What a handler throws to answer with an error of Core. */
export class Failure extends Error {
  readonly code: ErrorCode;
  readonly current?: unknown;
  constructor(code: ErrorCode, current?: unknown) {
    super("the fake says " + code);
    this.code = code;
    this.current = current;
  }
}

/** What a handler throws to lose the reply. What it did before stays. */
export class LostReply extends Error {}

export const fakeProject = (id: string, name: string, look = 0): Project => ({
  id,
  name,
  timezone: "Europe/Berlin",
  avatar: { gradient: look },
  manager: id.replace("pr-", "mb-manager"),
  manager_place: "pl-default",
  places: ["pl-default"],
  member_count: 0,
  revision: 1,
});

/** An answer that is not JSON, such as a file. */
export class Raw {
  readonly answer: Answer;
  constructor(body: string, headers: Record<string, string>) {
    this.answer = { status: 200, body, headers };
  }
}

export async function startFake(port = 0) {
  const keys = new Set<string>();
  const devices = new Map<string, Device & { token: string }>();
  /** The unused key that a device made last. */
  const invitations = new Map<string, { id: string; key: string; expires_at: number }>();
  const numbers = new Map<string, { kind: ObjectKind; id: string; number: number }>();
  const changeStreams = new Set<ServerResponse>();
  const deviceStreams = new Map<ServerResponse, string>();
  const refused: string[] = [];
  let head = 0;
  let origin = "";

  const fake = {
    origin: "",
    projects: [] as Project[],
    owner: { name: "Test User", avatar: { gradient: 2 }, revision: 1 } as Owner,
    /** A finished installation, whose first project may be gone by now. */
    setup: { accounts: true, boat: true, github: true, owner: true, first_project: "pr-first" } as Setup,
    /** What a test needs: "GET /v1/things/{thing}" and what it answers. Raw goes out as it is. */
    routes: new Map<string, Handler>(),
    /** Matches the origins of previews, such as "https://*.preview.example.test". Empty if Gateway has none. */
    previews: "",
    /** Nothing answers, as when Gateway is down. */
    offline: false,
    /** Events are lost on their way to the browser. */
    silent: false,
    /** Requests that a browser should not have made. */
    refused,

    issueKey() {
      const key = "pk_" + Array.from(randomBytes(32), (b) => base32[b % 32]).join("");
      keys.add(key);
      return key;
    },
    devices: () => [...devices.values()],
    removeDevice(name: string) {
      for (const [id, device] of devices) if (device.name === name) devices.delete(id);
      deviceEvent();
    },
    /** The unused keys stop working, as after ten minutes. */
    expireKeys() {
      invitations.clear();
      deviceEvent();
    },
    /** An object changed. Change it in the fake first. */
    changed(kind: ObjectKind, id: string) {
      const change = { kind, id, number: ++head };
      numbers.set(kind + id, change);
      if (!fake.silent) for (const stream of changeStreams) send(stream, change.number, change);
    },
    /** Ends every open connection. */
    cut: () => server.closeAllConnections(),
    async stop() {
      server.closeAllConnections();
      await new Promise((done) => server.close(done));
    },
  };

  function send(stream: ServerResponse, number: number, data: unknown, event = "") {
    stream.write(`${event && `event: ${event}\n`}id: ${number}\ndata: ${JSON.stringify(data)}\n\n`);
  }

  function deviceEvent() {
    if (fake.silent) return;
    for (const [stream, id] of deviceStreams) {
      stream.write(`data: ${devices.has(id) ? "changed" : "signed_out"}\n\n`);
      if (!devices.has(id)) stream.end();
    }
  }

  function openStream(response: ServerResponse) {
    response.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-store" });
    return response;
  }

  function remove(id: string): Answer {
    devices.delete(id);
    deviceEvent();
    return { status: 204 };
  }

  function pair(body: unknown, current?: Device): Answer {
    if (current) return failed(409, "already_paired");
    const { key, name } = body as { key: string; name: string };
    if (!keys.delete(key)) return failed(400, "invalid_key");
    for (const [id, invitation] of invitations) if (invitation.key === key) invitations.delete(id);
    const device = { id: "d-" + randomUUID(), name, last_used_at: Date.now(), token: randomUUID() };
    devices.set(device.id, device);
    deviceEvent();
    return { ...visible(device), status: 201 };
  }

  function visible({ token, ...device }: Device & { token: string }): Answer {
    return { status: 200, body: device, headers: { "Set-Cookie": `${cookie}=${token}; Path=/; HttpOnly; SameSite=Strict` } };
  }

  async function answer(request: IncomingMessage, response: ServerResponse): Promise<Answer | undefined> {
    const url = new URL(request.url!, origin);
    const { pathname } = url;
    const route = request.method + " " + pathname;
    if (request.method !== "GET" && request.headers.origin !== origin) refused.push(route + " from " + request.headers.origin);
    if (!/^\/(api|v1)\//.test(pathname)) return file(pathname, response);

    const token = new RegExp(cookie + "=([^;]+)").exec(request.headers.cookie ?? "")?.[1];
    const device = [...devices.values()].find((d) => d.token === token);
    const body = await read(request);
    if (route === "POST /api/pair") return pair(body, device);
    if (!device) return failed(401, "signed_out");

    switch (route) {
      case "GET /api/session":
        return visible(device);
      case "DELETE /api/session":
        return remove(device.id);
      case "GET /api/devices": {
        const { id: pending, expires_at: pending_expires_at } = invitations.get(device.id) ?? {};
        const list = [...devices.values()].map((d) => visible(d).body).reverse();
        return { status: 200, body: { devices: list, current: device.id, pending, pending_expires_at } };
      }
      case "POST /api/pairing-keys": {
        const invitation = { id: "k-" + randomUUID(), key: fake.issueKey(), expires_at: Date.now() + 600_000 };
        invitations.set(device.id, invitation);
        deviceEvent();
        return { status: 201, body: { ...invitation, link: origin + "/pair#" + invitation.key } };
      }
      case "GET /api/devices/events":
        openStream(response).write("data: changed\n\n");
        deviceStreams.set(response, device.id);
        response.on("close", () => deviceStreams.delete(response));
        return;
      case "GET /v1/changes": {
        const after = Number(url.searchParams.get("after") ?? head);
        send(openStream(response), after, { number: after }, "start");
        for (const change of [...numbers.values()].sort((a, b) => a.number - b.number))
          if (change.number > after) send(response, change.number, change);
        changeStreams.add(response);
        response.on("close", () => changeStreams.delete(response));
        return;
      }
      case "GET /v1/projects":
        return { status: 200, body: fake.projects };
      case "GET /v1/owner":
        return { status: 200, body: fake.owner };
      case "GET /v1/setup":
        return { status: 200, body: fake.setup };
    }
    const [, removed] = /^DELETE \/api\/devices\/([^/]+)$/.exec(route) ?? [];
    if (removed) return remove(removed);
    if (route === "DELETE /api/pairing-keys/" + invitations.get(device.id)?.id) {
      invitations.delete(device.id);
      deviceEvent();
      return { status: 204 };
    }
    for (const [pattern, handler] of fake.routes) {
      const match = new RegExp("^" + pattern.replace(/\{(\w+)\}/g, "(?<$1>[^/]+)") + "$").exec(route);
      if (!match) continue;
      const params = Object.fromEntries(Object.entries(match.groups ?? {}).map(([name, value]) => [name, decodeURIComponent(value)]));
      try {
        const result = await handler({ params, query: url.searchParams, body, key: request.headers["idempotency-key"] as string });
        return result instanceof Raw ? result.answer : { status: result === undefined ? 204 : 200, body: result };
      } catch (error) {
        if (error instanceof LostReply) return void request.socket.destroy();
        if (!(error instanceof Failure)) throw error;
        const { code, message, current } = error;
        return { status: statuses[code] ?? 500, body: { code, message, current } };
      }
    }
    return failed(404, "not_found", "no such route");
  }

  async function file(path: string, response: ServerResponse): Promise<Answer | undefined> {
    const page = path === "/" || path === "/pair" || pathOf(parseRoute(path)) === path;
    if (!page && !/^\/(assets\/[\w.-]+|favicon\.svg)$/.test(path)) return { status: 404 };
    const name = page ? "/index.html" : path;
    const data = await readFile(join(dist, name)).catch(() => undefined);
    if (!data) return { status: 404 };
    response.writeHead(200, { "Content-Type": types[extname(name)] ?? "", "Content-Security-Policy": policy(fake.previews) }).end(data);
    return;
  }

  const server = createServer(async (request, response) => {
    if (fake.offline) return void request.socket.destroy();
    const result = await answer(request, response);
    if (!result) return;
    response.writeHead(result.status, { "Content-Type": "application/json", ...result.headers });
    response.end(result.headers?.["Content-Type"] ? result.body : result.body === undefined ? undefined : JSON.stringify(result.body));
  });
  await new Promise<void>((done) => server.listen(port, "127.0.0.1", done));
  origin = fake.origin = "http://127.0.0.1:" + (server.address() as AddressInfo).port;
  return fake;
}

async function read(request: IncomingMessage): Promise<unknown> {
  const parts: Buffer[] = [];
  for await (const part of request) parts.push(part as Buffer);
  const text = Buffer.concat(parts).toString();
  return text && request.headers["content-type"] === "application/json" ? JSON.parse(text) : text;
}

export type Fake = Awaited<ReturnType<typeof startFake>>;

if (import.meta.main) {
  const fake = await startFake(8788);
  (await import("./accounts.ts")).withAccounts(fake);
  fake.projects = [
    fakeProject("pr-one", "Default"),
    fakeProject("pr-two", "Second", 1),
  ];
  fakeChat(fake);
  console.log("Open http://127.0.0.1:5191/pair#" + fake.issueKey());
}
