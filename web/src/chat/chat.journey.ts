import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page, Route } from "playwright-core";
import { button, heading, intercept, journeys, loseAnswer, phone, shot } from "../../journeys/browser.ts";
import { withAccounts } from "../../journeys/accounts.ts";
import { fakeAccount, fakeChat, fakeModel } from "../../journeys/chat.ts";
import { fakeProject } from "../../journeys/fake.ts";

const { fake: start, paired } = journeys();

async function two() {
  const fake = await start();
  fake.projects = [fakeProject("pr-one", "Default"), fakeProject("pr-two", "Second", 1)];
  return { fake, chat: fakeChat(fake) };
}
const field = (p: Page) => p.getByRole("textbox", { name: "Message" });
const model = (p: Page, name: string) => p.getByRole("button", { name: new RegExp("^Model, " + name) });
const option = (p: Page, name: string) => p.getByRole("option", { name, exact: true });
const said = (p: Page, who: "You" | "Manager" | "Member") => p.getByRole("article", { name: who, exact: true });
const conversation = (p: Page) => p.getByRole("region", { name: "Conversation" });
const working = (p: Page) => p.getByRole("status").filter({ hasText: "Working…" });
const dots = (p: Page) => p.locator(".sidebar-tab[data-unread]");
const notes = { name: "notes.txt", mimeType: "text/plain", buffer: Buffer.from("Project notes") };
const switchTo = async (p: Page, from: string, to: string) => {
  await button(p, "Project, " + from).click();
  await p.getByRole("menuitemradio", { name: to }).click();
};
test("writes to the Manager with another model, and repeats a lost send only once", async () => {
  const { fake, chat } = await two();
  const p = await paired(fake);
  await p.getByText("Start your work in Default").waitFor();
  await model(p, "GPT-6.3 Astra, High").waitFor();
  assert.equal(await button(p, "Dictate").count(), 0);
  await shot(p, "manager-empty");
  const composer = p.getByRole("form", { name: "Prompt composer" });
  const before = (await composer.boundingBox())!;
  assert.ok(before.y > 620 && before.width === 672);

  await field(p).press("Shift+Enter");
  assert.equal(await field(p).inputValue(), "\n");
  await field(p).press("Enter"); // Only blanks.
  await field(p).fill("");
  await field(p).press("Tab");
  assert.ok((await field(p).inputValue()).length > 0);
  await field(p).fill("Plan the next release");

  await model(p, "GPT-6.3 Astra").click();
  await option(p, "Gemini 4 Neon").waitFor();
  const slider = p.getByRole("slider", { name: "Reasoning" });
  await slider.press("End");
  await p.locator('[role=slider][aria-valuetext="Persistent"]').waitFor();
  await shot(p, "manager-models");
  const search = p.getByRole("combobox", { name: "Search models" });
  await search.fill("neon");
  await p.locator('[role=slider][aria-valuemax="1"]').waitFor(); // Asked for this one model.
  await search.fill("claude opus");
  await search.press("Enter");
  await model(p, "Claude Opus 5.6, High").waitFor();
  assert.equal(chat.manager().choice.model, "gpt-6.3-astra");
  assert.equal(chat.sent.length, 0);

  await intercept(p, "POST", "**/messages", loseAnswer);
  await field(p).press("Enter");
  await p.getByText("Can’t reach your core. Try again.", { exact: true }).waitFor();
  assert.equal(await field(p).inputValue(), "Plan the next release");
  await field(p).press("Enter");
  const reply = said(p, "Manager").first();
  await reply.getByText("Received", { exact: true }).waitFor();
  await reply.getByText(/through claude-opus-5-6/).waitFor();
  assert.equal(chat.sent.length, 2);
  assert.deepEqual(chat.sent[0], chat.sent[1]);
  assert.deepEqual((chat.sent[0]!.body as { change: unknown }).change, {
    before: { account: "a-codex", model: "gpt-6.3-astra", reasoning: "high" },
    next: { account: "a-claude", model: "claude-opus-5-6", reasoning: "high" },
  });
  assert.equal(await conversation(p).getByRole("article").count(), 2);
  // The reply can overtake the answer to the send.
  await p.waitForFunction(() => document.querySelector("textarea")!.value === "");
  assert.equal(await reply.getByRole("blockquote").count(), 0); // It answers the message above.
  assert.equal((await composer.boundingBox())!.y, before.y);
  await shot(p, "manager-chat");

  await reply.hover();
  await button(p, "Copy message").last().click();
  assert.match(await p.evaluate(() => navigator.clipboard.readText()), /^\*\*Received\*\* your message/);
  await p.reload();
  await reply.waitFor();
  await model(p, "Claude Opus 5.6").waitFor();
});

test("keeps a draft for each conversation, and creates a member with the first message", async () => {
  const { fake, chat } = await two();
  const p = await paired(fake);
  await model(p, "GPT-6.3 Astra").waitFor();
  await field(p).fill("Manager draft");
  await button(p, "New topic").click();
  await p.waitForURL("**/pr-one/members/new");
  await heading(p, "What do you want to work on together?");
  assert.equal(await field(p).inputValue(), "");
  assert.ok(await field(p).evaluate((el) => el === document.activeElement));
  await model(p, "GPT-6.3 Astra").click();
  await option(p, "Claude Opus 5.6").click();
  await field(p).fill("Review pull request");
  await p.getByLabel("Attach files").setInputFiles([notes, { ...notes, name: "wrong.txt" }]);
  await button(p, "Remove wrong.txt").click();
  await shot(p, "member-new");

  await button(p, "Manager").click();
  await model(p, "GPT-6.3 Astra").waitFor();
  assert.equal(await field(p).inputValue(), "Manager draft");
  await switchTo(p, "Default", "Second");
  await p.getByText("Start your work in Second").waitFor();
  assert.equal(await field(p).inputValue(), "");
  await switchTo(p, "Second", "Default");
  await button(p, "New topic").click();
  await model(p, "Claude Opus 5.6").waitFor();
  assert.equal(await field(p).inputValue(), "Review pull request");

  await intercept(p, "POST", "**/members", loseAnswer);
  await field(p).press("Enter");
  await p.getByText("Can’t reach your core. Try again.", { exact: true }).waitFor();
  await button(p, "Send message").click();
  await p.waitForURL(/\/members\/mb-/);
  assert.deepEqual(chat.sent[0], chat.sent[1]);
  assert.equal(chat.uploads, 1);
  await said(p, "Member").getByText(/through claude-opus-5-6/).waitFor();
  assert.equal(await said(p, "You").count(), 1);
  assert.equal(await button(p, "Review pull request").getAttribute("aria-current"), "page");
  assert.equal(chat.members.get("pr-one")!.length, 2);
  await shot(p, "member-chat");
  const [download] = await Promise.all([p.waitForEvent("download"), p.getByRole("link", { name: "notes.txt" }).click()]);
  assert.equal(download.suggestedFilename(), "notes.txt");

  // The draft of a new member is empty again.
  await button(p, "New topic").click();
  await heading(p, "What do you want to work on together?");
  assert.equal(await field(p).inputValue(), "");
});

