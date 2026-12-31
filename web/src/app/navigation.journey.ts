import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page } from "playwright-core";
import { button, heading, intercept, journeys, phone, shot } from "../../journeys/browser.ts";
import { fakeChat } from "../../journeys/chat.ts";
import { fakeProject, type Fake } from "../../journeys/fake.ts";

const { fake: start, paired } = journeys();

async function two() {
  const fake = await start();
  fake.projects = [
    fakeProject("pr-one", "Default"),
    fakeProject("pr-two", "Second", 1),
  ];
  return fake;
}
const at = (p: Page, fake: Fake, path: string) => p.waitForURL(fake.origin + path);

async function closed(p: Page) {
  await button(p, "Open sidebar").waitFor();
  await p.locator("aside").waitFor({ state: "hidden" });
  assert.equal(await button(p, "Open sidebar").getAttribute("aria-expanded"), "false");
}

test("moves between the Manager, settings and Create project", async () => {
  const fake = await two();
  const p = await paired(fake);
  await button(p, "Project, Default").waitFor();
  assert.equal(await button(p, "Manager").getAttribute("aria-current"), "page");
  const names = await p.locator("aside button").allTextContents();
  assert.deepEqual([names[0], names[1], names.at(-1)], ["Default", "Manager", "Test User"]);
  await shot(p, "home");

  await button(p, "Close sidebar").click();
  await closed(p);
  await shot(p, "home-closed");
  await button(p, "Open sidebar").click();
  await button(p, "Project, Default").click();
  await p.getByRole("menuitemradio", { name: "Default", checked: true }).waitFor();
  assert.equal(await p.getByRole("menuitemradio").count(), 2);
  assert.deepEqual(await p.getByRole("menuitem").allTextContents(), ["Project Settings", "New project"]);
  await shot(p, "projects");

  await p.getByRole("menuitem", { name: "Project Settings" }).click();
  await at(p, fake, "/settings");
  await heading(p, "Project settings");
  assert.deepEqual(await p.locator("aside button").allTextContents(), [
    "Default",
    "Back to dashboard",
    "General",
    "Accounts & Models",
    "Machines",
    "Resources",
    "Test User",
  ]);
  await shot(p, "settings");
  for (const [name, path] of [
    ["Accounts & Models", "/settings/accounts"],
    ["Machines", "/settings/machines"],
    ["Resources", "/settings/resources"],
  ] as const) {
    await button(p, name).click();
    await at(p, fake, path);
    await heading(p, name);
    assert.equal(await button(p, name).getAttribute("aria-current"), "page");
  }
  await p.goBack();
  await at(p, fake, "/settings/machines");
  await heading(p, "Machines");
  await p.reload();
  await heading(p, "Machines");

  await button(p, "Project, Default").click();
  await p.getByRole("menuitem", { name: "New project" }).click();
  await at(p, fake, "/new");
  await heading(p, "Name your project");
  await button(p, "Cancel").click();
  await at(p, fake, "/settings/machines");
  await button(p, "Back to dashboard").click();
  await at(p, fake, "/");
});

test("remembers the project, and the address of a member wins", async () => {
  const fake = await two();
  const p = await paired(fake);
  await button(p, "Project, Default").click();
  await p.getByRole("menuitemradio", { name: "Second" }).click();
  await button(p, "Project, Second").waitFor();
  await p.reload();
  await button(p, "Project, Second").waitFor();

  await p.goto(fake.origin + "/projects/pr-one/members/mb-a");
  await button(p, "Project, Default").click();
  await p.getByRole("menuitemradio", { name: "Second" }).click();
  await at(p, fake, "/");
  await button(p, "Project, Second").waitFor();

  await p.goto(fake.origin + "/projects/pr-gone/members/mb-a");
  await at(p, fake, "/");
  await button(p, "Project, Second").waitFor();
});

