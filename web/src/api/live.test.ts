import assert from "node:assert/strict";
import { afterEach, beforeEach, mock, test } from "node:test";
import { CallError } from "./client.ts";
import { Live, type Query } from "./live.ts";
import { followChanges, type Source } from "./stream.ts";

beforeEach(() => mock.timers.enable({ apis: ["setTimeout", "setInterval"] }));
afterEach(() => mock.timers.reset());

/** Lets promises that are ready run. */
const settle = async () => {
  for (let i = 0; i < 20; i++) await Promise.resolve();
};
const pass = async (ms: number) => {
  mock.timers.tick(ms);
  await settle();
};

/** Core as the client sees it: objects, one number per object, and streams. */
class FakeCore {
  objects = new Map<string, string>();
  numbers = new Map<string, number>();
  head = 0;
  /** Which event to lose, counted from 0. */
  lose = -1;
  sent = 0;
  streams = new Set<{ source: Source; listeners: Map<string, (event: MessageEvent) => void> }>();

  set(id: string, value: string | undefined) {
    if (value === undefined) this.objects.delete(id);
    else this.objects.set(id, value);
    this.numbers.set(id, ++this.head);
    for (const stream of this.streams) this.#send(stream.source, id);
  }

  #send(source: Source, id: string) {
    if (this.sent++ === this.lose) return;
    source.onmessage?.({ data: JSON.stringify({ kind: "project", id, number: this.numbers.get(id) }) } as MessageEvent);
  }

  connect = (url: string): Source => {
    const listeners = new Map<string, (event: MessageEvent) => void>();
    const source: Source = {
      onmessage: null,
      onerror: null,
      addEventListener: (type, listener) => listeners.set(type, listener),
      close: () => this.streams.delete(stream),
    };
    const stream = { source, listeners };
    queueMicrotask(() => {
      const asked = new URL(url, "http://x").searchParams.get("after");
      const after = asked === null ? this.head : Number(asked);
      this.streams.add(stream);
      listeners.get("start")?.({ data: JSON.stringify({ number: after }) } as MessageEvent);
      for (const [id, n] of [...this.numbers].sort((a, b) => a[1] - b[1])) if (n > after) this.#send(source, id);
    });
    return source;
  };

  cut() {
    for (const { source } of [...this.streams]) source.onerror?.({} as Event);
  }

  list: Query<string> = {
    key: "list",
    load: async () => [...this.objects].map(([id, value]) => id + "=" + value).join(),
    changedBy: () => true,
  };
  one = (id: string): Query<string> => ({
    key: "one/" + id,
    load: async () => {
      const value = this.objects.get(id);
      if (value === undefined) throw new CallError("not_found", "gone");
      return value;
    },
    changedBy: (signal) => signal.id === id,
  });
}

function open(core: FakeCore) {
  const live = new Live();
  const stop = followChanges(
    { started: () => live.refreshAll({ certain: true }), change: (c) => live.signal(c), lost: () => {} },
    core.connect,
  );
  return { live, close: () => (stop(), live.close()) };
}

const steps: ((core: FakeCore) => unknown)[] = [
  (core) => core.set("a", "1"),
  (core) => core.set("b", "1"),
  (core) => core.set("a", "2"),
  (core) => core.cut(),
  (core) => core.set("d", "1"), // Sent again after connecting.
  () => pass(3000),
  (core) => core.set("d", undefined),
  (core) => core.set("b", undefined),
  (core) => core.set("c", "1"),
  (core) => core.set("a", "3"),
  (core) => core.set("a", "4"),
];

test("losing any single event still ends in the right screen", async () => {
  let events = 0;
  for (let lose = -1; lose < events; lose++) {
    const core = new FakeCore();
    core.lose = lose;
    const { live, close } = open(core);
    const queries = [core.list, core.one("a"), core.one("b"), core.one("c")];
    for (const query of queries) live.subscribe(query, () => {});
    await settle();
    for (const step of steps) {
      await step(core);
      await settle();
    }
    if (lose < 0) {
      events = core.sent;
      assert.equal(events, 9);
      // Without a loss nothing waits for the minute.
      assert.equal(live.snapshot(core.list).value, "a=4,c=1");
    }
    await pass(60_000);
    assert.equal(live.snapshot(core.list).value, "a=4,c=1", `list without event ${lose}`);
    assert.equal(live.snapshot(core.one("a")).value, "4", `a without event ${lose}`);
    assert.equal(live.snapshot(core.one("b")).value, undefined, `b without event ${lose}`);
    assert.equal(live.snapshot(core.one("b")).error?.code, "not_found");
    assert.equal(live.snapshot(core.one("c")).value, "1", `c without event ${lose}`);
    close();
  }
});