test("keeps the text and the model over a reload, and sends a message once whose answer was lost", async () => {
  const { fake, chat } = await two();
  const p = await paired(fake);
  await model(p, "GPT-6.3 Astra").click();
  await option(p, "Claude Opus 5.6").click();
  await field(p).fill("Only once");
  await p.reload();
  await model(p, "Claude Opus 5.6").waitFor();
  assert.equal(await field(p).inputValue(), "Only once");

  // The reload comes while the message is on its way.
  await new Promise<void>((arrived) => {
    void intercept(p, "POST", "**/messages", async (route) => {
      await route.fetch();
      arrived();
    }).then(() => field(p).press("Enter"));
  });
  await p.reload();
  await said(p, "You").getByText("Only once").waitFor();
  assert.equal(await field(p).inputValue(), "Only once");
  await field(p).press("Enter");
  await p.waitForFunction(() => document.querySelector("textarea")!.value === "");
  assert.equal(chat.sent.length, 2);
  assert.deepEqual(chat.sent[0], chat.sent[1]);
  assert.equal(await said(p, "You").count(), 1);
  await p.reload();
  await said(p, "You").getByText("Only once").waitFor();
  assert.equal(await field(p).inputValue(), "");

  // The same for a new member, with a file. The tab only has its upload after the reload.
  await button(p, "New topic").click();
  await heading(p, "What do you want to work on together?");
  await model(p, "Claude Opus 5.6").waitFor();
  await field(p).fill("Hired once");
  await p.getByLabel("Attach files").setInputFiles([notes]);
  await button(p, "Remove notes.txt").waitFor();
  await new Promise<void>((arrived) => {
    void intercept(p, "POST", "**/members", async (route) => {
      await route.fetch();
      arrived();
    }).then(() => field(p).press("Enter"));
  });
  await p.reload();
  await heading(p, "What do you want to work on together?");
  await model(p, "Claude Opus 5.6").waitFor();
  assert.equal(await field(p).inputValue(), "Hired once");
  await field(p).press("Enter");
  await p.waitForURL(/\/members\/mb-/);
  await p.getByRole("link", { name: "notes.txt" }).waitFor();
  assert.equal(chat.sent.length, 4);
  assert.deepEqual(chat.sent[2], chat.sent[3]);
  assert.equal(chat.uploads, 1);
  assert.equal(chat.members.get("pr-one")!.length, 2);

  // And for a message to that member.
  await field(p).fill("Read it once");
  await p.getByLabel("Attach files").setInputFiles([notes]);
  await button(p, "Remove notes.txt").waitFor();
  await new Promise<void>((arrived) => {
    void intercept(p, "POST", "**/messages", async (route) => {
      await route.fetch();
      arrived();
    }).then(() => field(p).press("Enter"));
  });
  await p.reload();
  await said(p, "You").getByText("Read it once").waitFor();
  await field(p).press("Enter");
  await p.waitForFunction(() => document.querySelector("textarea")!.value === "");
  assert.equal(chat.sent.length, 6);
  assert.deepEqual(chat.sent[4], chat.sent[5]);
  assert.equal(chat.uploads, 2);
  assert.equal(await said(p, "You").count(), 2);
});

test("forgets the drafts of a project that is deleted, also from elsewhere", async () => {
  const { fake } = await two();
  const p = await paired(fake);
  await model(p, "GPT-6.3 Astra").waitFor();
  await field(p).fill("Draft in the first");
  await switchTo(p, "Default", "Second");
  await p.getByText("Start your work in Second").waitFor();
  await field(p).fill("Draft in the second");
  const [first] = fake.projects.splice(0, 1);
  fake.changed("project", first!.id);
  await button(p, "Project, Second").click();
  await p.getByRole("menuitemradio", { name: "Default" }).waitFor({ state: "detached" });
  await p.keyboard.press("Escape");
  assert.equal(await field(p).inputValue(), "Draft in the second");
  // An ID never comes back. Here it does, to show that nothing is left.
  fake.projects.push(first!);
  fake.changed("project", first!.id);
  await switchTo(p, "Second", "Default");
  await p.getByText("Start your work in Default").waitFor();
  assert.equal(await field(p).inputValue(), "");
});

test("shows plain text when the part for Markdown does not load", async () => {
  const { fake, chat } = await two();
  chat.reply(chat.manager(), "**Done**");
  const p = await paired(fake, { path: "/settings" });
  await p.route("**/assets/Markdown-*.js", (route) => route.fulfill({ status: 404 }));
  await button(p, "Back to dashboard").click();
  await said(p, "Manager").getByText("**Done**").waitFor();
  await field(p).fill("Still works");
});

test("does not pull the person back when a slow upload ends", async () => {
  const { fake } = await two();
  const p = await paired(fake, { path: "/projects/pr-one/members/new" });
  await model(p, "GPT-6.3 Astra").waitFor();
  let release = () => {};
  const held = new Promise<void>((done) => (release = done));
  await p.route("**/attachments?*", async (route) => (await held, route.continue()));
  await field(p).fill("Slow work");
  await p.getByLabel("Attach files").setInputFiles(notes);
  await field(p).press("Enter");
  await button(p, "Manager").click();
  await p.getByText("Start your work in Default").waitFor();
  release();
  await button(p, "Slow work").waitFor();
  assert.equal(new URL(p.url()).pathname, "/");
});

test("checks files before it takes them", async () => {
  const { fake } = await two();
  const p = await paired(fake);
  await model(p, "GPT-6.3 Astra").waitFor();
  const input = p.getByLabel("Attach files");
  await input.setInputFiles(Array.from({ length: 257 }, (_, i) => ({ ...notes, name: i + ".txt" })));
  await p.getByText("Attach up to 256 files at a time.").first().waitFor();
  await input.setInputFiles(notes);
  await button(p, "Send message").click();
  await p.getByText("Add a message to send these files.").first().waitFor();
  assert.equal(await p.getByRole("button", { name: /^Remove / }).count(), 1);
});

test("uploads again after Core refused the files, and shows a model that changed elsewhere", async () => {
  const { fake, chat } = await two();
  const p = await paired(fake);
  await model(p, "GPT-6.3 Astra").click();
  await option(p, "Claude Opus 5.6").click();
  chat.set(chat.manager(), { choice: { account: "a-codex", model: "basic" } });
  await field(p).fill("Use the other model");
  await p.getByLabel("Attach files").setInputFiles(notes);
  await field(p).press("Enter");
  await p.getByText("The model changed elsewhere. Check the current model before sending again.").first().waitFor();
  await model(p, "Basic").waitFor();
  assert.equal(await field(p).inputValue(), "Use the other model");
  await button(p, "Remove notes.txt").waitFor();
  assert.equal(chat.messages.size, 0);

  const keys = new Set<string | undefined>();
  for (const [status, code, text] of [
    [400, "invalid", "Check the message and files, then try again."],
    [409, "conflict", "This message was already submitted with different content."],
  ] as const) {
    await intercept(p, "POST", "**/messages", (route) => {
      keys.add(route.request().headers()["idempotency-key"]);
      return route.fulfill({ status, json: { code, message: "" } });
    });
    await field(p).press("Enter");
    await p.getByText(text).first().waitFor();
  }
  assert.equal(keys.size, 2);
  await field(p).press("Enter");
  await said(p, "Manager").waitFor();
  assert.equal(chat.uploads, 3);
});

test("keeps the draft while the model cannot change yet", async () => {
  const { fake, chat } = await two();
  const p = await paired(fake);
  await model(p, "GPT-6.3 Astra").click();
  await option(p, "Claude Opus 5.6").click();
  await field(p).fill("Use the other model");
  await p.getByLabel("Attach files").setInputFiles(notes);
  const requests: unknown[] = [];
  const seen = (route: Route) => {
    const r = route.request();
    requests.push([r.headers()["idempotency-key"], r.postDataJSON()]);
  };
  await intercept(
    p,
    "POST",
    "**/messages",
    (route) => (seen(route), route.fulfill({ status: 429, json: { code: "busy", message: "" } })),
    (route) => (seen(route), route.fallback()),
  );
  await field(p).press("Enter");
  await p.getByText("Your message wasn’t sent. The last turn hasn’t settled yet").first().waitFor();
  assert.equal(await field(p).inputValue(), "Use the other model");
  await button(p, "Remove notes.txt").waitFor();
  await model(p, "Claude Opus 5.6").waitFor();
  assert.equal(chat.messages.size, 0);

  await field(p).press("Enter");
  await said(p, "Manager").waitFor();
  assert.deepEqual(requests[1], requests[0]);
  assert.equal(chat.uploads, 1);
});

