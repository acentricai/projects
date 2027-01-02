import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page } from "playwright-core";
import { withAccounts } from "../../journeys/accounts.ts";
import { button, heading, journeys, shot } from "../../journeys/browser.ts";
import { LostReply } from "../../journeys/fake.ts";

const { fake: start, paired } = journeys();

async function fresh() {
  const core = withAccounts(await start());
  core.empty();
  return core;
}

/** From the open screen for the name of the first project to its creation. */
async function createFirst(p: Page, name: string) {
  await p.getByLabel("Project name", { exact: true }).fill(name);
  await button(p, "Continue").click();
  await p.getByText("3 of 3 models").waitFor();
  await button(p, "Continue").click();
  await heading(p, `Set up ${name}’s manager`);
}

test("shows a provider download, lets us leave and retries after a network error", async () => {
  const core = await fresh();
  const p = await paired(core.fake);
  const loading = async () => {
    await button(p, "Connect Claude").click();
    await heading(p, "Connect Claude");
    core.accounts.login = {
      id: core.accounts.login!.id, provider: "claude", flow: "code", status: "starting",
      downloaded: 92000000, download_size: 230000000,
    };
    core.fake.changed("account", "any");
    await heading(p, "Downloading Claude");
    await p.getByRole("progressbar", { name: "Claude download" }).waitFor();
    await p.getByText("40%", { exact: true }).waitFor();
    assert.equal(await p.getByPlaceholder("Paste the code").count(), 0);
  };
  await loading();
  await shot(p, "setup-download");
  core.accounts.login!.downloaded = 138000000;
  await p.reload();
  await p.getByText("138 of 230 MB").waitFor();
  await p.getByText("60%", { exact: true }).waitFor();
  await button(p, "Cancel").click();
  await loading();
  core.accounts.login = { ...core.accounts.login!, status: "failed", problem: "download_offline" };
  core.fake.changed("account", "any");
  await heading(p, "Couldn’t download Claude");
  await p.getByText("Check your internet connection and try again.").waitFor();
  await shot(p, "setup-download-offline");
  await button(p, "Try again").click();
  await p.getByPlaceholder("Paste the code").waitFor();
});

test("leads a new installation from the accounts to the first project", async () => {
  const core = await fresh();
  const { fake } = core;
  const p = await paired(fake);
  await heading(p, "Connect your accounts");
  assert.ok(await button(p, "Continue").isDisabled());
  await shot(p, "setup-accounts");

  await button(p, "Connect Claude").click();
  await heading(p, "Connect Claude");
  await shot(p, "setup-claude");
  await button(p, "Cancel").click();
  await button(p, "Connect Claude").click();
  await p.getByPlaceholder("Paste the code").fill("wrong");
  await button(p, "Connect").click();
  await p.getByText("That code didn’t work.").first().waitFor();
  await p.getByPlaceholder("Paste the code").fill("approved");
  await button(p, "Connect").click();
  await heading(p, "Connect your accounts");

  await button(p, "Connect ChatGPT").click();
  await p.getByText("TEST-CODE").waitFor();
  await p.reload();
  await p.getByText("TEST-CODE").waitFor();
  await shot(p, "setup-chatgpt");
  core.signedIn();
  await button(p, "Add another ChatGPT account").click();
  await p.getByText("TEST-CODE").waitFor();
  core.accounts.login = { ...core.accounts.login!, status: "failed", problem: "expired" };
  fake.changed("account", "any");
  await heading(p, "Sign-in expired");
  await button(p, "Cancel").click();
  await button(p, "Continue").click();

  await heading(p, "Connect Boat");
  await shot(p, "setup-boat");
  await p.getByLabel("Boat API key").fill("wrong");
  await button(p, "Connect").click();
  await p.getByText(/Boat didn’t accept/).first().waitFor();
  await p.getByLabel("Boat API key").fill("boat_testonly");
  await button(p, "Connect").click();

  // GitHub asks for a code by itself, but not again after Cancel.
  await p.getByText("HUB-CODE").waitFor();
  await button(p, "Cancel").click();
  await button(p, "Connect GitHub").click();
  await p.getByText("HUB-CODE").waitFor();
  core.authorized();
  await p.getByText("example-owner").waitFor();
  await shot(p, "setup-github");
  await button(p, "Continue").click();

  await heading(p, "What should we call you?");
  await p.reload();
  await heading(p, "What should we call you?");
  await shot(p, "setup-name");
  assert.ok(await button(p, "Let’s Build").isDisabled());
  await p.getByLabel("Your name").fill("  Test User ");
  await button(p, "Let’s Build").click();

  await p.waitForURL("**/new");
  await heading(p, "Name your project");
  assert.equal(fake.owner.name, "Test User");
  assert.equal(fake.owner.timezone, await p.evaluate(() => Intl.DateTimeFormat().resolvedOptions().timeZone));
  assert.equal(core.created.length, 0);

  await createFirst(p, "Atlas");
  assert.equal(core.created.length, 0); // Only the last click creates something.
  await button(p, "Create project").click();
  await button(p, "Project, Atlas").waitFor();
  assert.deepEqual(core.created.map((c) => c.key), ["first-project"]);

  // The next one is a project like any other.
  await button(p, "Project, Atlas").click();
  await p.getByRole("menuitem", { name: "New project" }).click();
  await createFirst(p, "Second");
  await button(p, "Create project").click();
  await button(p, "Project, Second").waitFor();
  assert.equal(core.created.length, 2);
  assert.match(core.created[1]!.key, /^[0-9a-f-]{36}$/);
});

