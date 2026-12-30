import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page } from "playwright-core";
import { button, heading, journeys, phone, shot } from "../../journeys/browser.ts";

const { fake: start, page, paired } = journeys();
const field = (p: Page) => p.getByLabel("Pairing key", { exact: true });
const shown = (p: Page) => button(p, "Profile, Test User").waitFor();

test("pairs with a pasted key", async () => {
  const fake = await start();
  const p = await page();
  await p.goto(fake.origin);
  await heading(p, "Welcome to Projects");
  assert.equal(p.url(), fake.origin + "/pair");
  assert.equal(await field(p).getAttribute("type"), "password");
  assert.equal(await field(p).evaluate((el: HTMLElement) => el.offsetHeight), 48);
  assert.ok(await button(p, "Connect").isDisabled());
  assert.match(await p.getByLabel("Device name").inputValue(), /Chrome$/);
  await shot(p, "pair");

  // Showing the key keeps the cursor and the text.
  await field(p).fill("pk_TEST");
  await button(p, "Show key").click();
  assert.equal(await field(p).getAttribute("type"), "text");
  await field(p).evaluate((el: HTMLInputElement) => el.setSelectionRange(3, 5));
  await field(p).pressSequentially("AB");
  assert.equal(await field(p).inputValue(), "pk_ABST");
  await button(p, "Hide key").click();
  assert.equal(await field(p).getAttribute("type"), "password");

  // An incomplete key is not sent, and a wrong one is not sent twice.
  let tries = 0;
  p.on("request", (r) => r.url().endsWith("/api/pair") && tries++);
  await button(p, "Connect").click();
  await p.getByText("Paste the complete pairing key or pairing link.").first().waitFor();
  assert.equal(tries, 0);
  await field(p).fill("pk_" + "A".repeat(32));
  await button(p, "Connect").click();
  await p.getByText("That key is invalid or expired.").first().waitFor();
  await p.locator('input.pairing-key[aria-invalid="true"]').waitFor();
  await shot(p, "pair-refused");
  await button(p, "Connect").click();
  assert.equal(tries, 1);

  const key = fake.issueKey().toLowerCase();
  await p.evaluate((text) => navigator.clipboard.writeText(text), "  " + key.slice(0, 20) + " " + key.slice(20) + "\n");
  await field(p).press("ControlOrMeta+a");
  await p.keyboard.press("ControlOrMeta+v");
  await p.getByLabel("Device name").fill("Office Mac");
  await button(p, "Connect").click();
  await shown(p);
  assert.equal(p.url(), fake.origin + "/");
  assert.equal(await p.evaluate(() => document.cookie), "");
  await p.reload();
  await shown(p);
});

test("pairs by link and asks for nothing but Connect", async () => {
  const fake = await start();
  const p = await page(phone);
  const key = fake.issueKey();
  await p.goto(fake.origin + "/pair#" + key);
  await heading(p, "Welcome to Projects");
  assert.equal(p.url(), fake.origin + "/pair");
  assert.equal(await field(p).inputValue(), key);
  assert.equal(fake.devices().length, 0);
  await shot(p, "pair-phone");
  await p.getByLabel("Device name").fill("Phone");
  await button(p, "Connect").click();
  await button(p, "Open sidebar").waitFor();
  assert.equal(fake.devices()[0]?.name, "Phone");
});

test("takes a link that is opened while the pairing screen is shown", async () => {
  const fake = await start();
  const p = await page();
  await p.goto(fake.origin + "/pair");
  await heading(p, "Welcome to Projects");
  const key = fake.issueKey();
  await p.evaluate((hash) => (location.hash = hash), key);
  await p.waitForFunction((k) => (document.querySelector(".pairing-key") as HTMLInputElement).value === k, key);
  assert.equal(p.url(), fake.origin + "/pair");
});