test("marks a message as read only when the person can see it", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  const member = chat.add("pr-one", "Review pull request");
  const manager = chat.manager();
  chat.write(manager, "Hello");
  const p = await paired(fake, { viewport: phone });
  const other = await paired(fake, { name: "Other", path: "/settings" });
  await said(p, "You").waitFor();
  await button(p, "Open sidebar").click();
  await p.bringToFront();
  chat.reply(manager, "Update from the manager");
  chat.reply(member, "Line of context\n\n".repeat(35));
  await dots(p).nth(1).waitFor();
  assert.equal(await button(p, "Manager").getAttribute("aria-description"), "Unread messages");
  assert.deepEqual(chat.reads, []); // The drawer covers it.
  await shot(p, "unread-members");

  await button(p, "Review pull request").click();
  await p.waitForFunction(() => document.querySelectorAll(".sidebar-tab[data-unread]").length === 1);
  assert.equal(member.unread, 0);
  await conversation(p).hover();
  await p.mouse.wheel(0, -5000); // As a person does it, which also stops a scroll on its way.
  await p.locator('.conversation[data-bottom="true"]').waitFor();
  const last = chat.reply(member, "One more reply");
  await p.getByText("One more reply").waitFor();
  await p.waitForTimeout(500);
  assert.equal(member.unread, last.number);
  assert.equal(await conversation(p).evaluate((el) => el.scrollTop), 0); // Reading above stays undisturbed.
  await conversation(p).evaluate((el) => (el.scrollTop = el.scrollHeight));
  await p.waitForFunction(() => document.querySelectorAll(".sidebar-tab[data-unread]").length === 1);
  assert.equal(member.unread, 0);

  // Headless pages always say that they have the focus.
  await p.evaluate(() => Object.defineProperty(document, "hasFocus", { value: () => false, configurable: true }));
  await button(p, "Open sidebar").click();
  await button(p, "Manager").click();
  await p.getByText("Update from the manager").waitFor();
  await p.waitForTimeout(500);
  assert.ok(manager.unread);
  await intercept(p, "PUT", "**/read", (route) => route.abort()); // Core still calls it unread, so it is reported again.
  await p.evaluate(() => {
    delete (document as { hasFocus?: unknown }).hasFocus;
    dispatchEvent(new Event("focus"));
  });
  await p.waitForFunction(() => !document.querySelector(".sidebar-tab[data-unread]"), undefined, { timeout: 8000 });
  assert.equal(manager.unread, 0);
  await button(other, "Back to dashboard").click();
  await button(other, "Manager").waitFor();
  assert.equal(await dots(other).count(), 0);
});

test("does not report a message that is not on screen yet", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  const member = chat.add("pr-one", "Night shift");
  chat.write(member, "Hello");
  chat.set(member, { stop: { reason: "paused", resume: true } });
  const p = await paired(fake, { path: `/projects/pr-one/members/${member.id}` });
  await said(p, "You").waitFor();
  let release = () => {};
  const held = new Promise<void>((done) => (release = done));
  await p.route("**/messages?after=*", async (route) => (await held, route.continue()));
  const reply = chat.reply(member, "Not shown yet");
  await button(p, "Resume").click(); // The answer already counts the reply as unread.
  await p.getByText("Member paused.").waitFor({ state: "detached" });
  await dots(p).waitFor();
  await p.waitForTimeout(500);
  assert.deepEqual(chat.reads, []);
  release();
  await p.getByText("Not shown yet").waitFor();
  await dots(p).waitFor({ state: "detached" });
  assert.deepEqual(chat.reads, [{ member: member.id, number: reply.number }]);
});

test("does not repeat a read mark whose answer was lost", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  const manager = chat.manager();
  const p = await paired(fake);
  await p.getByText("Start your work in Default").waitFor();
  await intercept(p, "PUT", "**/read", (route) => {
    fake.silent = true; // Nothing says that the mark arrived.
    return loseAnswer(route);
  });
  chat.reply(manager, "Done");
  await said(p, "Manager").waitFor();
  const again = await p.waitForResponse((response) => /messages\?after=/.test(response.url()), { timeout: 8000 });
  assert.equal((await again.json()).member.unread, 0);
  await p.waitForTimeout(500);
  assert.equal(chat.reads.length, 1);
});

test("sends with the chosen model before the list of models is there", async () => {
  const { fake, chat } = await two();
  const p = await paired(fake);
  await p.getByText("Start your work in Default").waitFor();
  for (const address of ["**/accounts", "**/accounts/*/models"]) {
    const held: (() => void)[] = [];
    await p.route(address, async (route) => {
      await new Promise<void>((go) => held.push(go));
      await route.fallback();
    });
    await p.reload();
    await p.getByRole("button", { name: "Model, Loading models…", exact: true }).waitFor();
    const before = chat.sent.length;
    await field(p).fill("With " + address);
    await field(p).press("Enter");
    await said(p, "You").getByText("With " + address, { exact: true }).waitFor();
    assert.equal(chat.sent.length, before + 1);
    assert.equal(await p.getByRole("dialog", { name: "Choose model" }).count(), 0);
    await p.getByRole("button", { name: "Model, Loading models…", exact: true }).waitFor();
    for (const go of held) go();
    await model(p, "GPT-6.3 Astra, High").waitFor();
    await p.unroute(address);
  }
});

test("offers the level that is still allowed, on the same model", async () => {
  const { fake, chat } = await two();
  chat.accounts.length = 1;
  chat.models.set("a-codex", [fakeModel("gpt-6.3-astra", "GPT-6.3-Astra", { reasoning: ["low"] })]);
  const p = await paired(fake);
  await p.getByRole("button", { name: "Model, GPT-6.3 Astra", exact: true }).waitFor(); // Without a level.
  await field(p).fill("Go on");
  await field(p).press("Enter");
  await p.getByText("Choose an available model to send a message.").first().waitFor();
  assert.equal(chat.sent.length, 0);
  await option(p, "GPT-6.3 Astra").click();
  await model(p, "GPT-6.3 Astra, Low").waitFor();
  await field(p).press("Enter");
  await said(p, "Manager").waitFor();
  const choice = { account: "a-codex", model: "gpt-6.3-astra" };
  assert.deepEqual((chat.sent[0]!.body as { change: unknown }).change, {
    before: { ...choice, reasoning: "high" },
    next: { ...choice, reasoning: "low" },
  });
});

test("loads earlier messages without moving, and catches up over several pages", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  chat.page = 10;
  const manager = chat.manager();
  const question = chat.write(manager, "The first question");
  for (let i = 1; i <= 24; i++) chat.write(manager, `Note ${i}\n\nwith more lines`);
  const p = await paired(fake);
  await p.getByText("Note 24").waitFor();
  assert.equal(await said(p, "You").count(), 10);
  await conversation(p).evaluate((el) => (el.scrollTop = 0));
  const top = async () => (await p.getByText("Note 15").boundingBox())!.y;
  const before = await top();
  await button(p, "Load earlier messages").click();
  await p.getByText("Note 5", { exact: false }).first().waitFor();
  assert.ok(Math.abs((await top()) - before) < 2, "the page jumped");
  await button(p, "Load earlier messages").click();
  await p.getByText("The first question").waitFor();
  assert.equal(await button(p, "Load earlier messages").count(), 0);

  fake.offline = true;
  fake.cut();
  for (let i = 1; i <= 24; i++) chat.write(manager, "Missed " + i);
  const reply = chat.reply(manager, "An answer to something older", question);
  fake.offline = false;
  await said(p, "Manager").waitFor();
  assert.equal(await said(p, "You").count(), 49);
  assert.equal(await said(p, "Manager").getByRole("blockquote").textContent(), "The first question");
  const shown = await conversation(p).getByRole("article").allTextContents();
  assert.ok(shown.findIndex((text) => text.startsWith("Missed 1")) < shown.findIndex((text) => text.startsWith("Missed 24")));

  // What the person sends brings them to the end.
  await field(p).fill("Thanks");
  await field(p).press("Enter");
  await p.locator('.conversation[data-bottom="false"]').waitFor();
  await p.waitForFunction(() => !document.querySelector(".sidebar-tab[data-unread]"));
  assert.deepEqual(chat.reads.at(-1), { member: manager.id, number: reply.number });
  await working(p).waitFor();
});

