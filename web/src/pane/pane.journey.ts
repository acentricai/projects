import assert from "node:assert/strict";
import { test } from "node:test";
import { button, desktop, journeys, phone, shot } from "../../journeys/browser.ts";
import { fakeProject } from "../../journeys/fake.ts";
import { fakeChat } from "../../journeys/chat.ts";

const { fake: start, paired } = journeys();
const toggle = "Control+Shift+Backslash";

async function workspace(viewport = desktop) {
  const fake = await start();
  fake.projects = [fakeProject("pr-one", "Acorn"), fakeProject("pr-two", "Willow", 2)];
  fakeChat(fake).add("pr-two", "Librarian", { topic_since: "2027-01-02T07:00:00Z" });
  for (const { id, manager } of fake.projects) fake.routes.set(`GET /v1/projects/${id}/members/${manager}/ports`, () => []);
  const p = await paired(fake, { viewport });
  await button(p, "Open right pane").waitFor();
  return p;
}

test("takes no room from the chat while the page loads", async () => {
  const p = await workspace();
  type SampledWindow = typeof window & { paneWidths: number[] };
  await p.addInitScript(() => {
    const seen: number[] = ((window as SampledWindow).paneWidths = []);
    const look = () => {
      const pane = document.querySelector("#right");
      if (pane) seen.push(pane.getBoundingClientRect().width);
      requestAnimationFrame(look);
    };
    look();
  });
  await p.reload();
  await button(p, "Open right pane").waitFor();
  // Keep the samples from startup and watch three more frames after the toggle appears.
  const ready = await p.evaluate(() => (window as SampledWindow).paneWidths.length);
  await p.waitForFunction((n) => (window as SampledWindow).paneWidths.length >= n + 3, ready);
  assert.equal(await p.evaluate(() => Math.max(...(window as SampledWindow).paneWidths)), 0);
});

test("starts closed; new Browser tabs, neighbor selection and closing the last one", async () => {
  const p = await workspace();
  const tab = (name: string) => p.getByRole("tab", { name, exact: true });
  const selected = (name: string) => p.getByRole("tab", { name, exact: true, selected: true }).waitFor();
  await p.keyboard.press(toggle);
  await button(p, "Terminal").waitFor();
  await shot(p, "pane-empty");
  await button(p, "Browser").click();
  await selected("Browser");
  await button(p, "Open another tab").click();
  await p.getByRole("menuitem", { name: "Browser" }).click();
  await selected("Browser 2");
  await p.keyboard.press("Control+Shift+B");
  await selected("Browser 3");
  await tab("Browser 2").click({ button: "middle" });
  await tab("Browser 2").waitFor({ state: "hidden" });
  await selected("Browser 3");
  await p.keyboard.press(toggle);
  await button(p, "Open right pane").click();
  await selected("Browser 3");
  await tab("Browser 3").press("Backspace");
  await selected("Browser");
  await tab("Browser").press("Delete");
  await button(p, "Open right pane").click();
  await button(p, "Browser").waitFor();
});

test("drags and persists the preferred width without crowding the conversation", async () => {
  const p = await workspace();
  await p.emulateMedia({ reducedMotion: "reduce" });
  await button(p, "Open right pane").click();
  const divider = p.getByRole("separator", { name: "Resize right pane" });
  const width = async () => Number(await divider.getAttribute("aria-valuenow"));
  const original = await width();
  await divider.press("ArrowLeft");
  assert.equal(await width(), original + 24);
  await divider.press("ArrowRight");
  assert.equal(await width(), original);
  const drag = async (delta: number) => {
    await divider.hover();
    const box = (await divider.boundingBox())!;
    await p.mouse.down();
    await p.mouse.move(box.x + box.width / 2 + delta, box.y + box.height / 2, { steps: 4 });
    await p.mouse.up();
  };
  await drag(220);
  assert.equal(await width(), 252);
  await drag(-600);
  assert.equal(await width(), Number(await divider.getAttribute("aria-valuemax")));
  assert.equal(await p.locator(".workspace-center").evaluate(el => el.clientWidth), 440);
  await drag(78);
  const preferred = await width();
  await p.reload();
  await button(p, "Open right pane").click();
  assert.equal(await width(), preferred);
  await divider.dblclick();
  assert.equal(await width(), original);
});

test("overlays narrow workspaces and releases chat on Escape, shade and toggle", async () => {
  const p = await workspace(phone);
  const center = p.locator(".workspace-center");
  const inert = () => center.evaluate(el => el.hasAttribute("inert"));
  await button(p, "Open right pane").click();
  await button(p, "Terminal").waitFor();
  assert.ok(await inert());
  await shot(p, "pane-phone");
  await p.keyboard.press("Escape");
  await button(p, "Open right pane").click();
  await p.locator(".pane-shade").click({ position: { x: 4, y: 170 } });
  await button(p, "Open right pane").click();
  await button(p, "Close right pane").click();
  assert.ok(!(await inert()));
  // The frame, not the full viewport, determines overlay mode.
  await p.setViewportSize({ width: 940, height: 800 });
  await button(p, "Open right pane").click();
  await p.locator(".pane-shade").waitFor();
  await p.setViewportSize(desktop);
  await p.getByRole("separator", { name: "Resize right pane" }).waitFor();
  assert.ok(!(await inert()));
});

test("only the Manager has a pane; no tab carries over to another screen or project", async () => {
  const p = await workspace();
  const begin = async () => {
    await button(p, "Open right pane").click();
    await button(p, "Browser").click();
    await p.getByRole("tab", { name: "Browser" }).waitFor();
  };
  await begin();
  await button(p, "Project, Acorn").click();
  await p.getByRole("menuitemradio", { name: "Willow" }).click();
  await button(p, "Project, Willow").waitFor();
  await begin();
  await button(p, "Project, Willow").click();
  await p.getByRole("menuitem", { name: "Project Settings" }).click();
  await p.waitForURL("**/settings");
  await p.locator("#right").waitFor({ state: "detached" });
  await p.goBack();
  await begin();
  await button(p, "Librarian").click();
  await p.locator("#right").waitFor({ state: "detached" });
  await p.goBack();
  await begin();
});
