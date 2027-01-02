import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page } from "playwright-core";
import { button, journeys, phone, shot } from "../../journeys/browser.ts";
import { fakeProject } from "../../journeys/fake.ts";
import { fakeChat } from "../../journeys/chat.ts";

const { fake: start, paired } = journeys();
const project = fakeProject("pr-one", "Design");
const path = (id: string) => `/projects/${project.id}/members/${id}`;

// Like moving through chat history, independent of how the sidebar groups members.
async function go(p: Page, id?: string) {
  await p.evaluate((route) => {
    history.pushState(null, "", route);
    dispatchEvent(new PopStateEvent("popstate"));
  }, id ? path(id) : "/");
}

test("a localhost link opens on the sender’s Machine; keep recent input but not a frame per chat", async () => {
  const fake = await start();
  fake.projects = [project];
  const chat = fakeChat(fake);
  const members = [chat.manager(), chat.add(project.id, "Writer"), chat.add(project.id, "Editor")];
  fake.previews = "https://*.preview.example.test";
  const opened: string[] = [];
  for (const member of members) {
    const { id } = member;
    chat.reply(member, "[Open draft](http://localhost:3000/draft?q=2#note) and [docs](https://docs.example.test/)");
    fake.routes.set(`POST /v1${path(id)}/previews`, () => {
      opened.push(id);
      return { origin: `https://${id}.preview.example.test`, ticket: "single" };
    });
  }
  const p = await paired(fake);
  await p.route("https://*.preview.example.test/**", route => {
    if (route.request().method() === "POST") return route.fulfill({ status: 204, headers: {
      "Access-Control-Allow-Origin": fake.origin, "Access-Control-Allow-Credentials": "true",
    } });
    return route.fulfill({ contentType: "text/html", body: '<input aria-label="Note">' });
  });
  const link = p.getByRole("link", { name: "Open draft" });
  const frame = p.locator("iframe:visible");
  const note = frame.contentFrame().getByLabel("Note");
  const [manager, writer, editor] = members;
  async function visit(id: string) {
    await button(p, "Open right pane").waitFor();
    await link.click();
    await note.waitFor();
    assert.equal(await frame.getAttribute("src"), `https://${id}.preview.example.test/draft?q=2#note`);
    assert.equal(await p.getByRole("link", { name: "docs" }).getAttribute("target"), "_blank");
  }
  await visit(manager.id);
  await note.fill("unsaved");
  await go(p, writer.id);
  await visit(writer.id);
  await go(p);
  assert.equal(await note.inputValue(), "unsaved");
  await button(p, "Close right pane").click();
  await go(p, writer.id);
  await note.waitFor();
  await go(p, editor.id);
  await visit(editor.id);
  assert.ok(await p.locator("iframe").count() <= 2);
  await go(p);
  await button(p, "Open right pane").click();
  await note.waitFor();
  assert.deepEqual(opened, [manager.id, writer.id, editor.id, manager.id]);
  assert.equal(p.context().pages().length, 1);
});

test("a restored tab waits for the person before waking a sleeping Machine, even for an archived member", async () => {
  const fake = await start();
  fake.projects = [project];
  const chat = fakeChat(fake);
  const member = chat.add(project.id, "Writer");
  let requests = 0;
  fake.routes.set(`GET /v1${path(member.id)}/ports`, () => {
    requests++;
    return [{ port: 3000 }];
  });
  const p = await paired(fake, { path: path(member.id), viewport: phone });
  await button(p, "Open right pane").click();
  await button(p, "Browser").click();
  await button(p, "localhost:3000").waitFor();
  await go(p);
  await button(p, "Open right pane").waitFor();
  chat.set(member, { archived: true, machine: { ...member.machine, state: "offline", idle: true } });
  await go(p, member.id);
  await p.locator("#right").getByText(/archived/).waitFor();
  await p.locator("#right").getByText(/asleep/).waitFor();
  await shot(p, "pane-asleep-phone");
  assert.equal(requests, 1);
  await button(p, "Wake Machine").click();
  await button(p, "localhost:3000").waitFor();
  assert.equal(requests, 2);
  chat.set(member, { machine: { state: "starting", retryable: false, restartable: false } });
  await p.locator("#right").getByText(/Setting up/).waitFor();
  chat.set(member, { machine: { ...member.machine, reason: "The setup script failed." } });
  await p.locator("#right").getByText(/setup script failed/).waitFor();
  assert.equal(requests, 2);
});

test("detaches the shell when leaving and returns to the selected one on that member, not the Manager", async (t) => {
  const fake = await start();
  fake.projects = [project];
  const member = fakeChat(fake).add(project.id, "Writer");
  const api = `/v1${path(member.id)}`;
  fake.routes.set(`GET ${api}/terminals`, () => [{ id: "one" }, { id: "two" }]);
  const p = await paired(fake, { path: path(member.id) });
  const opened: string[] = [];
  let closed = 0;
  await p.routeWebSocket("**" + api + "/terminal", ws => {
    ws.onClose(() => { closed++; });
    ws.onMessage((data) => {
      if (typeof data !== "string") return;
      const { id } = JSON.parse(data);
      if (id) {
        opened.push(id);
        ws.send(JSON.stringify({ type: "ready", id }));
      }
    });
  });
  await button(p, "Open right pane").click();
  await button(p, "Terminal").click();
  await t.waitFor(() => assert.deepEqual(opened, ["one"]), { timeout: 10_000 });
  await button(p, "Shell 2").click();
  await t.waitFor(() => assert.deepEqual(opened, ["one", "two"]), { timeout: 10_000 });
  await go(p);
  await button(p, "Open right pane").waitFor();
  await t.waitFor(() => assert.equal(closed, 2), { timeout: 10_000 });
  await go(p, member.id);
  await t.waitFor(() => assert.deepEqual(opened, ["one", "two", "two"]), { timeout: 10_000 });
});