test("says so when the browser keeps no cookies", async () => {
  const fake = await start();
  const p = await page();
  await p.route("**/api/pair", async (route) => {
    const response = await route.fetch();
    const { "set-cookie": _, ...headers } = response.headers();
    // The browser already has the cookie from this fetch. The page must not see it.
    await p.context().clearCookies();
    await route.fulfill({ response, headers });
  });
  await p.goto(fake.origin + "/pair#" + fake.issueKey());
  await button(p, "Connect").click();
  await p.getByText("Allow cookies, then get a new key.").first().waitFor();
});

test("connects when another tab has paired this browser meanwhile", async () => {
  const fake = await start();
  const p = await page();
  await p.goto(fake.origin + "/pair");
  await heading(p, "Welcome to Projects");
  const other = await p.request.post(fake.origin + "/api/pair", {
    headers: { Origin: fake.origin },
    data: { key: fake.issueKey(), name: "Other tab" },
  });
  assert.equal(other.status(), 201);
  await field(p).fill(fake.issueKey());
  await button(p, "Connect").click();
  await shown(p);
  assert.equal(fake.devices().length, 1);
});

test("waits for Core and then continues", async () => {
  const fake = await start();
  const p = await paired(fake);
  await shown(p);
  // The page itself comes from the cache here, because nothing answers.
  let down = true;
  await p.route("**/api/session", (route) => (down ? route.abort() : route.fallback()));
  await p.reload();
  await heading(p, "Can’t reach your core");
  await shot(p, "offline");
  down = false; // See intercept in browser.ts for why the route stays.
  await shown(p);
});

test("shows the pairing screen as soon as the browser is removed", async () => {
  const fake = await start();
  const p = await paired(fake);
  await shown(p);
  fake.removeDevice("Office Mac");
  await heading(p, "Welcome back");
  assert.equal(p.url(), fake.origin + "/pair");
  assert.equal(await p.getByLabel("Device name").inputValue(), "Office Mac");
  await p.reload();
  await heading(p, "Welcome back");
});

test("notices the removal without its event", async () => {
  const fake = await start();
  const p = await paired(fake);
  await shown(p);
  fake.silent = true;
  fake.removeDevice("Office Mac");
  await p.waitForTimeout(200);
  await shown(p);
  await p.evaluate(() => dispatchEvent(new Event("focus")));
  await heading(p, "Welcome back");
});

test("logs out only this browser", async () => {
  const fake = await start();
  const p = await paired(fake);
  const other = await paired(fake, { name: "Other" });
  await button(p, "Profile, Test User").click();
  await p.getByRole("menuitem", { name: "Logout" }).click();
  await heading(p, "Welcome back");
  await shown(other);
  assert.deepEqual(fake.devices().map((d) => d.name), ["Other"]);
});

test("signs out only this browser from the account settings", async () => {
  const fake = await start();
  const p = await paired(fake);
  const other = await paired(fake, { name: "Other" });
  await button(p, "Profile, Test User").click();
  await p.getByRole("menuitem", { name: "Settings" }).click();
  const settings = p.getByRole("dialog", { name: "Account settings" });
  await settings.waitFor();
  await shot(p, "account-settings");
  assert.ok(await settings.evaluate((el) => el === document.activeElement));
  await settings.getByRole("button", { name: "Sign out", exact: true }).click();
  await heading(p, "Welcome back");
  assert.equal(new URL(p.url()).pathname, "/pair");
  await shown(other);
  assert.deepEqual(fake.devices().map((d) => d.name), ["Other"]);
});

test("says so when logging out fails", async () => {
  const fake = await start();
  const p = await paired(fake);
  await p.route("**/api/session", (route) => (route.request().method() === "DELETE" ? route.abort() : route.continue()));
  await button(p, "Profile, Test User").click();
  await p.getByRole("menuitem", { name: "Logout" }).click();
  await p.getByText("Couldn’t log out. Try again.").first().waitFor();
  await shown(p);
  // A newer message replaces it, and it goes away by itself.
  assert.equal(await p.locator(".ade-toast").count(), 1);
  await p.locator(".ade-toast").waitFor({ state: "detached" });
});