test("a change before the first connection is not missed", async () => {
  const core = new FakeCore();
  core.set("a", "1");
  const { live, close } = open(core);
  live.subscribe(core.list, () => {});
  core.set("a", "2"); // After the first read began, before the stream is there.
  await settle();
  assert.equal(live.snapshot(core.list).value, "a=2");
  close();
});

test("a stream that cannot connect tries again from the last number", async () => {
  const urls: string[] = [];
  const sources: Source[] = [];
  const stop = followChanges({ started: () => {}, change: () => {}, lost: () => {} }, (url) => {
    const source: Source = { onmessage: null, onerror: null, addEventListener: () => {}, close: () => {} };
    urls.push(url);
    sources.push(source);
    return source;
  });
  sources[0]!.onmessage!({ data: `{"number":7,"kind":"project","id":"a"}` } as MessageEvent);
  sources[0]!.onerror!({} as Event);
  await pass(3000);
  sources[1]!.onerror!({} as Event);
  await pass(3000);
  assert.deepEqual(urls, ["/v1/changes", "/v1/changes?after=7", "/v1/changes?after=7"]);
  stop();
  await pass(3000);
  assert.equal(urls.length, 3);
});

/** A query whose reads finish when the test says so. */
function slow() {
  const reads: { resolve: (value: string) => void; reject: (error: unknown) => void }[] = [];
  const query: Query<string> = {
    key: "slow",
    load: () => new Promise((resolve, reject) => reads.push({ resolve, reject })),
    changedBy: () => true,
  };
  return { reads, query };
}

test("reads once more if something changes during a read", async () => {
  const live = new Live();
  const { reads, query } = slow();
  live.subscribe(query, () => {});
  live.signal({ kind: "project", id: "a" });
  live.signal({ kind: "project", id: "a" });
  assert.equal(reads.length, 1);
  reads[0]!.resolve("old");
  await settle();
  assert.equal(reads.length, 2);
  reads[1]!.resolve("new");
  await settle();
  assert.equal(live.snapshot(query).value, "new");
  assert.equal(reads.length, 2);
  live.close();
});

test("a read that began before an edit does not undo it", async () => {
  const live = new Live();
  const { reads, query } = slow();
  live.subscribe(query, () => {});
  live.edit(query, () => "edited");
  reads[0]!.resolve("old");
  await settle();
  assert.equal(live.snapshot(query).value, "edited");
  reads[1]!.resolve("saved");
  await settle();
  assert.equal(live.snapshot(query).value, "saved");
  live.close();
});

test("keeps the old value after a failure and tries again", async () => {
  const live = new Live();
  const { reads, query } = slow();
  live.subscribe(query, () => {});
  reads[0]!.resolve("first");
  await settle();
  live.refresh(query);
  reads[1]!.reject(new CallError("unreachable", "x"));
  await settle();
  assert.equal(live.snapshot(query).value, "first");
  assert.equal(live.snapshot(query).error?.code, "unreachable");
  await pass(3000);
  reads[2]!.resolve("second");
  await settle();
  assert.deepEqual(live.snapshot(query), { value: "second" });
  live.close();
});

test("does not read what nobody sees", async () => {
  let visible = false;
  const live = new Live(() => visible);
  const { reads, query } = slow();
  const leave = live.subscribe(query, () => {});
  live.refreshAll();
  assert.equal(reads.length, 0);
  visible = true;
  live.refreshAll();
  assert.equal(reads.length, 1);
  reads[0]!.resolve("x");
  await settle();
  leave();
  live.signal({ kind: "project", id: "a" });
  await pass(60_000);
  assert.equal(reads.length, 1);
  live.subscribe(query, () => {}); // What changed meanwhile is read on return.
  assert.equal(reads.length, 2);
  live.close();
});

