import assert from "node:assert/strict";
import { test, type TestContext } from "node:test";
import type { WebSocketRoute } from "playwright-core";
import { button, desktop, intercept, journeys, phone, shot } from "../../journeys/browser.ts";
import { fakeProject } from "../../journeys/fake.ts";
import { fakeChat } from "../../journeys/chat.ts";
import type { Terminal, TerminalOpen, TerminalResize } from "../api/generated.ts";

const { fake: start, paired } = journeys();
const manager = "/v1/projects/pr-one/members/mb-managerone";

// Stand in for a PTY. Keep binary input separate from the control frames,
// and let the test choose when (or whether) to send ready.
function peer(ws: WebSocketRoute) {
  const shell = {
    open: undefined as TerminalOpen | undefined,
    sizes: [] as TerminalResize[],
    input: "",
    closed: false,
    output: (text: string) => ws.send(Buffer.from(text)),
    ready: (id: string) => ws.send(JSON.stringify({ type: "ready", id })),
    exit: () => ws.send(JSON.stringify({ type: "exit" })),
    disconnect: (reason: string) => ws.close({ code: 1000, reason }),
  };
  ws.onClose(() => { shell.closed = true; });
  ws.onMessage((data) => {
    if (typeof data !== "string") shell.input += data.toString();
    else if (!shell.open) shell.open = JSON.parse(data);
    else shell.sizes.push(JSON.parse(data));
  });
  return shell;
}

async function workspace(t: TestContext, items: Terminal[] = [], viewport = desktop) {
  const fake = await start();
  fake.projects = [fakeProject("pr-one", "Acorn")];
  fakeChat(fake);
  fake.routes.set(`GET ${manager}/ports`, () => []);
  fake.routes.set(`GET ${manager}/terminals`, () => items);
  const p = await paired(fake, { viewport });
  await button(p, "Open right pane").waitFor();
  const peers: ReturnType<typeof peer>[] = [];
  await p.routeWebSocket("**" + manager + "/terminal", (ws) => { peers.push(peer(ws)); });
  async function opened(index: number, id?: string) {
    await t.waitFor(() => assert.ok(peers[index]?.open), { timeout: 10_000 });
    const { cols, rows, id: actual } = peers[index].open!;
    assert.equal(actual, id);
    assert.ok(cols > 5 && rows > 5);
    return peers[index];
  }
  const output = (text: string) => p.locator(".term-session:visible .xterm-rows").filter({ hasText: text }).waitFor();
  const focused = () => p.waitForFunction(() => document.activeElement?.matches(".xterm-helper-textarea"));
  return { fake, p, peers, opened, output, focused };
}

test("fits before open, waits for ready, restores focus and preserves shells", async (t) => {
  const { fake, p, peers, opened, focused, output } = await workspace(t);
  const deleted: string[] = [];
  for (const id of ["one", "two"]) fake.routes.set(`DELETE ${manager}/terminals/${id}`, () => {
    deleted.push(id);
    return {};
  });
  await p.keyboard.press("Control+j");
  const first = await opened(0);
  await p.locator(".xterm-helper-textarea").focus();
  await p.keyboard.type("too soon");
  await p.setViewportSize({ ...desktop, height: 560 });
  // A viewport change returns before the browser delivers ResizeObserver.
  // Wait on a rendered frame rather than the test runner's one-second poll.
  await p.waitForFunction(rows => {
    const count = document.querySelectorAll(".xterm-rows > div").length;
    return count > 0 && count < rows;
  }, first.open!.rows);
  assert.equal(first.sizes.length, 0);
  first.ready("one");
  await focused();
  await t.waitFor(() => assert.ok(first.sizes.at(-1)!.rows < first.open!.rows), { timeout: 10_000 });
  assert.equal(first.sizes[0].type, "resize");
  assert.equal(first.input, "");
  const short = first.sizes.at(-1)!.rows;
  await p.setViewportSize(desktop);
  await t.waitFor(() => assert.ok(first.sizes.at(-1)!.rows > short), { timeout: 10_000 });
  await p.keyboard.type("echo ok");
  await p.keyboard.press("Enter");
  await t.waitFor(() => assert.equal(first.input, "echo ok\r"));
  first.output("\x1b[32m~/acorn\x1b[0m $ echo ok\r\nok\r\n\x1b[32m~/acorn\x1b[0m $ sleep 30");
  await output("sleep 30");
  await shot(p, "terminal");

  await p.keyboard.press("Control+Shift+B");
  await p.getByRole("tab", { name: "Terminal" }).click();
  await focused();
  await p.keyboard.press("Control+c");
  await t.waitFor(() => assert.equal(first.input, "echo ok\r\x03"));
  await p.getByRole("tab", { name: "Browser" }).click();
  await button(p, "Close Browser").click();
  await focused();
  await button(p, "Profile, Test User").click();
  await p.getByRole("menuitem", { name: "Settings" }).click();
  await p.getByRole("dialog", { name: "Account settings" }).waitFor();
  first.output("\r\nStill here");
  await p.keyboard.press("Escape");
  await output("Still here");
  assert.equal(peers.length, 1);
  assert.ok(!first.closed);

  await button(p, "New terminal").click();
  const second = await opened(1);
  await button(p, "Shell").click();
  second.ready("two");
  second.output("other shell");
  await p.keyboard.type("first");
  await t.waitFor(() => assert.equal(first.input, "echo ok\r\x03first"));
  await button(p, "Shell 2").click();
  await output("other shell");
  await button(p, "Close Shell 2").click();
  await focused();
  await t.waitFor(() => assert.ok(second.closed));
  assert.deepEqual(deleted, ["two"]);
  await button(p, "Close right pane").click();
  await t.waitFor(() => assert.ok(first.closed));
  assert.deepEqual(deleted, ["two"]);
  fake.routes.set(`GET ${manager}/terminals`, () => [{ id: "one", attached: false }]);
  await button(p, "Open right pane").click();
  const resumed = await opened(2, "one");
  resumed.ready("one");
  await focused();
  await button(p, "Close Shell").click();
  await button(p, "Close Terminal").waitFor({ state: "hidden" });
  assert.deepEqual(deleted, ["two", "one"]);
});