test("shows changes from elsewhere, also when an event or the connection is lost", async () => {
  const fake = await two();
  const p = await paired(fake);
  await button(p, "Project, Default").waitFor();
  const rename = (name: string) => {
    fake.projects[0]!.name = name;
    fake.changed("project", "pr-one");
  };
  rename("Announced");
  await button(p, "Project, Announced").waitFor();

  fake.offline = true;
  fake.cut();
  rename("While away");
  fake.offline = false;
  await button(p, "Project, While away").waitFor();

  fake.silent = true;
  rename("Lost event");
  await p.evaluate(() => dispatchEvent(new Event("focus")));
  await button(p, "Project, Lost event").waitFor();

  rename("Lost again");
  await button(p, "Project, Lost event").click(); // Opening the picker reads the list.
  await p.getByRole("menuitemradio", { name: "Lost again" }).waitFor();
  await p.keyboard.press("Escape");

  // The project on screen is deleted elsewhere.
  fake.projects.shift();
  fake.silent = false;
  fake.changed("project", "pr-one");
  await button(p, "Project, Second").waitFor();
});

test("says when Core is out of reach for a while, and when it is back", async () => {
  const fake = await two();
  const p = await paired(fake);
  await button(p, "Project, Default").waitFor();
  const text = p.getByText("Can’t reach your core. Reconnecting…");
  fake.offline = true;
  fake.cut();
  await text.waitFor();
  await shot(p, "core-down");
  fake.offline = false;
  await text.waitFor({ state: "detached" });
});

test("offers a new project when there is none", async () => {
  const fake = await start();
  const p = await paired(fake);
  await button(p, "New project").waitFor();
  await heading(p, "Create a project to start");
  await shot(p, "no-projects");
  await button(p, "Create project").click();
  await p.waitForURL("**/new");
  await p.goBack();
  await heading(p, "Create a project to start");
  fake.projects = [fakeProject("pr-one", "Default")];
  fake.changed("project", "pr-one");
  await button(p, "Project, Default").waitFor();
});

test("uses a drawer on a phone", async () => {
  const fake = await two();
  const p = await paired(fake, { viewport: phone });
  await closed(p);
  await shot(p, "phone");
  await button(p, "Open sidebar").click();
  await button(p, "Manager").waitFor();
  await shot(p, "phone-drawer");
  await p.keyboard.press("Escape");
  await closed(p);
  await button(p, "Open sidebar").click();
  await p.locator(".sidebar-shade").click({ position: { x: 24, y: 160 } });
  await closed(p);
  await button(p, "Open sidebar").click();
  await button(p, "Project, Default").click();
  await p.keyboard.press("Escape");
  await p.getByRole("menu").waitFor({ state: "hidden" });
  await button(p, "Manager").waitFor(); // Escape closed the menu only.
  await button(p, "Project, Default").click();
  await p.getByRole("menuitem", { name: "Project Settings" }).click();
  await closed(p);
  await heading(p, "Project settings");
  await p.setViewportSize({ width: 1000, height: 800 });
  await button(p, "Close sidebar").waitFor();
});

test("returns the focus to the profile after the account settings", async () => {
  const fake = await two();
  const p = await paired(fake);
  await button(p, "Profile, Test User").click();
  assert.deepEqual(await p.getByRole("menuitem").allTextContents(), ["Settings", "Logout"]);
  await p.getByRole("menuitem", { name: "Settings" }).click();
  await p.getByRole("dialog", { name: "Account settings" }).waitFor();
  await p.keyboard.press("Escape");
  await p.getByRole("dialog").waitFor({ state: "hidden" });
  assert.ok(await button(p, "Profile, Test User").evaluate((el) => el === document.activeElement));
});

test("follows the chosen theme", async () => {
  const fake = await two();
  const p = await paired(fake);
  assert.equal(await p.locator("html").getAttribute("data-theme"), "dark");
  await p.evaluate(() => localStorage.setItem("projects-theme", "system"));
  await p.emulateMedia({ colorScheme: "light" });
  await p.reload();
  await p.locator('html[data-theme="light"]').waitFor();
  await button(p, "Project, Default").waitFor();
  await shot(p, "home-light");
  await p.emulateMedia({ colorScheme: "dark" });
  await p.locator('html[data-theme="dark"]').waitFor();
});