test("keeps the text steady while a person scrolls up", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  const manager = chat.manager();
  for (let i = 1; i <= 20; i++) {
    chat.write(manager, `Note ${i}`);
    chat.reply(manager, Array.from({ length: 1 + ((i * 7) % 9) }, (_, k) => `Paragraph ${k}. ` + "Words that fill the line. ".repeat(8)).join("\n\n"));
  }
  const p = await paired(fake);
  await p.getByText("Note 20", { exact: true }).waitFor();
  await p.locator(".message-body p:not(.message-text)").first().waitFor(); // Markdown is ready.
  await p.waitForTimeout(600); // It is at rest.
  const moved = await conversation(p).evaluate(async (el) => {
    const frame = () => new Promise(requestAnimationFrame);
    const middle = el.getBoundingClientRect().top + el.clientHeight / 2;
    const jumps: number[] = [];
    while (el.scrollTop > 200) {
      const read = [...el.querySelectorAll("article")].find((a) => a.getBoundingClientRect().bottom > middle)!;
      const before = read.getBoundingClientRect().top;
      el.scrollTop -= 120;
      for (let i = 0; i < 3; i++) await frame();
      const jump = read.getBoundingClientRect().top - before - 120;
      if (Math.abs(jump) > 2) jumps.push(Math.round(jump));
    }
    return jumps;
  });
  assert.deepEqual(moved, []);
});

test("leaves a person alone who scrolls up while the conversation glides to its end", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  for (let i = 1; i <= 24; i++) chat.write(chat.manager(), `Note ${i}\n\nwith more lines`);
  const p = await paired(fake);
  await p.getByText("Note 24").waitFor();
  const end = () => conversation(p).evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
  await p.waitForTimeout(600); // It is at rest.
  for (const key of ["", "Home"]) {
    assert.ok((await end()) < 2);
    await conversation(p).focus();
    // Watches before the message comes, and scrolls as soon as the glide has started.
    await conversation(p).evaluate((el, scroll) => {
      const start = el.scrollTop;
      const look = () => {
        if (el.scrollTop <= start) return requestAnimationFrame(look);
        if (scroll) el.scrollTop = 0;
        el.dataset.glides = "yes";
      };
      delete el.dataset.glides;
      look();
    }, !key);
    chat.write(chat.manager(), "A new one\n\nwith\n\nmany\n\nlines");
    await p.locator(".conversation[data-glides]").waitFor();
    if (key) await p.keyboard.press(key);
    await p.waitForTimeout(700);
    // The browser scrolls smoothly for a key, and what the glide still moved shifts its target a little.
    await p.waitForFunction(() => document.querySelector(".conversation")!.scrollTop < 200, undefined, { timeout: 5000 });
    // Until the browser's own scrolling is over, it would go on after this.
    await conversation(p).evaluate(async (el) => {
      for (let still = 0, last = -1; still < 10; last = el.scrollTop) {
        await new Promise(requestAnimationFrame);
        still = el.scrollTop === last ? still + 1 : 0;
      }
      el.scrollTop = el.scrollHeight;
    });
    await p.locator('.conversation[data-bottom="false"]').waitFor(); // The chat has noticed.
  }
  // At the end it follows again.
  chat.write(chat.manager(), "The last one");
  await p.getByText("The last one").waitFor();
  await p.waitForFunction(() => {
    const el = document.querySelector(".conversation")!;
    return el.scrollHeight - el.clientHeight - el.scrollTop < 2;
  });
});

test("shows replies as Markdown and never loads something from elsewhere", async () => {
  const { fake, chat } = await two();
  chat.reply(
    chat.manager(),
    [
      "# Plan\n\n| Step | Done |\n|---|---|\n| One | yes |\n\n- [x] checked\n\n```sh\nmake check\n```",
      "[a link](https://example.test/a) ![a picture](https://example.test/b.png) <img src=https://example.test/c.png>",
    ].join("\n\n"),
  );
  const p = await paired(fake);
  const requests: string[] = [];
  p.on("request", (request) => requests.push(request.url()));
  const reply = said(p, "Manager");
  await reply.getByRole("table").waitFor();
  await reply.getByRole("heading", { name: "Plan" }).waitFor();
  assert.equal(await reply.locator("img").count(), 0);
  for (const name of ["a link", "a picture"]) {
    const link = reply.getByRole("link", { name });
    assert.equal(await link.getAttribute("target"), "_blank");
    assert.equal(await link.getAttribute("rel"), "noreferrer");
  }
  assert.ok(requests.every((url) => url.startsWith(fake.origin)));
  await shot(p, "markdown");
});

test("says why a member does not work, and resumes it with its own model", async () => {
  const { fake, chat } = await two();
  const member = chat.add("pr-one", "Night shift", { stop: { reason: "paused", resume: true } });
  const p = await paired(fake, { path: `/projects/pr-one/members/${member.id}` });
  await p.getByText("Member paused.").waitFor();
  await model(p, "GPT-6.3 Astra").click();
  await option(p, "Claude Opus 5.6").click();
  await button(p, "Resume").click();
  await p.getByText("Member paused.").waitFor({ state: "detached" });
  assert.equal(member.choice.model, "gpt-6.3-astra");
  await model(p, "Claude Opus 5.6").waitFor(); // The draft stays.

  chat.set(member, { stop: { reason: "limit_reached", resume: false } });
  await p.getByText("Usage limit reached. Waiting for the provider to reset.").waitFor();
  assert.equal(await button(p, "Resume").count(), 0);
  // For an archived member only that counts. Another person may bring it back.
  const archived = p.getByText("This member is archived. Your message brings it back.");
  chat.set(member, { archived: true, stop: { reason: "paused", resume: true } });
  await archived.waitFor();
  assert.equal(await p.getByText("Member paused.").count(), 0);
  assert.equal(await button(p, "Resume").count(), 0);
  await shot(p, "member-archived");
  chat.set(member, { archived: false });
  await p.getByText("Member paused.").waitFor();
  assert.equal(await archived.count(), 0);
  chat.set(member, { archived: true });
  await archived.waitFor();
  assert.equal(await button(p, "Crew").getAttribute("aria-current"), "page");
  await field(p).fill("Come back");
  await field(p).press("Enter");
  await said(p, "Member").waitFor();
  assert.equal(await archived.count(), 0);
  await p.locator('.topics [aria-current="page"]').getByText("Night shift").waitFor(); // It is a topic now.
  assert.equal(await button(p, "Crew").getAttribute("aria-current"), null);
});