test("prefers previous, then free; explicit takeover and manual reconnect", async (t) => {
  const items = [{ id: "busy", attached: true }, { id: "free", attached: false }];
  const { p, peers, opened, focused } = await workspace(t, items, phone);
  const deletes: string[] = [];
  p.on("request", (r) => { if (r.method() === "DELETE") deletes.push(r.url()); });
  await p.keyboard.press("Control+j");
  const first = await opened(0, "free");
  first.ready("free");
  await focused();
  await button(p, "Shell").click();
  await button(p, "Take over").waitFor();
  await shot(p, "terminal-phone");
  assert.equal(peers.length, 1);
  await p.keyboard.press("Escape");
  await t.waitFor(() => assert.ok(first.closed));
  await button(p, "Open right pane").click();
  await button(p, "Take over").click();
  const busy = await opened(1, "busy");
  busy.ready("busy");
  await focused();
  await busy.disconnect("detached");
  await button(p, "Take over").click();
  const again = await opened(2, "busy");
  again.ready("busy");
  await focused();
  await again.disconnect("reassigned");
  await button(p, "Reconnect").waitFor();
  await shot(p, "terminal-disconnected");
  await button(p, "Reconnect").click();
  const last = await opened(3, "busy");
  last.ready("busy");
  await focused();
  last.exit();
  const free = await opened(4, "free");
  free.ready("free");
  await focused();
  await button(p, "Close Terminal").click();
  await t.waitFor(() => assert.ok(free.closed));
  assert.deepEqual(deletes, []);
  await button(p, "Open right pane").waitFor();
});

test("recovers an offline listing and reconnects only a free shell after a lost connection", async (t) => {
  const item = { id: "same", attached: false };
  const { p, opened, peers, focused } = await workspace(t, [item]);
  await p.clock.install();
  await intercept(p, "GET", `**${manager}/terminals`, (r) => r.fulfill({
    status: 503, json: { code: "offline", message: "The computer is offline." },
  }));
  await p.keyboard.press("Control+j");
  await p.getByText("The computer is offline.").waitFor();
  await p.clock.fastForward(4000);
  const first = await opened(0, item.id);
  first.ready(item.id);
  await focused();
  await first.disconnect("");
  await button(p, "Reconnect").waitFor();
  await p.clock.fastForward(4000);
  const next = await opened(1, item.id);
  next.ready(item.id);
  await focused();

  item.attached = true;
  await next.disconnect("disconnected");
  await button(p, "Reconnect").waitFor();
  await p.clock.fastForward(4000);
  await button(p, "Take over").waitFor();
  await p.clock.fastForward(10_000);
  assert.equal(peers.length, 2);
});