test("a key for Boat from another tab leads on here as well", async () => {
  const { fake } = withAccounts(await start());
  fake.setup = { accounts: true, boat: false, github: false, owner: false };
  const p = await paired(fake);
  await button(p, "Continue").click();
  await heading(p, "Connect Boat");
  fake.setup.boat = true;
  fake.changed("machine", "boat");
  await heading(p, "Connect GitHub");
});

test("two tabs that finish setup create one project", async () => {
  const core = await fresh();
  const { fake } = core;
  core.accounts.accounts = withAccounts(await start()).accounts.accounts;
  Object.assign(fake.setup, { accounts: true, boat: true, github: true });
  core.github.accounts = [{ id: "1", name: "example-owner", connected: true }];
  const first = await paired(fake);
  const second = await first.context().newPage();
  await second.goto(fake.origin);
  for (const p of [first, second]) {
    await button(p, "Continue").click();
    await p.getByLabel("Your name").fill(p === first ? "One" : "Two");
  }
  // Neither tab hears of the other, so both really send their requests.
  fake.silent = true;
  await button(first, "Let’s Build").click();
  await heading(first, "Name your project");
  await button(second, "Let’s Build").click();
  await heading(second, "Name your project");
  assert.equal(fake.owner.name, "One");

  await createFirst(first, "Atlas");
  await createFirst(second, "Borealis");
  await Promise.all([button(first, "Create project").click(), button(second, "Create project").click()]);
  for (const p of [first, second]) await button(p, "Project, " + core.created[0]!.body.name).waitFor();
  assert.equal(core.created.length, 1);
  assert.equal(core.created[0]!.key, "first-project");
});

for (const reload of [false, true])
  test("a lost reply creates one project" + (reload ? ", also after a reload" : ""), async () => {
    const core = await fresh();
    const { fake } = core;
    core.accounts.accounts = withAccounts(await start()).accounts.accounts;
    fake.setup = { accounts: true, boat: true, github: true, owner: true };
    const p = await paired(fake);
    await p.waitForURL("**/new");
    await createFirst(p, "Atlas");
    fake.silent = true;
    core.after = () => {
      fake.offline = true;
      throw new LostReply();
    };
    await button(p, "Create project").click();
    await p.getByRole("alert").waitFor();
    assert.equal(core.created.length, 1);
    fake.offline = false;
    if (reload) await p.reload();
    await button(p, "Project, Atlas").waitFor();
    assert.equal(core.created.length, 1);
  });

test("a deleted first project does not come back", async () => {
  const core = withAccounts(await start());
  const { fake } = core;
  const p = await paired(fake); // Its first project is gone.
  await button(p, "New project").click();
  await createFirst(p, "Atlas");
  await button(p, "Create project").click();
  await button(p, "Project, Atlas").waitFor();
  assert.notEqual(core.created[0]!.key, "first-project");
});

test("another tab deletes the first project while this one waits to create it", async () => {
  const core = withAccounts(await start());
  const { fake } = core;
  delete fake.setup.first_project;
  const p = await paired(fake);
  await createFirst(p, "Atlas");
  fake.setup.first_project = "pr-gone";
  fake.changed("project", "pr-gone");
  await p.waitForTimeout(300);
  await button(p, "Create project").click();
  await button(p, "Project, Atlas").waitFor();
  assert.notEqual(core.created[0]!.key, "first-project");
});

test("setup says when Core is out of reach, and never returns after it is done", async () => {
  const core = withAccounts(await start());
  const { fake } = core;
  const setup = fake.setup;
  const p = await paired(fake);
  await button(p, "New project").waitFor();
  fake.setup = { ...setup, github: false };
  fake.changed("github", "settings");
  await p.waitForTimeout(300);
  await button(p, "New project").waitFor();
  await p.reload();
  await heading(p, "Connect GitHub");
});