test("names the account that is signed out, and leads to the account settings", async () => {
  const { fake, chat } = await two();
  withAccounts(fake);
  chat.manager().choice = { account: "a-codex", model: "gpt-6.3-astra", reasoning: "high" };
  const used = chat.accounts.find(({ id }) => id === "a-codex")!;
  used.name = "Work";
  const p = await paired(fake);
  await model(p, "GPT-6.3 Astra").waitFor();
  used.state = "signed_out";
  fake.changed("account", used.id);
  await p.getByText("ChatGPT · Work is signed out.", { exact: true }).waitFor();
  await field(p).fill("Go on");
  await field(p).press("Enter");
  await p.getByText("ChatGPT · Work is signed out. Sign in, or choose another model.").first().waitFor();
  assert.equal(await field(p).inputValue(), "Go on");
  assert.equal(chat.sent.length, 0);
  await shot(p, "manager-signed-out");
  await button(p, "Sign in").click();
  await p.getByRole("dialog", { name: "Account settings" }).waitFor();
  await p.locator(".account-card").first().waitFor(); // The page with the accounts.
  await p.keyboard.press("Escape");
  await p.getByRole("dialog").waitFor({ state: "detached" });

  used.state = "connected";
  fake.changed("account", used.id);
  await p.getByText("ChatGPT · Work is signed out.", { exact: true }).waitFor({ state: "detached" });
  // The provider can also refuse it during a turn, before Core knows about the account.
  chat.set(chat.manager(), { stop: { reason: "authentication_required", resume: true } });
  await p.getByText("ChatGPT · Work: The provider refused the account. Sign in to it again, then resume.").waitFor();
  assert.equal(await button(p, "Sign in").count(), 1);
  // A new login does not help if the provider does not accept the account itself.
  chat.set(chat.manager(), { stop: { reason: "authentication_required", resume: true, account: "on_hold" } });
  await p
    .getByText("ChatGPT · Work: ChatGPT doesn’t accept this account because it’s on hold. Choose another account or fix it with ChatGPT.")
    .waitFor();
  assert.equal(await button(p, "Sign in").count(), 0);
  assert.equal(await button(p, "Resume").count(), 1);
  await shot(p, "manager-account-refused");
  chat.set(chat.manager(), { stop: { reason: "authentication_required", resume: true } });
  await button(p, "Sign in").waitFor();
  // It is about the account that was refused, not the one that is chosen for the next message.
  await model(p, "GPT-6.3 Astra").click();
  await option(p, "Claude Opus 5.6").click();
  await model(p, "Claude Opus 5.6").waitFor();
  await p.getByText(/^ChatGPT · Work: The provider refused/).waitFor();
  assert.equal(await p.getByText(/^Claude.*(refused|signed out)/).count(), 0);
  used.state = "signed_out";
  fake.changed("account", used.id);
  await p.getByText("ChatGPT · Work is signed out. Sign in again, then resume.").waitFor();
  assert.equal(await button(p, "Sign in").count(), 1);
  await button(p, "Resume").click();
  await button(p, "Resume").waitFor({ state: "detached" });
});

test("says that a Machine hangs, and restarts it only after a question", async () => {
  const { fake, chat } = await two();
  const member = chat.add("pr-one", "Night shift");
  const p = await paired(fake, { path: `/projects/pr-one/members/${member.id}` });
  await heading(p, "Night shift");
  const room = p.getByRole("region", { name: "Member", exact: true });
  const reason = "The Machine has not answered for 5 minutes.";
  for (const [state, reason] of [
    ["starting", undefined],
    ["ready", "Old news."],
    ["offline", "It sleeps."],
  ] as const) {
    const [read] = await Promise.all([
      p.waitForResponse((r) => r.url().includes(member.id + "/messages")),
      chat.set(member, { machine: { state, reason, restartable: true, retryable: false, idle: state === "offline" } }),
    ]);
    await read.finished();
    await p.waitForTimeout(100);
    assert.equal(await p.locator(".chat-problem").count(), 0, state);
  }
  chat.set(member, { machine: { state: "starting", reason: "The setup script ended with an error.", restartable: true, retryable: false } });
  await room.getByText("The setup script ended with an error.").waitFor();
  assert.equal(await button(p, "Restart").count(), 0); // A restart would not repeat the setup.
  chat.set(member, { machine: { state: "not_answering", reason, restartable: false, retryable: false } });
  await room.getByText(reason).waitFor(); // An own Machine: nobody can restart it from here.
  assert.equal(await button(p, "Restart").count(), 0);
  chat.set(member, { machine: { state: "not_answering", reason, restartable: true, retryable: false } });
  await button(p, "Restart").click();
  await p.getByRole("dialog", { name: "Restart this Machine?" }).waitFor();
  await shot(p, "machine-restart");
  await button(p, "Cancel").click();
  await p.getByRole("dialog").waitFor({ state: "detached" });
  assert.deepEqual(chat.restarts, []);

  // The answer is lost, and the notice of the change too. The person tries again.
  fake.silent = true;
  await button(p, "Restart").click();
  await intercept(p, "POST", "**/machine/restart", loseAnswer);
  await button(p, "Restart Machine").click();
  await p.getByText("Can’t reach your core. Try again.").first().waitFor();
  await button(p, "Restart Machine").click();
  await room.getByText("Restarting the Machine…").waitFor();
  assert.equal(await p.getByRole("dialog").count(), 0);
  assert.equal(chat.restarts.length, 1);
  fake.silent = false;
  chat.set(member, { machine: { state: "ready", restartable: true, retryable: false } });
  await room.getByText("Restarting the Machine…").waitFor({ state: "detached" });
  await button(p, "Manager").click();
  await p.getByText("Start your work in Default").waitFor();
});

test("says that the computer is offline, and still sends", async () => {
  const { fake, chat } = await two();
  const p = await paired(fake);
  await p.getByText("Start your work in Default").waitFor();
  const text = p.getByText("The computer is offline. You can still send messages.");
  const manager = chat.manager();
  chat.set(manager, { machine: { state: "offline", restartable: false, retryable: false } });
  await text.waitFor();
  const since = new Date(Date.now() - 3 * 86_400_000);
  chat.set(manager, { machine: { state: "offline", since: since.toISOString(), restartable: false, retryable: false } });
  await p.getByText(/^The computer has been offline since .*\d:\d\d.*\. You can still send messages\.$/).waitFor();
  chat.set(manager, { machine: { state: "offline", restartable: false, retryable: false } });
  await field(p).fill("Go on");
  await field(p).press("Enter");
  await said(p, "Manager").waitFor();
  await text.waitFor();
  await shot(p, "manager-offline");
  chat.set(manager, { machine: { state: "ready", restartable: false, retryable: false } });
  await text.waitFor({ state: "detached" });
});

test("starts a failed setup again, for a member and for the Manager", async () => {
  const { fake, chat } = await two();
  const member = chat.add("pr-one", "Night shift", { topic_since: "2027-01-02T07:00:00Z" });
  Object.assign(fake.projects[0]!, { setup: { attempt: 2 } });
  const failed = { machine: { state: "starting", reason: "The setup script ended with an error.", restartable: false, retryable: true } } as const;
  const p = await paired(fake, { path: `/projects/pr-one/members/${member.id}` });
  const again = button(p, "Try again");
  chat.set(member, failed);
  fake.silent = true;
  await intercept(p, "POST", "**/provision", loseAnswer);
  await again.click();
  await p.getByText("Can’t reach your core. Try again.").first().waitFor();
  await again.click();
  await again.waitFor({ state: "detached" });
  assert.equal(chat.retries.size, 1); // The same request, sent twice.
  assert.deepEqual([...chat.retries.values()], [{ member: member.id, body: { use_project_setup: true } }]);
  fake.silent = false;
  chat.set(member, failed);
  await again.click();
  await again.waitFor({ state: "detached" });
  assert.equal(chat.retries.size, 2); // A new failure.
  chat.scriptRan = false;
  chat.set(member, failed);
  await again.click();
  await again.waitFor({ state: "detached" });
  assert.deepEqual([...chat.retries.values()].slice(1).map(({ body }) => body), [{ use_project_setup: true }, { use_project_setup: false }]);

  await button(p, "Manager").click();
  for (const latest of [false, true]) {
    chat.scriptRan = latest;
    chat.set(chat.manager(), failed);
    await again.click();
    await again.waitFor({ state: "detached" });
    assert.deepEqual([...chat.retries.values()].at(-1), {
      member: fake.projects[0]!.manager,
      body: { attempt: 2, use_project_setup: latest },
    });
  }

  // The next failure can come before anybody sees that the setup runs.
  chat.failsAgain = true;
  const retried = async (times: number) => {
    const before = chat.retries.size;
    for (let i = 1; i <= times; i++) {
      await Promise.all([p.waitForResponse("**/provision"), again.click()]);
      assert.equal(chat.retries.size, before + i);
    }
  };
  chat.set(chat.manager(), failed);
  await retried(2);
  // An answer is lost, and the setup failed once more: that is another request.
  await intercept(p, "POST", "**/provision", loseAnswer);
  await again.click();
  await p.getByText("Can’t reach your core. Try again.").first().waitFor();
  fake.projects[0]!.setup = { attempt: 3 };
  await Promise.all([p.waitForResponse((r) => r.url().endsWith("/v1/projects")), fake.changed("project", "pr-one")]);
  await retried(1);
  assert.deepEqual([...chat.retries.values()].at(-1)!.body, { attempt: 3, use_project_setup: true });
  await button(p, "Night shift").click();
  chat.set(member, failed);
  await retried(2);
});