test("keeps unsent chat drafts when a lazy chunk fails to load", async () => {
  const fake = await two();
  fakeChat(fake);
  const p = await paired(fake);
  const composer = p.getByRole("textbox", { name: "Message" });
  await composer.waitFor();
  await composer.fill("Keep this unsent draft");

  // Simulate an upgrade replacing hashed chunks while the tab stays open.
  await p.route("**/assets/*.js", (route) => route.fulfill({ status: 404, body: "not found" }));

  // Account settings: modal fallback dismisses cleanly without losing the draft.
  await button(p, "Profile, Test User").click();
  await p.getByRole("menuitem", { name: "Settings" }).click();
  const dialog = p.getByRole("dialog", { name: "Couldn’t open Account settings" });
  await dialog.waitFor();
  await button(p, "Close").click();
  await dialog.waitFor({ state: "detached" });
  assert.equal(await composer.inputValue(), "Keep this unsent draft");

  // Reopening a failed lazy modal stays local and dismisses with Escape.
  await button(p, "Profile, Test User").click();
  await p.getByRole("menuitem", { name: "Settings" }).click();
  await dialog.waitFor();
  await p.keyboard.press("Escape");
  await dialog.waitFor({ state: "detached" });
  assert.equal(await composer.inputValue(), "Keep this unsent draft");

  // Project settings: local fallback below ChatState returns to chat with the draft intact.
  await button(p, "Project, Default").click();
  await p.getByRole("menuitem", { name: "Project Settings" }).click();
  await heading(p, "Couldn’t open Project settings");
  await button(p, "Back to chat").click();
  await composer.waitFor();
  assert.equal(await composer.inputValue(), "Keep this unsent draft");

  // Create project: local fallback below ChatState goes back with the draft intact.
  await button(p, "Project, Default").click();
  await p.getByRole("menuitem", { name: "New project" }).click();
  await heading(p, "Couldn’t open Create project");
  await button(p, "Back").click();
  await composer.waitFor();
  assert.equal(await composer.inputValue(), "Keep this unsent draft");

  // The terminal: only its tab is missing, and the rest stays.
  await p.keyboard.press("Control+j");
  await heading(p, "Couldn’t open the terminal");
  assert.equal(await composer.inputValue(), "Keep this unsent draft");
  await shot(p, "terminal-missing");
  await button(p, "Close").click();
  await p.getByRole("heading", { name: "Couldn’t open the terminal" }).waitFor({ state: "detached" });
  await p.keyboard.press("Control+j");
  await heading(p, "Couldn’t open the terminal");

  // The new version still has the draft.
  await p.unroute("**/assets/*.js");
  await button(p, "Reload page").click();
  await p.getByRole("heading", { name: "Couldn’t open the terminal" }).waitFor({ state: "detached" });
  await composer.waitFor();
  assert.equal(await composer.inputValue(), "Keep this unsent draft");
});

test("offers a reload when everything fails, and keeps the draft until somebody signs out", async () => {
  const fake = await two();
  fakeChat(fake);
  const p = await paired(fake);
  const composer = p.getByRole("textbox", { name: "Message" });
  await composer.fill("Keep this unsent draft");
  // A mistake that no other boundary is there for.
  await intercept(p, "GET", "**/v1/projects", (route) => route.fulfill({ json: [null] }));
  await p.evaluate(() => dispatchEvent(new Event("focus")));
  await heading(p, "Couldn’t show Projects");
  await shot(p, "everything-failed");
  await button(p, "Reload page").click();
  await composer.waitFor();
  assert.equal(await composer.inputValue(), "Keep this unsent draft");

  const saved = () => p.evaluate(() => Object.keys(sessionStorage).filter((key) => key.startsWith("projects-draft/")).length);
  assert.equal(await saved(), 1);
  await button(p, "Profile, Test User").click();
  await p.getByRole("menuitem", { name: "Logout" }).click();
  await p.waitForURL(fake.origin + "/pair");
  await p.waitForFunction(() => !Object.keys(sessionStorage).some((key) => key.startsWith("projects-draft/")));
});
