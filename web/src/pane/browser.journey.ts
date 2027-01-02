import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page } from "playwright-core";
import { button, desktop, intercept, journeys, phone, shot } from "../../journeys/browser.ts";
import { Failure, fakeProject } from "../../journeys/fake.ts";
import { fakeChat } from "../../journeys/chat.ts";

const { fake: start, paired } = journeys();
const manager = "/v1/projects/pr-one/members/mb-managerone";
const origin = "https://p-demo.preview.example.test";
const exchange = origin + "/.well-known/projects-preview";
const external = "https://docs.example.test";

async function open(viewport = desktop, replies: number[] = []) {
  const fake = await start();
  fake.projects = [fakeProject("pr-one", "Design")];
  fakeChat(fake);
  fake.previews = "https://*.preview.example.test";
  fake.routes.set(`GET ${manager}/ports`, () => [{ port: 5173, process: "vite" }, { port: 8080 }]);
  let issued = 0;
  fake.routes.set(`POST ${manager}/previews`, () => ({ origin: origin + ":443", ticket: `ticket-${++issued}` }));
  const page = await paired(fake, { viewport });
  const ports: unknown[] = [];
  const tickets: string[] = [];
  const pages: string[] = [];
  page.on("request", (req) => {
    if (req.url() === fake.origin + manager + "/previews") ports.push(req.postDataJSON());
  });
  await page.context().routeWebSocket("**", (ws) => {
    assert.equal(ws.url(), "wss://p-demo.preview.example.test/socket");
    ws.onMessage((msg) => ws.send(msg === "run" ? "App ready" : "Socket ready"));
  });
  // Intercept the popup as well as the embedded pages. Only the fake is real.
  await page.context().route((url) => url.origin !== fake.origin, async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (req.url() === exchange) {
      assert.equal(req.method(), "POST");
      assert.equal(req.headers().origin, fake.origin);
      tickets.push(req.postData()!);
      const status = replies.shift() ?? 204;
      return route.fulfill({ status, headers: {
        "Access-Control-Allow-Origin": fake.origin,
        "Access-Control-Allow-Credentials": "true",
        ...(status === 307 && { Location: origin + "/redirect" }),
      } });
    }
    if (req.resourceType() !== "document") return route.abort();
    assert.equal(req.headers().referer, undefined);
    pages.push(url.href);
    await route.fulfill({
      contentType: "text/html",
      body: `<style>body {font: 16px system-ui; margin: 40px; color: #233437; background: #e6f4f1}</style>
        <h1>${url.origin === origin ? "Preview" : "Docs"}</h1><input aria-label="Draft">
        <p><button>Run</button> <output></output></p>
        <script>
          if (location.origin === "${origin}") {
            const ws = new WebSocket("/socket");
            ws.onopen = () => ws.send("hello");
            ws.onmessage = event => document.querySelector("output").textContent = event.data;
            document.querySelector("button").onclick = () => ws.send("run");
          }
        </script>`,
    });
  });
  await button(page, "Open right pane").click();
  await button(page, "Browser").click();
  await button(page, "localhost:5173 vite").waitFor();
  return { page, ports, tickets, pages, fake };
}

async function visit(page: Page, address: string) {
  const input = page.getByRole("textbox", { name: "Address" });
  await input.fill(address);
  await input.press("Enter");
}

test("lists ports and keeps a sandboxed preview alive across tabs, with its own toolbar history", async () => {
  const { page, ports, tickets, pages, fake } = await open({ width: 1440, height: 1080 });
  const iframe = page.locator("iframe:visible");
  const draft = iframe.contentFrame().getByLabel("Draft");
  await shot(page, "pane-ports");
  await button(page, "Close right pane").click();
  fake.routes.set(`GET ${manager}/ports`, () => [{ port: 5173, process: "vite" }, { port: 8000, process: "python" }]);
  await button(page, "Open right pane").click();
  await button(page, "localhost:8000 python").waitFor();
  await button(page, "localhost:5173 vite").click();
  await iframe.contentFrame().getByText("Socket ready").waitFor();
  await iframe.contentFrame().getByRole("button", { name: "Run" }).press("Enter");
  await iframe.contentFrame().getByText("App ready").waitFor();
  await draft.fill("unsaved");
  assert.deepEqual(ports, [{ port: 5173 }]);
  assert.deepEqual(tickets, ["ticket-1"]);
  assert.deepEqual(pages, [origin + "/"]);
  assert.equal(await iframe.getAttribute("sandbox"), "allow-scripts allow-forms allow-popups allow-same-origin allow-downloads");
  assert.equal(await iframe.getAttribute("referrerpolicy"), "no-referrer");
  await button(page, "Phone size").click();
  const box = await iframe.boundingBox();
  assert.equal(box?.width, 390);
  assert.equal(box?.height, 844);
  await shot(page, "pane-preview-phone-size");
  await button(page, "Phone size").click();
  assert.ok((await iframe.boundingBox())!.width > 390);

  await button(page, "Open another tab").click();
  await page.getByRole("menuitem", { name: "Browser" }).click();
  await visit(page, "docs.example.test/page");
  await iframe.contentFrame().getByText("Docs").waitFor();
  assert.deepEqual(pages, [origin + "/", external + "/page"]);
  assert.equal(await button(page, "Back").isDisabled(), true);
  const opened = page.waitForEvent("popup");
  await button(page, "Open in your browser").click();
  const popup = await opened;
  await popup.waitForURL(external + "/page");
  assert.equal(await popup.evaluate(() => window.opener), null);
  await popup.close();

  await page.getByRole("tab", { name: "localhost:5173" }).click();
  assert.equal(await draft.inputValue(), "unsaved");
  await button(page, "Reload").click();
  assert.equal(await draft.inputValue(), "");
  assert.deepEqual(tickets, ["ticket-1", "ticket-2"]);
  await visit(page, "docs.example.test/other");
  await iframe.contentFrame().getByText("Docs").waitFor();
  await button(page, "Back").click();
  await iframe.contentFrame().getByText("Preview").waitFor();
  await button(page, "Forward").click();
  await iframe.contentFrame().getByText("Docs").waitFor();
  assert.equal(await button(page, "Forward").isDisabled(), true);
  assert.deepEqual(tickets, ["ticket-1", "ticket-2", "ticket-3"]);
});