test("says all the time that somebody works, and moves nothing for it", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  const manager = chat.manager();
  for (let i = 1; i <= 12; i++) chat.write(manager, `Note ${i}\n\nwith more lines`);
  chat.reply(manager, "Looking into it.");
  const p = await paired(fake);
  const reply = said(p, "Manager").first();
  await reply.locator(".message-body p:not(.message-text)").waitFor(); // Markdown is ready.
  assert.equal(await working(p).count(), 0);
  const before = await reply.boundingBox();
  chat.set(manager, { busy: true });
  await working(p).waitFor(); // Also after a first reply.
  const now = p.locator(".chat-now");
  const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000 - 5000).toISOString();
  for (const [change, text] of [
    [{ phase: "inference", phase_since: ago(0) }, "Thinking…"],
    [{ phase: "tools", phase_since: ago(3) }, "Using tools… 3 min"],
    [{ machine: { state: "offline", restartable: true, retryable: false } }, "Waiting for the Machine… 3 min"],
    [{ phase: "compacting", phase_since: ago(0) }, "Summarizing earlier work…"],
  ] as const) {
    chat.set(manager, change);
    await now.filter({ hasText: new RegExp("^" + text + "$") }).waitFor();
  }
  await shot(p, "manager-working");
  assert.deepEqual(await reply.boundingBox(), before);
  chat.set(manager, { phase: undefined, phase_since: undefined, machine: { state: "ready", restartable: true, retryable: false } });
  await working(p).waitFor();
  await conversation(p).evaluate((el) => (el.scrollTop = 0));
  assert.ok((await working(p).boundingBox())!.y > 500);
  chat.set(manager, { busy: true, stop: { reason: "paused", resume: true } });
  await working(p).waitFor({ state: "detached" });
  await p.getByText("Manager paused.").waitFor();
});

test("continues without a turn that nobody can settle, only after a question", async () => {
  const { fake, chat } = await two();
  const member = chat.add("pr-one", "Night shift");
  chat.set(member, { stuck: [{ turn: "run-own" }, { turn: "run-child", subagent: "Reader" }], stop: { reason: "checking", resume: true } });
  const p = await paired(fake, { path: `/projects/pr-one/members/${member.id}` });
  await p.getByText("It’s unclear how the last turn ended.").waitFor();
  assert.equal(await p.getByText("Checking how the last turn ended.").count(), 0); // Not both.
  assert.equal(await button(p, "Resume").count(), 0);
  const [checked] = await Promise.all([p.waitForResponse("**/resume"), button(p, "Check again").click()]);
  assert.ok(checked.ok());
  await model(p, "GPT-6.3 Astra").click();
  await option(p, "Claude Opus 5.6").click();
  await field(p).fill("Go on");
  await field(p).press("Enter");
  await p.getByText(/^The model can’t change yet\./).first().waitFor();
  assert.equal(await field(p).inputValue(), "Go on");

  const links = button(p, "Continue without it");
  await links.first().click();
  await p.getByRole("dialog", { name: "Continue without the last turn?" }).waitFor();
  await shot(p, "turn-stuck");
  await button(p, "Cancel").click();
  await p.getByRole("dialog").waitFor({ state: "detached" });
  assert.deepEqual(chat.abandoned, []);

  // It may still run. Then the answer is lost, and the notice of the change too.
  fake.silent = true;
  await links.first().click();
  await intercept(p, "POST", "**/abandon", (route) => route.fulfill({ status: 409, json: { code: "busy", message: "busy" } }), loseAnswer);
  await button(p, "Continue").click();
  await p.getByText("The turn may still be running. Try again in a moment.").first().waitFor();
  await button(p, "Continue").click();
  await p.getByText("Can’t reach your core. Try again.").first().waitFor();
  await button(p, "Continue").click();
  await p.getByRole("dialog").waitFor({ state: "detached" });
  assert.deepEqual(chat.abandoned, ["run-own", "run-own"]);
  await p.getByText("Continuing without the last turn. Its messages are sent again.").first().waitFor();

  await p.getByText("It’s unclear how the last turn of Reader ended.").waitFor();
  assert.equal(await links.count(), 1);
  await links.click();
  await p.getByRole("dialog", { name: "Continue without the last turn of Reader?" }).waitFor();
  await button(p, "Continue").click();
  await links.waitFor({ state: "detached" });
  assert.deepEqual(chat.abandoned, ["run-own", "run-own", "run-child"]);

  fake.silent = false;
  await field(p).press("Enter");
  await said(p, "Member").getByText(/through claude-opus-5-6/).waitFor();
});

test("says where somebody continued without a turn, also after a reload", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  chat.page = 4;
  const manager = chat.manager();
  const give = (turn: string, subagent?: string) => ({ turn, subagent });
  for (let i = 1; i <= 6; i++) chat.write(manager, "Note " + i);
  const [, second] = chat.messages.get(manager.id)!;
  chat.continued.set(manager.id, [{ ...give("run-old", "Reader"), after: second!.number, at: new Date().toISOString() }]);
  chat.set(manager, { stuck: [give("run-new")] });
  const p = await paired(fake);
  const line = p.locator(".chat-continued");
  const shown = () => p.locator(".conversation-column").evaluate((el) => [...el.children].map((x) => x.querySelector(".message-text")?.textContent ?? x.textContent));
  await p.getByText("Note 6").waitFor();
  assert.equal(await line.count(), 0);
  await button(p, "Continue without it").click();
  await button(p, "Continue").click();
  await line.waitFor();
  chat.reply(manager, "On it again.");
  await p.getByText("On it again.").waitFor();
  const now = (await shown()).slice(1);
  assert.deepEqual(now.slice(0, 5), ["Note 3", "Note 4", "Note 5", "Note 6", "Continued without this turn"]);
  assert.match(now[5]!, /^On it again\./);
  await shot(p, "turn-continued");

  await p.reload();
  await p.getByText("On it again.").waitFor();
  assert.equal(await line.count(), 1);
  await button(p, "Load earlier messages").click();
  await p.getByText("Note 1").waitFor();
  const all = await shown();
  assert.deepEqual(all.slice(0, 3), ["Note 1", "Note 2", "Continued without this turn of Reader"]);
  assert.equal(await line.count(), 2);
});

test("says so too in a conversation without messages, and above the first one", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  const reader = chat.add("pr-one", "Reader", { topic_since: "2027-01-02T07:00:00Z" });
  chat.set(reader, { stuck: [{ turn: "run-new" }] });
  const p = await paired(fake);
  await button(p, "Reader").click();
  await heading(p, "Reader");
  await button(p, "Continue without it").click();
  await button(p, "Continue").click();
  const line = p.locator(".chat-continued");
  await line.waitFor();
  assert.equal(chat.messages.get(reader.id)?.length ?? 0, 0);
  await p.reload();
  await line.waitFor();
  await shot(p, "turn-continued-first");
  chat.write(reader, "Hello Reader");
  await p.getByText("Hello Reader").waitFor();
  const shown = () => p.locator(".conversation-column").evaluate((el) => [...el.children].map((x) => x.querySelector(".message-text")?.textContent ?? x.textContent));
  assert.deepEqual(await shown(), ["Continued without this turn", "Hello Reader"]);
  await p.reload();
  await p.getByText("Hello Reader").waitFor();
  assert.deepEqual(await shown(), ["Continued without this turn", "Hello Reader"]);
});

