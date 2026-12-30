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
