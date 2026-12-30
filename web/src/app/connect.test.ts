import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { request } from "../api/client.ts";
import type { Query } from "../api/live.ts";
import { deviceKind, session, type Device } from "../api/session.ts";
import type { Source } from "../api/stream.ts";
import { connectLive } from "./connect.ts";

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
});

type FakeSource = Source & {
  closed: boolean;
  start(number: number): void;
  message(data: string, lastEventId?: string): void;
  fail(): void;
};

function makeSource(): FakeSource {
  const listeners = new Map<string, ((event: MessageEvent) => void)[]>();
  const source: FakeSource = {
    onmessage: null,
    onerror: null,
    closed: false,
    addEventListener(type, fn) {
      listeners.set(type, [...(listeners.get(type) ?? []), fn]);
    },
    close() {
      source.closed = true;
    },
    start(number) {
      const event = { data: JSON.stringify({ number }), lastEventId: String(number) } as MessageEvent;
      for (const fn of listeners.get("start") ?? []) fn(event);
    },
    message(data, lastEventId = "") {
      source.onmessage?.({ data, lastEventId } as MessageEvent);
    },
    fail() {
      source.onerror?.(new Event("error"));
    },
  };
  return source;
}

const flush = () => new Promise<void>((resolve) => setTimeout(resolve, 10));

const device: Device = { id: "d-one", name: "Laptop", last_used_at: 1 };

function openStreams() {
  const changeStreams: FakeSource[] = [];
  const deviceStreams: FakeSource[] = [];
  let down = false;
  let exits = 0;
  const conn = connectLive({
    device,
    visible: () => true,
    onDown: (v) => {
      down = v;
    },
    onExit: () => {
      exits++;
    },
    changes: () => {
      const s = makeSource();
      changeStreams.push(s);
      return s;
    },
    devices: () => {
      const s = makeSource();
      deviceStreams.push(s);
      return s;
    },
  });
  return {
    ...conn,
    changeStreams,
    deviceStreams,
    isDown: () => down,
    exits: () => exits,
  };
}

test("reconciles a completed startup read when a change arrived before the stream connected", async () => {
  let reads = 0;
  let head = 10;
  let value = "before";
  globalThis.fetch = async () => {
    reads++;
    return new Response(JSON.stringify(value), { status: 200, headers: { "Projects-Change": String(head) } });
  };

  const s = openStreams();
  const q: Query<string> = {
    key: "projects",
    load: (signal) => request<string>("GET", "/v1/projects", { signal }),
    changedBy: ({ kind }) => kind === "project",
  };
  const stop = s.live.subscribe(q, () => {});
  await flush();
  assert.equal(reads, 1);
  assert.equal(s.live.snapshot(q).value, "before");

  // A change lands in Core before /v1/changes connects.
  head = 11;
  value = "after";
  s.changeStreams[0]!.start(11);
  await flush();

  assert.equal(reads, 2);
  assert.equal(s.live.snapshot(q).value, "after");
  stop();
  s.close();
});

test("reconciles an in-flight startup read whose snapshot predates the stream head", async () => {
  let reads = 0;
  let releaseFirst!: () => void;
  globalThis.fetch = async () => {
    reads++;
    if (reads === 1) {
      await new Promise<void>((resolve) => {
        releaseFirst = resolve;
      });
      return new Response(JSON.stringify("stale"), { status: 200, headers: { "Projects-Change": "10" } });
    }
    return new Response(JSON.stringify("fresh"), { status: 200, headers: { "Projects-Change": "11" } });
  };

  const s = openStreams();
  const q: Query<string> = {
    key: "setup",
    load: (signal) => request<string>("GET", "/v1/setup", { signal }),
    changedBy: ({ kind }) => kind === "project",
  };
  const stop = s.live.subscribe(q, () => {});
  await flush();
  assert.equal(reads, 1);

  // Stream connects at head 11 while the first GET is still in flight.
  s.changeStreams[0]!.start(11);
  releaseFirst();
  await flush();

  assert.equal(reads, 2);
  assert.equal(s.live.snapshot(q).value, "fresh");
  stop();
  s.close();
});