test("keeps the topics in their order, and takes them off the list", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  const first = chat.add("pr-one", "First", { topic_since: "2027-01-02T07:00:00Z" });
  const third = chat.add("pr-one", "Third", { topic_since: "2027-01-02T07:00:00.5Z" });
  const second = chat.add("pr-one", "Second one", { topic_since: "2027-01-02T07:00:00.25Z" });
  const helper = chat.add("pr-one", "Helper");
  const names = () => p.locator(".topics li").allTextContents();
  const p = await paired(fake, { path: `/projects/pr-one/members/${second.id}` });
  await button(p, "Third").waitFor();
  assert.deepEqual(await names(), ["First", "Second one", "Third"]);
  chat.reply(third, "News");
  await dots(p).waitFor();
  chat.reply(helper, "I need you"); // It writes to the person, so it is a topic now.
  await button(p, "Helper").waitFor();
  assert.deepEqual(await names(), ["First", "Second one", "Third", "Helper"]);
  assert.equal(await button(p, "Crew").getAttribute("data-unread"), null);

  // One that is not open. The chat stays.
  await p.locator(".topics li", { hasText: "First" }).hover();
  await button(p, "Remove First from your topics").click();
  await button(p, "First").waitFor({ state: "detached" });
  assert.deepEqual(chat.removed, [first.id]);
  await heading(p, "Second one");
  assert.equal(await button(p, "Second one").getAttribute("aria-current"), "page");

  // The Manager takes off the open one. Nobody is thrown out.
  chat.set(second, { topic_since: undefined });
  await button(p, "Second one").waitFor({ state: "detached" });
  await heading(p, "Second one");
  assert.equal(await button(p, "Crew").getAttribute("aria-current"), "page");
  await field(p).fill("Back again");
  await field(p).press("Enter");
  await button(p, "Second one").waitFor();
  assert.deepEqual(await names(), ["Third", "Helper", "Second one"]);

  // The person takes off the open one, with the keyboard, and lands at the Manager.
  const remove = button(p, "Remove Second one from your topics");
  await button(p, "Second one").focus();
  await p.keyboard.press("Tab");
  assert.ok(await remove.evaluate((el) => el === document.activeElement && getComputedStyle(el).opacity !== "0"));
  await p.keyboard.press("Enter");
  await p.waitForURL(fake.origin + "/");
  await button(p, "Second one").waitFor({ state: "detached" });
  assert.ok(await button(p, "Helper").evaluate((el) => el === document.activeElement));

  // If it fails, the topic stays.
  await intercept(p, "DELETE", "**/topic", (route) => route.abort());
  await p.locator(".topics li", { hasText: "Helper" }).hover();
  await button(p, "Remove Helper from your topics").click();
  await p.getByText("Can’t reach your core. Try again.", { exact: true }).waitFor();
  assert.deepEqual(await names(), ["Third", "Helper"]);
  for (const name of ["Helper", "Third"]) {
    await button(p, `Remove ${name} from your topics`).focus();
    await p.keyboard.press("Enter");
    await button(p, name).waitFor({ state: "detached" });
  }
  // Without topics there is only "New topic".
  assert.equal(await p.getByText("Your topics").count(), 0);
  assert.ok(await button(p, "Crew").evaluate((el) => el === document.activeElement));
  await button(p, "New topic").click();
  await p.waitForURL("**/members/new");
  assert.equal(await button(p, "New topic").getAttribute("aria-current"), "page");
});

test("returns to the Manager when a member is gone", async () => {
  const { fake, chat } = await two();
  const gone = chat.add("pr-one", "Gone", { topic_since: "2027-01-02T07:00:00Z" });
  const p = await paired(fake, { path: `/projects/pr-one/members/${gone.id}` });
  await heading(p, "Gone");
  chat.members.set("pr-one", chat.members.get("pr-one")!.filter((member) => member !== gone));
  fake.changed("member", gone.id);
  await p.waitForURL(fake.origin + "/");
  await p.getByText("Start your work in Default").waitFor();
  await button(p, "Gone").waitFor({ state: "detached" });
});

test("shows topics on a phone, and marks the button that opens them", async () => {
  const { fake, chat } = await two();
  const long = "A very long topic about everything that we want to do before the release in spring";
  const topic = chat.add("pr-one", long, { topic_since: "2027-01-01T07:00:00Z" });
  for (let i = 2; i <= 30; i++) chat.add("pr-one", "Topic " + i, { topic_since: `2027-01-02T07:00:${i + 10}Z` });
  const p = await paired(fake, { viewport: phone });
  const open = button(p, "Open sidebar");
  const news = p.getByRole("img", { name: "Unread messages" });
  await open.waitFor();
  assert.equal(await news.count(), 0);
  chat.reply(topic, "News");
  await news.waitFor();
  await shot(p, "phone-news");
  await open.tap();
  const remove = button(p, `Remove ${long} from your topics`);
  const size = (await remove.boundingBox())!;
  assert.ok(size.width >= 44 && size.height >= 44);
  await shot(p, "phone-topics");
  await remove.tap();
  await button(p, long).waitFor({ state: "detached" });
  assert.equal(await p.locator(".topics li").count(), 29); // The drawer stays open.
  await button(p, "Topic 2").tap();
  await p.locator("aside").waitFor({ state: "hidden" });
  await p.locator(".workspace-title").getByText("Topic 2", { exact: true }).waitFor();
  assert.equal(await news.count(), 0);
  await open.tap();
  await button(p, "Remove Topic 2 from your topics").tap();
  await p.waitForURL(fake.origin + "/");
  await button(p, "Topic 2").waitFor({ state: "detached" });
});

test("shows the crew: who works, who does not, and who is archived", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  const p = await paired(fake, { path: "/projects/pr-one/crew" });
  await p.getByText("Nobody yet.").waitFor();
  await shot(p, "crew-empty");
  const ago = (hours: number) => new Date(Date.now() - hours * 3600_000).toISOString();
  chat.add("pr-one", "Fresh");
  chat.add("pr-one", "Yesterday", { last_active: ago(25), unread: 7 });
  chat.add("pr-one", "Earlier", { last_active: ago(2) });
  chat.add("pr-one", "Limited", { last_active: ago(1), busy: true, stop: { reason: "limit_reached", resume: false } });
  chat.add("pr-one", "Builder", { last_active: ago(0), busy: true });
  const old = chat.add("pr-one", "Old hand", { last_active: ago(24 * 20), archived: true });
  const part = (name: string) => p.getByRole("region", { name, exact: true }).locator("li");
  await part("Not working").nth(3).waitFor();
  assert.deepEqual(await part("Working").allTextContents(), ["Builder "]);
  assert.deepEqual(await part("Not working").allTextContents(), ["Limited 1 h", "Earlier 2 h", "Yesterday 1 day", "Fresh "]);
  assert.equal(await part("Archived").count(), 0);
  assert.equal(await dots(p).count(), 0);
  assert.equal(await button(p, "Crew").textContent(), "Crew");
  await button(p, "Show archived").click();
  assert.deepEqual(await part("Archived").allTextContents(), ["Old hand 2 weeks"]);
  await shot(p, "crew");

  // Opening one changes nothing, writing makes it a topic.
  await part("Archived").getByRole("button").click();
  await p.waitForURL(`**/pr-one/members/${old.id}`);
  await heading(p, "Old hand");
  assert.equal(await button(p, "Crew").getAttribute("aria-current"), "page");
  assert.equal(await p.locator(".topics").count(), 0);
  await shot(p, "crew-member");
  await field(p).fill("Come back");
  await field(p).press("Enter");
  await p.locator(".topics").getByText("Old hand").waitFor();
  assert.equal(old.archived, false);
  await p.goBack();
  await p.reload();
  await part("Working").nth(1).waitFor();
  await switchTo(p, "Default", "Second");
  await p.waitForURL(fake.origin + "/");
  assert.equal(await p.locator(".topics").count(), 0);
});

