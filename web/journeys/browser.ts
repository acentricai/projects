import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { after, afterEach, before } from "node:test";
import { chromium, type Browser, type Page, type Route } from "playwright-core";
import { startFake, type Fake } from "./fake.ts";

const screenshots = process.env.SCREENSHOTS;

export const desktop = { width: 1280, height: 800 };
export const phone = { width: 375, height: 812 };

export const button = (page: Page, name: string) => page.getByRole("button", { name, exact: true });
export const heading = (page: Page, name: string) => page.getByRole("heading", { name, exact: true }).waitFor();

/**
 * Handles the next requests of this method, one handler for each. Use it instead of
 * page.unroute and { times }: when Playwright removes a route, requests that start at
 * that moment never get an answer.
 */
export async function intercept(page: Page, method: string, address: string, ...handlers: ((route: Route) => Promise<unknown>)[]) {
  await page.route(address, async (route) => {
    const handler = route.request().method() === method && handlers.shift();
    await (handler ? handler(route) : route.fallback());
  });
}

/** Core gets the request, but the answer is lost. */
export const loseAnswer = async (route: Route) => {
  await route.fetch();
  await route.abort();
};

/** Call it once per file. Each test starts its own fake, and gets pages that report mistakes. */
export function journeys() {
  let browser: Browser;
  let fakes: Fake[] = [];
  let mistakes: string[] = [];
  before(async () => {
    const { CHROME_BIN: executablePath } = process.env;
    browser = await chromium.launch(executablePath ? { executablePath } : { channel: "chrome" });
  });
  after(() => browser.close());
  afterEach(async () => {
    for (const context of browser.contexts()) await context.close();
    const refused = fakes.flatMap((fake) => fake.refused);
    for (const fake of fakes) await fake.stop();
    const found = [...mistakes, ...refused];
    fakes = [];
    mistakes = [];
    assert.deepEqual(found, []);
  });

  /** A new browser profile that is not paired. */
  async function page(viewport = desktop) {
    const context = await browser.newContext({ viewport, hasTouch: viewport === phone, isMobile: viewport === phone, permissions: ["clipboard-read", "clipboard-write"] });
    const page = await context.newPage();
    page.setDefaultTimeout(10_000);
    page.on("pageerror", (error) => mistakes.push(error.message));
    page.on("console", (message) => {
      if (/Content Security Policy|Refused to/.test(message.text())) mistakes.push(message.text());
    });
    page.on("request", (request) => {
      if (request.url().includes("pk_")) mistakes.push("a pairing key in the address of a request");
    });
    return page;
  }

  return {
    page,
    async fake() {
      const fake = await startFake();
      fakes.push(fake);
      return fake;
    },
    /** A new browser profile that is paired and shows path. */
    async paired(fake: Fake, { name = "Office Mac", path = "/", viewport = desktop } = {}) {
      const p = await page(viewport);
      const response = await p.request.post(fake.origin + "/api/pair", {
        headers: { Origin: fake.origin },
        data: { key: fake.issueKey(), name },
      });
      assert.equal(response.status(), 201);
      await p.goto(fake.origin + path);
      return p;
    },
  };
}

/** Saves a picture to the directory in SCREENSHOTS, if it is set. */
export async function shot(page: Page, name: string) {
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), name + " is too wide");
  if (!screenshots) return;
  await mkdir(screenshots, { recursive: true });
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(650); // Animations have ended.
  await page.screenshot({ path: `${screenshots}/${name}.png` });
}