test("skips duplicate reads when startup snapshots already match stream head, and refreshes on reconnect", async () => {
  let reads = 0;
  globalThis.fetch = async () => {
    reads++;
    return new Response(JSON.stringify("v" + reads), { status: 200, headers: { "Projects-Change": "10" } });
  };

  const s = openStreams();
  const q: Query<string> = {
    key: "setup",
    load: (signal) => request<string>("GET", "/v1/setup", { signal }),
    changedBy: ({ kind }) => kind === "project",
  };
  const stop = s.live.subscribe(q, () => {});
  await flush();
  assert.equal(reads, 1);

  // First handshake at the same head: no change occurred in the gap.
  s.changeStreams[0]!.start(10);
  await flush();
  assert.equal(reads, 1);

  // A subsequent handshake (reconnect) must refresh unconditionally.
  s.changeStreams[0]!.start(10);
  await flush();
  assert.equal(reads, 2);
  stop();
  s.close();
});

test("refreshes reads without a Projects-Change header and member queries with unnumbered hints", async () => {
  let unversionedReads = 0;
  let memberReads = 0;
  globalThis.fetch = async (url) => {
    if (String(url) === "/v1/boat") {
      unversionedReads++;
      return new Response(JSON.stringify("b" + unversionedReads), { status: 200 });
    }
    memberReads++;
    return new Response(JSON.stringify("m" + memberReads), { status: 200, headers: { "Projects-Change": "10" } });
  };

  const s = openStreams();
  const boat: Query<string> = {
    key: "boat",
    load: (signal) => request<string>("GET", "/v1/boat", { signal }),
    changedBy: () => false,
  };
  const members: Query<string> = {
    key: "members:pr-1",
    load: (signal) => request<string>("GET", "/v1/projects/pr-1/members", { signal }),
    changedBy: ({ kind, project }) => kind === "member" && (!project || project === "pr-1"),
  };
  const stop1 = s.live.subscribe(boat, () => {});
  const stop2 = s.live.subscribe(members, () => {});
  await flush();
  assert.equal(unversionedReads, 1);
  assert.equal(memberReads, 1);

  s.changeStreams[0]!.start(10);
  await flush();
  assert.equal(unversionedReads, 2);
  assert.equal(memberReads, 2);
  stop1();
  stop2();
  s.close();
});

test("reconciles /api/devices/events on first connect without duplicating session for the same device", async () => {
  let sessionReads = 0;
  let listReads = 0;
  globalThis.fetch = async (url) => {
    if (String(url) === "/api/session") {
      sessionReads++;
      return new Response(JSON.stringify(device), { status: 200 });
    }
    listReads++;
    return new Response(JSON.stringify(["d-one"]), { status: 200 });
  };

  const s = openStreams();
  const devicesList: Query<string[]> = {
    key: "devices",
    load: (signal) => request<string[]>("GET", "/api/devices", { signal }),
    changedBy: ({ kind }) => kind === deviceKind,
  };
  const stop1 = s.live.subscribe(session, () => {});
  const stop2 = s.live.subscribe(devicesList, () => {});
  await flush();
  assert.equal(sessionReads, 0); // Seeded from App's initial read.
  assert.equal(listReads, 1);

  // Same device ID on first message: no duplicate GET /api/session, but devicesList reconciles.
  s.deviceStreams[0]!.message("changed", "d-one");
  await flush();
  assert.equal(sessionReads, 0);
  assert.equal(listReads, 2);
  assert.equal(s.exits(), 0);

  // Subsequent change event refreshes both.
  s.deviceStreams[0]!.message("changed", "d-one");
  await flush();
  assert.equal(sessionReads, 1);
  assert.equal(listReads, 3);
  stop1();
  stop2();
  s.close();
});

test("exits immediately if another tab replaced the browser device before /api/devices/events opened", async () => {
  const s = openStreams();
  s.deviceStreams[0]!.message("changed", "d-other");
  assert.equal(s.exits(), 1);
  s.close();
});

test("falls back to refreshing session when /api/devices/events sends no device id", async () => {
  let sessionReads = 0;
  globalThis.fetch = async () => {
    sessionReads++;
    return new Response(JSON.stringify(device), { status: 200 });
  };

  const s = openStreams();
  const stop = s.live.subscribe(session, () => {});
  await flush();
  assert.equal(sessionReads, 0);

  s.deviceStreams[0]!.message("changed");
  await flush();
  assert.equal(sessionReads, 1);
  stop();
  s.close();
});