test("opens a member from a link in a message, and nothing unusual", async () => {
  const { fake, chat } = await two();
  const review = chat.add("pr-one", "Sign-in review", { archived: true });
  const other = chat.add("pr-two", "Elsewhere");
  const manager = chat.manager();
  const text = [
    `[the review](member:${review.id})`,
    `[me](member:${manager.id})`,
    "[nobody](member:mb-nobody)",
    `[elsewhere](member:${other.id})`,
    "[odd](member:x)",
    "[script](javascript:alert(1))",
    "[chat](irc://example.test/a)",
    `![picture](member:${review.id})`,
    "[local](http://localhost:3000/a)",
    "[mail](mailto:a@example.test)",
  ].join(" ");
  chat.reply(manager, text);
  const p = await paired(fake);
  const reply = said(p, "Manager");
  await reply.getByRole("link", { name: "the review" }).waitFor();
  assert.deepEqual(await reply.getByRole("link").allTextContents(), ["the review", "me", "local", "mail"]);
  assert.match((await reply.textContent())!, /me nobody elsewhere odd script chat picture local/);
  await shot(p, "member-link");
  await reply.getByRole("link", { name: "the review" }).click();
  await p.waitForURL(`**/pr-one/members/${review.id}`);
  await heading(p, "Sign-in review");
  assert.equal(p.context().pages().length, 1);
  assert.equal(await button(p, "Crew").getAttribute("aria-current"), "page");
  await p.goBack();
  await reply.waitFor();
  // Once it is deleted, its name is only text.
  chat.members.set("pr-one", [manager]);
  fake.changed("member", review.id);
  await reply.getByRole("link", { name: "the review" }).waitFor({ state: "detached" });
  assert.match((await reply.textContent())!, /the review/);
});

test("finds models, and asks for one if the saved one is not allowed", async () => {
  const { fake, chat } = await two();
  chat.accounts.push(fakeAccount("a-second", "claude", "Work", "work@example.test"));
  chat.models.set("a-second", undefined);
  chat.models.set("a-codex", []);
  const p = await paired(fake);
  await model(p, "").waitFor();
  await field(p).fill("Hello");
  await field(p).press("Enter");
  await p.getByText("Choose an available model to send a message.").first().waitFor();
  assert.equal(chat.sent.length, 0);
  // One account that fails does not hide the others.
  await button(p, "Reload models").waitFor();
  chat.models.set("a-second", [fakeModel("claude-haiku", "Haiku", { reasoning: ["low"] })]);
  await button(p, "Reload models").click();
  await option(p, "Haiku").waitFor();
  assert.ok((await p.locator(".model-provider").allTextContents()).includes("Claude · work@example.test"));
  const search = p.getByRole("combobox", { name: "Search models" });
  await search.fill("work haiku");
  assert.equal(await p.getByRole("option").count(), 1);
  await search.fill("nothing");
  await p.getByText("No models found").waitFor();
  await search.fill("");
  await button(p, "By account").click();
  assert.deepEqual(await p.getByRole("option").allTextContents(), ["Claude Opus 5.6", "Gemini 4 Neon", "Haiku"]);
  await search.press("ArrowDown");
  await search.press("Enter");
  await model(p, "").click();
  await field(p).waitFor();
});

test("fits a phone", async () => {
  const { fake } = await two();
  const p = await paired(fake, { viewport: phone });
  await model(p, "GPT-6.3 Astra").waitFor();
  assert.ok(await p.locator(".prompt-hint").isVisible());
  assert.ok(!(await p.locator(".prompt-hint kbd").isVisible())); // There is no such key.
  await field(p).fill("Plan the next release");
  await p.getByLabel("Attach files").setInputFiles(notes);
  await button(p, "Send message").click();
  await said(p, "Manager").waitFor();
  await shot(p, "manager-phone");
  await button(p, "Composer settings").click();
  await p.getByRole("combobox", { name: "Search models" }).waitFor();
  await shot(p, "manager-picker-phone");
});

test("trims a long conversation to the newest 100 messages when leaving", async () => {
  const { fake, chat } = await two();
  chat.auto = false;
  chat.page = 60;
  const manager = chat.manager();
  for (let i = 1; i <= 120; i++) chat.write(manager, `Note ${i}`);

  const p = await paired(fake);
  await p.getByText("Note 120", { exact: true }).waitFor();
  assert.equal(await said(p, "You").count(), 60);

  await conversation(p).evaluate((el) => (el.scrollTop = 0));
  await button(p, "Load earlier messages").click();
  await p.getByText("Note 1", { exact: true }).waitFor();
  assert.equal(await said(p, "You").count(), 120);
  assert.equal(await button(p, "Load earlier messages").count(), 0);

  // Leaving trims the kept messages to the newest 100 and keeps earlier history reachable.
  await button(p, "New topic").click();
  await heading(p, "What do you want to work on together?");
  await button(p, "Manager").click();
  await p.getByText("Note 120", { exact: true }).waitFor();
  assert.equal(await said(p, "You").count(), 100);
  assert.equal(await p.getByText("Note 20", { exact: true }).count(), 0);
  await p.getByText("Note 21", { exact: true }).waitFor();

  await conversation(p).evaluate((el) => (el.scrollTop = 0));
  await button(p, "Load earlier messages").click();
  await p.getByText("Note 1", { exact: true }).waitFor();
  assert.equal(await said(p, "You").count(), 120);
  assert.equal(await button(p, "Load earlier messages").count(), 0);
});

test("keeps the reader place across layout when prepending full pages of short or tall messages", async () => {
  const settle = (p: Page) =>
    p.evaluate(
      () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() =>
            requestAnimationFrame(() =>
              requestAnimationFrame(() =>
                requestAnimationFrame(() => setTimeout(resolve, 150)),
              ),
            ),
          ),
        ),
    );

  // Page 1 (oldest 50): 7-line tall messages; Page 2 (middle 50): 1-line short messages; Page 3 (newest 50): 1-line messages.
  const { fake, chat } = await two();
  chat.auto = false;
  chat.page = 50;
  const manager = chat.manager();
  const sevenLines = (i: number) => Array.from({ length: 7 }, (_, l) => `Tall ${i} line ${l + 1}`).join("\n");
  for (let i = 1; i <= 50; i++) chat.write(manager, sevenLines(i));
  for (let i = 51; i <= 150; i++) chat.write(manager, `Short ${i}`);

  const p = await paired(fake);
  await p.getByText("Short 150", { exact: true }).waitFor();
  assert.equal(await said(p, "You").count(), 50);

  // Prepend 50 one-line messages and check the previous first message after layout settles.
  await conversation(p).evaluate((el) => (el.scrollTop = 0));
  await settle(p);
  const firstShort = p.getByText("Short 101", { exact: true });
  const beforeShort = (await firstShort.boundingBox())!.y;
  await button(p, "Load earlier messages").click();
  await p.getByText("Short 51", { exact: true }).waitFor();
  await settle(p);
  const afterShort = (await firstShort.boundingBox())!.y;
  assert.ok(Math.abs(afterShort - beforeShort) < 2, `short page jumped: ${beforeShort} -> ${afterShort}`);

  // Scroll to top, prepend 50 seven-line messages, and check the previous first message after layout settles.
  await conversation(p).evaluate((el) => (el.scrollTop = 0));
  await settle(p);
  const firstMid = p.getByText("Short 51", { exact: true });
  const beforeTall = (await firstMid.boundingBox())!.y;
  await button(p, "Load earlier messages").click();
  await p.getByText("Tall 50 line 1", { exact: false }).waitFor();
  await settle(p);
  const afterTall = (await firstMid.boundingBox())!.y;
  assert.ok(Math.abs(afterTall - beforeTall) < 2, `tall page jumped: ${beforeTall} -> ${afterTall}`);
  assert.equal(await said(p, "You").count(), 150);
  assert.equal(await button(p, "Load earlier messages").count(), 0);
});