test("phone: refuses unsafe input and loads the requested path only after a successful exchange", async () => {
  const { page, tickets, pages, ports } = await open(phone, [403, 307, 200, 204]);
  await visit(page, "https://127.0.0.1:8080");
  await page.getByText("Enter a localhost port or HTTPS address.").first().waitFor();
  await button(page, "Dismiss").click();
  await intercept(page, "POST", "**" + manager + "/previews", (route) => route.fulfill({
    status: 503, json: { code: "unavailable", message: "previews are unavailable without HTTPS" },
  }));
  const path = "//other.example/path%2Fname?x=3#part";
  await visit(page, "8080" + path);
  await page.getByText(/^Previews are unavailable/).waitFor();
  await intercept(page, "POST", "**" + manager + "/previews", (route) => route.fulfill({
    status: 429, json: { code: "busy", message: "The project is still being set up. Try again shortly." },
  }));
  await button(page, "Try again").click();
  await page.getByText("The project is still being set up. Try again shortly.").waitFor();
  assert.deepEqual(tickets, []);
  for (let i = 1; i <= 3; i++) {
    await button(page, "Try again").click();
    await page.getByText("Couldn’t connect to this preview.").waitFor();
    assert.equal(tickets.length, i);
    assert.equal(await page.locator("iframe").count(), 0);
    assert.deepEqual(pages, []);
  }
  await shot(page, "pane-preview-retry");
  await button(page, "Try again").click();
  const iframe = page.locator("iframe");
  await iframe.contentFrame().getByText("Preview").waitFor();
  assert.equal(await iframe.getAttribute("src"), origin + path);
  assert.deepEqual(tickets, ["ticket-1", "ticket-2", "ticket-3", "ticket-4"]);
  assert.deepEqual(ports, Array(6).fill({ port: 8080 }));
  await shot(page, "pane-preview-phone");
});

test("reads the ports only when somebody asks, so that the Machine can fall asleep", async () => {
  const fake = await start();
  fake.projects = [fakeProject("pr-one", "Design")];
  fakeChat(fake);
  let reads = 0;
  fake.routes.set(`GET ${manager}/ports`, () => {
    if (++reads === 1) throw new Failure("busy"); // Being set up. This is worth another try.
    return [{ port: 5173, process: "vite" }];
  });
  const page = await paired(fake, { viewport: desktop });
  await page.clock.install();
  await button(page, "Open right pane").click();
  assert.equal(reads, 0);
  await button(page, "Browser").click();
  await page.locator(".pane-hint").filter({ hasText: /\S/ }).waitFor();
  while (reads < 2) await page.clock.runFor(1000);
  await button(page, "localhost:5173 vite").waitFor();
  await page.getByText(/^Checked at \d/).waitFor();
  for (let i = 0; i < 20; i++) {
    fake.changed("project", "pr-one");
    await page.clock.runFor(60_000);
  }
  assert.equal(reads, 2);
  await button(page, "Reload").click();
  while (reads < 3) await page.clock.runFor(100);
  assert.equal(reads, 3);
});

test("waits on the main origin for a first certificate, then opens the preview once", async () => {
  const { page, ports, tickets, pages } = await open();
  await page.clock.install();
  await intercept(page, "POST", "**" + manager + "/previews", (route) => route.fulfill({
    status: 202, json: { preparing: "first" },
  }));
  await button(page, "localhost:5173 vite").click();
  await page.getByText("Preparing a secure address…").waitFor();
  assert.deepEqual(tickets, []);
  assert.deepEqual(pages, []);
  await page.clock.fastForward(92_000);
  await page.locator("iframe:visible").contentFrame().getByText("Socket ready").waitFor();
  assert.deepEqual(ports, [{ port: 5173 }, { port: 5173, preparing: "first" }]);
  assert.deepEqual(tickets, ["ticket-1"]);
  assert.deepEqual(pages, [origin + "/"]);
});