test("coalesces bursts of signals, but reads immediately on subscribe, edit and refresh", async () => {
  const live = new Live();
  const { reads, query } = slow();
  const batched: Query<string> = {
    ...query,
    changedBy: ({ kind, project }) => kind === "member" && (!project || project === "pr-1"),
    coalesce: 200,
  };

  // Initial subscribe reads immediately.
  const leave = live.subscribe(batched, () => {});
  assert.equal(reads.length, 1);
  reads[0]!.resolve("v1");
  await settle();

  // Signals for another project are ignored.
  live.signal({ kind: "member", id: "mb-2", project: "pr-2" });
  await pass(500);
  assert.equal(reads.length, 1);

  // A burst for this project (or without a project) becomes one read after the coalesce window.
  live.signal({ kind: "member", id: "mb-1", project: "pr-1" });
  await pass(100);
  live.signal({ kind: "member", id: "mb-3", project: "pr-1" });
  live.signal({ kind: "member", id: "mb-4" });
  assert.equal(reads.length, 1);
  await pass(100);
  assert.equal(reads.length, 2);

  // Signals arriving during an in-flight read coalesce before starting the follow-up read.
  live.signal({ kind: "member", id: "mb-1", project: "pr-1" });
  reads[1]!.resolve("v2");
  await settle();
  assert.equal(reads.length, 2);
  await pass(199);
  assert.equal(reads.length, 2);
  await pass(1);
  assert.equal(reads.length, 3);
  reads[2]!.resolve("v3");
  await settle();

  // Explicit refresh and edit bypass a pending coalesce timer.
  live.signal({ kind: "member", id: "mb-1", project: "pr-1" });
  live.refresh(batched);
  assert.equal(reads.length, 4);
  live.edit(batched, () => "edited");
  reads[3]!.resolve("stale");
  await settle();
  // Edit happened during an in-flight read, so the follow-up read is immediate.
  assert.equal(reads.length, 5);
  reads[4]!.resolve("saved");
  await settle();
  assert.equal(live.snapshot(batched).value, "saved");

  // Unsubscribing cancels a pending coalesced read; returning reads immediately.
  live.signal({ kind: "member", id: "mb-1", project: "pr-1" });
  leave();
  await pass(500);
  assert.equal(reads.length, 5);
  live.subscribe(batched, () => {});
  assert.equal(reads.length, 6);
  live.close();
});

test("seed supplies initial value without refetching and refreshAll respects match", async () => {
  const live = new Live();
  const a = slow();
  const b = slow();
  const qa: Query<string> = { ...a.query, key: "a" };
  const qb: Query<string> = { ...b.query, key: "b" };

  live.seed(qa, "seeded");
  live.subscribe(qa, () => {});
  live.subscribe(qb, () => {});
  assert.equal(live.snapshot(qa).value, "seeded");
  assert.equal(a.reads.length, 0);
  assert.equal(b.reads.length, 1);
  b.reads[0]!.resolve("loaded");
  await settle();

  live.refreshAll({ certain: true, match: (q) => q !== qa });
  assert.equal(a.reads.length, 0);
  assert.equal(b.reads.length, 2);

  live.refresh(qa);
  assert.equal(a.reads.length, 1);
  live.close();
});

test("patch updates a cached snapshot in place without starting a read", async () => {
  const live = new Live();
  const { query, reads } = slow();

  // Patching an uncached query is a no-op and starts no read.
  live.patch(query, () => "ignored");
  assert.equal(live.snapshot(query).value, undefined);
  assert.equal(reads.length, 0);

  let notified = 0;
  const leave = live.subscribe(query, () => notified++);
  assert.equal(reads.length, 1);
  reads[0]!.resolve("full");
  await settle();
  assert.equal(live.snapshot(query).value, "full");

  // Patching while subscribed notifies listeners without triggering a read.
  const beforeNotify = notified;
  live.patch(query, (v) => v + ":patched");
  assert.equal(live.snapshot(query).value, "full:patched");
  assert.equal(notified, beforeNotify + 1);
  assert.equal(reads.length, 1);

  // Patching after unsubscribing updates the cached snapshot silently without reading.
  leave();
  live.patch(query, () => "trimmed");
  assert.equal(live.snapshot(query).value, "trimmed");
  assert.equal(notified, beforeNotify + 1);
  assert.equal(reads.length, 1);
  live.close();
});