test("a sleeping Machine can take longer than 30s to open; a gone shell closes its tab", async (t) => {
  const { p, opened, peers, focused } = await workspace(t);
  await p.clock.install();
  await intercept(p, "GET", `**${manager}/terminals`, (r) => r.fulfill({
    status: 503, json: { code: "busy", message: "The project is still starting." },
  }));
  await p.keyboard.press("Control+j");
  await p.getByText("The project is still starting.").waitFor();
  assert.equal(peers.length, 0);
  await button(p, "Try again").click();
  const waiting = await opened(0);
  await p.clock.fastForward(31_000);
  await p.getByText("Connecting…").waitFor();
  await shot(p, "terminal-sleeping");
  await waiting.disconnect("busy");
  await p.getByText("The machine is starting. Try again shortly.").waitFor();
  await p.clock.fastForward(4000);
  const timedOut = await opened(1);
  await p.clock.fastForward(91_000);
  await button(p, "Reconnect").waitFor();
  await p.clock.fastForward(10_000);
  assert.equal(peers.length, 2); // A new shell may have started before its reply was lost.
  await button(p, "Reconnect").click();
  await t.waitFor(() => assert.ok(timedOut.closed));
  const awake = await opened(2);
  awake.ready("awake");
  await focused();
  await awake.disconnect("gone");
  await button(p, "Open right pane").waitFor();
});

test("displays binary output with 5,000 lines of scrollback", async (t) => {
  const { p, opened, output, focused } = await workspace(t, [], phone);
  await p.keyboard.press("Control+j");
  const shell = await opened(0);
  shell.ready("one");
  await focused();
  await p.evaluate(() => document.fonts.ready);
  await t.waitFor(() => assert.ok(shell.sizes.length));
  const rows = shell.sizes.at(-1)!.rows;
  const count = 5100 + rows;
  shell.output(Array.from({ length: count }, (_, i) => `row-${i} ✔`).join("\r\n"));
  await output(`row-${count - 1} ✔`);
  await p.keyboard.press("Shift+PageUp");
  await output("row-5099 ✔");
  await p.keyboard.down("Shift");
  for (let lines = 5000; lines > 0; lines -= rows - 1) await p.keyboard.press("PageUp");
  await p.keyboard.up("Shift");
  await output("row-100 ✔");
  assert.match(await p.locator(".xterm-rows").innerText(), /^row-100 ✔/);
});

test("treats output as text; both plain and OSC 8 links open only in a new Browser tab", async (t) => {
  const { fake, p, opened, output, focused } = await workspace(t);
  const requests: string[] = [];
  await p.context().route((url) => url.origin !== fake.origin, async (r) => {
    requests.push(r.request().url());
    await r.fulfill({ contentType: "text/html", body: "Docs" });
  });
  await p.evaluate(() => {
    const forbidden = () => { throw new Error("terminal invoked a browser action"); };
    window.alert = forbidden;
    window.open = forbidden;
    window.confirm = forbidden;
    Object.defineProperty(navigator, "clipboard", { value: {
      write: forbidden, read: forbidden, writeText: forbidden, readText: forbidden,
    } });
  });
  await p.keyboard.press("Control+j");
  const shell = await opened(0);
  shell.ready("one");
  await focused();
  const link = (url: string, label: string) => `\x1b]8;;${url}\x07${label}\x1b]8;;\x07`;
  shell.output([
    "\x1b]52;c;YmFk\x07\x1b]52;c;?\x07<img src=x onerror=alert(1)>",
    link("javascript:alert(1)", "Unsafe"),
    link("https://me:password@example.test", "With credentials"),
    link("https://example.test/one", "Read more"),
    "https://example.test/two",
  ].join("\r\n"));
  await output("https://example.test/two");
  assert.equal(await p.locator(".xterm img").count(), 0);
  assert.equal(shell.input, "");
  const click = async (text: string) => {
    await p.locator(".xterm-screen").hover();
    await p.locator(".xterm-rows > div").filter({ hasText: text }).click({ force: true, position: { x: 14, y: 8 } });
  };
  await click("Unsafe");
  await click("With credentials");
  assert.equal(await p.locator("iframe").count(), 0);
  assert.deepEqual(requests, []);
  await click("Read more");
  await p.locator("iframe:visible").contentFrame().getByText("Docs").waitFor();
  await p.getByRole("tab", { name: "Terminal" }).click();
  await click("https://example.test/two");
  await p.locator('iframe[src$="/two"]').contentFrame().getByText("Docs").waitFor();
  assert.equal(await p.locator("iframe").count(), 2);
  assert.equal(p.context().pages().length, 1);
  assert.deepEqual(requests, ["https://example.test/one", "https://example.test/two"]);
});
