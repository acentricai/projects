import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page } from "playwright-core";
import { withAccounts } from "../../journeys/accounts.ts";
import { button, heading, journeys, phone, shot } from "../../journeys/browser.ts";
import { fakeProject, LostReply, Failure } from "../../journeys/fake.ts";

const { fake: start, paired } = journeys();

async function begin() {
  const core = withAccounts(await start());
  core.fake.projects = [fakeProject("pr-one", "Default")];
  core.machines = [
    { id: "mac", name: "Studio Mac", os: "darwin", arch: "arm64", online: true, available: true },
    { id: "linux", name: "Linux Desktop", os: "linux", arch: "amd64", online: false, available: false },
    { id: "server", name: "Build Server", os: "linux", arch: "amd64", online: true, available: false, project: "pr-one" },
  ];
  const p = await paired(core.fake);
  await button(p, "Project, Default").click();
  await p.getByRole("menuitem", { name: "New project" }).click();
  await heading(p, "Name your project");
  return { core, p };
}
const name = (p: Page) => p.getByLabel("Project name", { exact: true });
const edit = (p: Page, account: string) => button(p, account + ", user@example.test").click();
const option = (p: Page, name: string | RegExp) => p.getByRole("menuitemradio", { name });
const allow = (p: Page, model: string) => p.getByRole("switch", { name: "Allow " + model, exact: true });

test("creates a project with chosen models and a personal Machine or a sandbox", async () => {
  const { core, p } = await begin();
  const next = button(p, "Continue");
  await button(p, "Cancel").click();
  await button(p, "Project, Default").click();
  await p.getByRole("menuitem", { name: "New project" }).click();
  await p.reload();
  await heading(p, "Name your project");

  await name(p).fill("   ");
  assert.ok(await next.isDisabled());
  await name(p).fill("🌍".repeat(80));
  await next.click();
  await p.getByRole("alert").waitFor();
  await name(p).fill("  Atlas  ");
  await button(p, "Gradient 3").click();
  await p.locator(".welcome-mark .a2").waitFor();
  await shot(p, "new-project");
  await name(p).press("Enter");

  await heading(p, "Accounts & models for Atlas");
  await p.getByText("3 of 3 models").waitFor();
  await p.getByText("1 of 1 model").waitFor();
  await shot(p, "new-accounts");
  await edit(p, "ChatGPT");
  await allow(p, "Basic").click();
  await button(p, "GPT-6.2 Sol capabilities").click();
  await heading(p, "Model settings for Atlas");
  await button(p, "Low").click();
  assert.equal(await p.locator(".model-row").count(), 1);
  await shot(p, "new-models");
  await button(p, "Done").click();
  // Allowing a model again brings its settings back.
  await allow(p, "GPT-6.2 Sol").click();
  await allow(p, "GPT-6.2 Sol").click();
  await button(p, "Done").click();
  await edit(p, "Antigravity");
  await button(p, "Gemini 4 Neon capabilities").click();
  await button(p, "Low").waitFor(); // Core had to ask for the levels.
  await p.keyboard.press("Escape");
  await heading(p, "Antigravity models for Atlas");
  await allow(p, "Gemini 4 Neon").click();
  await button(p, "Done").click();
  for (const account of ["ChatGPT", "Claude"]) {
    await edit(p, account);
    const active = p.getByRole("switch", { checked: true });
    while (await active.count()) await active.first().click();
    await button(p, "Done").click();
  }
  await p.getByText("Allow at least one model to continue.").waitFor();
  assert.ok(await next.isDisabled());
  await edit(p, "ChatGPT");
  for (const model of ["GPT-6.3 Astra", "GPT-6.2 Sol"]) await allow(p, model).click();
  await button(p, "Done").click();
  await edit(p, "Claude");
  for (const model of ["Claude Opus 5.6", "Haiku"]) await allow(p, model).click();
  await button(p, "Done").click();
  await next.click();

  await heading(p, "Set up Atlas’s manager");
  await button(p, "Model, GPT-6.3 Astra").click();
  assert.equal(await option(p, /Basic|Claude|Gemini/).count(), 0);
  await p.keyboard.press("Escape");
  await heading(p, "Set up Atlas’s manager"); // Escape closed the menu only.
  await button(p, "Account, ChatGPT · user@example.test").click();
  assert.equal(await option(p, /Antigravity/).count(), 0);
  await option(p, /Claude/).click();
  await button(p, "Model, Claude Opus 5.6").click();
  await option(p, "Haiku").click();
  await button(p, "Machine size, Small").click();
  await option(p, /^Large/).click();
  await shot(p, "new-machine");
  await button(p, "Machine, Boat sandbox").click();
  assert.equal(await option(p, /Linux Desktop/).getAttribute("data-disabled"), "");
  assert.match((await option(p, /Build Server/).textContent()) ?? "", /Used by Default/);
  await shot(p, "new-machine-picker");
  await option(p, /Studio Mac/).click();
  assert.equal(await p.getByText("Machine size").count(), 0);
  await p.getByText(/Each member gets a fresh Boat sandbox/).waitFor();

  // Someone else takes the computer first.
  core.before = () => {
    core.machines[0]!.available = false;
    throw new Failure("busy");
  };
  await button(p, "Create project").click();
  await p.getByText("This machine is in use.").waitFor();
  await p.getByText("This machine is unavailable.").waitFor();
  assert.ok(await button(p, "Create project").isDisabled());
  await button(p, "Machine, Studio Mac").click();
  await option(p, "Boat sandbox").click();
  await button(p, "Machine size, Large").waitFor();

  await button(p, "Back").click();
  await button(p, "Back").click();
  assert.equal(await name(p).inputValue(), "  Atlas  ");
  const buffer = await button(p, "Gradient 4").screenshot();
  await p.getByLabel("Project image").setInputFiles({ name: "image.png", mimeType: "image/png", buffer });
  await p.locator(".welcome-mark img.avatar").waitFor();
  await p.setViewportSize(phone);
  await shot(p, "new-project-phone");
  await next.click();
  await p.getByText("2 of 3 models").waitFor();
  await shot(p, "new-accounts-phone");
  await edit(p, "ChatGPT");
  await shot(p, "new-models-phone");
  await button(p, "Done").click();
  await next.click();
  await button(p, "Model, Haiku").waitFor();
  await shot(p, "new-machine-phone");

  // The first reply is lost after Core has created the project.
  // Going offline too keeps Chrome from repeating the request by itself.
  core.after = () => {
    core.fake.offline = true;
    throw new LostReply();
  };
  await button(p, "Create project").click();
  await p.getByRole("alert").waitFor();
  assert.equal(core.created.length, 1);
  core.fake.offline = false;
  await button(p, "Create project").click();
  await button(p, "Open sidebar").click();
  await button(p, "Project, Atlas").locator("img").waitFor();
  assert.equal(core.created.length, 1);
  const { avatar, ...body } = core.created[0]!.body;
  assert.match(avatar!.picture as string, /^iVBOR/);
  assert.deepEqual(body, {
    name: "Atlas",
    grants: {
      "ac-codex": { "gpt-6.3-astra": {}, "gpt-6.2-sol": { disabled_reasoning: ["low"] } },
      "ac-claude": { "claude-opus-5-6": {}, "claude-haiku": {} },
    },
    manager: { account: "ac-claude", model: "claude-haiku" },
    size: "large",
  });
});

