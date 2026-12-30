import assert from "node:assert/strict";
import { test } from "node:test";
import type { Conversation, Member, Message } from "../api/generated.ts";
import { History } from "./history.ts";

const member = {} as Member;
const message = (number: number) => ({ id: "msg-" + number, number }) as Message;
const numbers = (messages: Message[]) => messages.map((m) => m.number);

/** Core with pages of two messages. */
function core(...have: number[]) {
  const all = have.map(message);
  const asked: object[] = [];
  let fail = false;
  return {
    asked,
    add: (...more: number[]) => all.push(...more.map(message)),
    failNext: () => (fail = true),
    async read(cursor: { before?: number; after?: number }): Promise<Conversation> {
      asked.push(cursor);
      if (fail && asked.length % 2 === 0) throw ((fail = false), new Error("lost"));
      const { before, after } = cursor;
      const left = all.filter(({ number }) => (after ? number > after : !before || number < before));
      const messages = after ? left.slice(0, 2) : left.slice(-2);
      return { member, messages, more: messages.length < left.length };
    },
  };
}

test("finds a reply that arrived just before the person's own message", async () => {
  const { read, add } = core(1, 2);
  const history = new History(read);
  await history.load();
  add(3, 4); // 3 is a reply that nobody has read yet, 4 is what the person sends.
  assert.deepEqual(numbers(history.sent(message(4), member).messages), [1, 2, 4]);
  assert.deepEqual(numbers((await history.load()).messages), [1, 2, 3, 4]);
});

test("reads every page, also after a failure in between, and keeps each message once", async () => {
  const { read, add, asked, failNext } = core(1, 2, 3, 4);
  const history = new History(read);
  const first = await history.load();
  assert.deepEqual([numbers(first.messages), first.older], [[3, 4], true]);
  add(5, 6, 7, 8, 9);
  asked.length = 0;
  failNext();
  await assert.rejects(history.load());
  const all = await history.load();
  assert.deepEqual(numbers(all.messages), [3, 4, 5, 6, 7, 8, 9]);
  assert.deepEqual(asked, [{ after: 4 }, { after: 6 }, { after: 6 }, { after: 8 }]);
  assert.equal(all.older, true); // Pages of new messages say nothing about old ones.
  const earlier = await history.earlier();
  assert.deepEqual([numbers(earlier.messages), earlier.older], [[1, 2, 3, 4, 5, 6, 7, 8, 9], false]);
  assert.equal(earlier.messages[2], first.messages[0]); // The same object, so nothing on screen renders again.
});

test("trims older messages on leave and ignores an in-flight earlier page", async () => {
  const all = Array.from({ length: 105 }, (_, i) => message(i + 1));
  const asked: object[] = [];
  let releaseEarlier: (() => void) | undefined;
  let holdNextBefore = false;
  const history = new History(async (cursor) => {
    asked.push(cursor);
    if (cursor.before && holdNextBefore) {
      holdNextBefore = false;
      await new Promise<void>((resolve) => (releaseEarlier = resolve));
    }
    const left = all.filter(({ number }) => (cursor.after ? number > cursor.after : !cursor.before || number < cursor.before));
    const messages = cursor.after ? left.slice(0, 60) : left.slice(-60);
    return { member, messages, more: messages.length < left.length };
  });

  const first = await history.load();
  assert.equal(first.messages.length, 60);
  assert.equal(first.older, true);
  const full = await history.earlier();
  assert.equal(full.messages.length, 105);
  assert.equal(full.older, false);

  // Leaving trims to the newest 100 and marks older messages available again.
  assert.equal(history.trim(), true);
  assert.equal(history.trim(), false);
  const trimmed = history.snapshot(member);
  assert.equal(trimmed.messages.length, 100);
  assert.equal(trimmed.messages[0]!.number, 6);
  assert.equal(trimmed.messages.at(-1)!.number, 105);
  assert.equal(trimmed.older, true);

  // Incremental loads still continue from #end (105).
  asked.length = 0;
  all.push(message(106));
  const next = await history.load();
  assert.deepEqual(asked, [{ after: 105 }]);
  assert.equal(next.messages.length, 101);
  assert.equal(next.older, true);

  // An in-flight earlier() that finishes after leaving cannot re-inflate the thread.
  holdNextBefore = true;
  const staleEarlier = history.earlier();
  assert.ok(releaseEarlier);
  assert.equal(history.trim(), true);
  releaseEarlier!();
  const stale = await staleEarlier;
  assert.equal(stale.messages.length, 100);
  assert.equal(stale.messages[0]!.number, 7);
  assert.equal(stale.older, true);

  // Loading earlier again after returning fetches cleanly before 7.
  const reloaded = await history.earlier();
  assert.equal(reloaded.messages.length, 106);
  assert.equal(reloaded.messages[0]!.number, 1);
  assert.equal(reloaded.older, false);
});

test("keeps each turn that was given up once, in its place, and drops it with its messages", async () => {
  const turn = (name: string, after: number) => ({ turn: name, after, at: "2026-01-01T00:00:00Z" });
  const all = Array.from({ length: 6 }, (_, i) => message(i + 1));
  const given = [turn("a", 2), turn("b", 6)];
  const history = new History(async ({ before, after }) => {
    const left = all.filter(({ number }) => (after ? number > after : !before || number < before));
    const messages = after ? left : left.slice(-3);
    const from = after ?? messages[0]!.number;
    return { member, messages, more: messages.length < left.length, abandoned: given.filter((t) => t.after >= from && t.after < (before ?? Infinity)) };
  });
  const places = (thread: { abandoned: { turn: string }[] }) => thread.abandoned.map((t) => t.turn);
  const first = await history.load();
  assert.deepEqual(places(first), ["b"]);
  const again = await history.load(); // Core sends it again.
  assert.equal(again.abandoned, first.abandoned);
  assert.deepEqual(places(await history.earlier()), ["a", "b"]);
  history.trim(3);
  assert.deepEqual(places(history.snapshot(member)), ["b"]);
});