test("creates on a personal Machine", async () => {
  const { core, p } = await begin();
  await name(p).fill("Atlas");
  await button(p, "Continue").click();
  await button(p, "Continue").click();
  await button(p, "Machine, Boat sandbox").click();
  await option(p, /Studio Mac/).click();
  await button(p, "Create project").click();
  await button(p, "Project, Atlas").waitFor();
  const { machine, size } = core.created[0]!.body;
  assert.deepEqual([machine, size], ["mac", undefined]);
});

test("connects a computer without losing the draft, and chooses it", async () => {
  const { core, p } = await begin();
  await name(p).fill("Atlas");
  await button(p, "Continue").click();
  await button(p, "Continue").click();
  await button(p, "Connect a computer").click();
  await p.getByRole("dialog").getByText("Studio Mac").waitFor();
  await p.keyboard.press("Escape"); // Closes the window only.
  await heading(p, "Set up Atlas’s manager");
  await button(p, "Connect a computer").click();
  await button(p, "Connect machine").click();
  await button(p, "Copy command").waitFor();
  await shot(p, "new-connect");
  await p.setViewportSize(phone);
  await shot(p, "new-connect-phone");
  core.machines.push({ id: core.links[0]!.id, name: "Laptop", os: "linux", arch: "amd64", online: true, available: true });
  core.fake.changed("machine", core.links[0]!.id);
  await button(p, "Machine, Laptop").waitFor();
  await p.getByRole("dialog").waitFor({ state: "detached" });
  await button(p, "Create project").click();
  await button(p, "Open sidebar").click();
  await button(p, "Project, Atlas").waitFor();
  assert.equal(core.created[0]!.body.machine, core.links[0]!.id);
});

test("returns to the models when they have changed, and allows nothing new", async () => {
  const { core, p } = await begin();
  await name(p).fill("Atlas");
  await button(p, "Continue").click();
  await p.getByText("3 of 3 models").waitFor();
  await button(p, "Continue").click();
  core.before = () => {
    const [, , astra] = core.models.codex.splice(0);
    core.models.codex.push(astra!, { ...astra!, id: "gpt-new", name: "New" });
    throw new Failure("denied");
  };
  await button(p, "Create project").click();
  await p.getByText("The available models changed.").waitFor();
  await heading(p, "Accounts & models for Atlas");
  await p.getByText("1 of 2 models").waitFor();
});

test("one account that cannot be read does not stop the others", async () => {
  const { core, p } = await begin();
  const path = "GET /v1/accounts/ac-codex/models";
  const works = core.fake.routes.get(path)!;
  core.fake.routes.set(path, () => {
    throw new Failure("unavailable");
  });
  await button(p, "Cancel").click();
  await button(p, "Project, Default").click();
  await p.getByRole("menuitem", { name: "New project" }).click();
  await name(p).fill("Atlas");
  await button(p, "Continue").click();
  await p.getByText("Unavailable").waitFor();
  assert.ok(await button(p, "Continue").isEnabled());
  core.fake.routes.set(path, works);
  await button(p, "Retry").click();
  await p.getByText("3 of 3 models").waitFor();
});
