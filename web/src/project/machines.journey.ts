import assert from "node:assert/strict";
import { test } from "node:test";
import { button, journeys, phone, shot } from "../../journeys/browser.ts";
import { Failure, fakeProject } from "../../journeys/fake.ts";
import type { EditMachineDefaults, EditTemplate, ProjectTemplate } from "../api/generated.ts";

const { fake, paired } = journeys();
const machines = "/v1/projects/pr-one/machines";
const template = "/v1/projects/pr-one/template";
const idle: ProjectTemplate = { revision: 1, state: "idle", script: "", active: false, busy: false, changed: false };

async function settings() {
  const server = await fake();
  server.projects = [fakeProject("pr-one", "Design")];
  const config = { revision: 1, size: "small", script: "" };
  server.routes.set("GET " + machines, () => config);
  server.routes.set("GET " + template, () => idle);
  return { server, config };
}

test("queue size behind a blur, roll it back on failure, keep unsaved setup until reload", async () => {
  const { server, config } = await settings();
  const edits: EditMachineDefaults[] = [];
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  server.routes.set("PATCH " + machines, async ({ body }) => {
    const edit = body as EditMachineDefaults;
    edits.push(edit);
    if (edit.size === "default") throw new Failure("unavailable");
    if (config.revision !== edit.revision) throw new Failure("conflict");
    if (edit.script) await held;
    Object.assign(config, edit, { revision: config.revision + 1 });
    return { revision: config.revision };
  });
  const p = await paired(server, { path: "/settings/machines" });
  const setup = p.getByRole("textbox", { name: "Machine setup script" });
  const option = (name: RegExp) => p.getByRole("menuitemradio", { name });
  const notice = p.locator(".ade-toast[data-state=open]");
  const script = '#!/usr/bin/env bash\nset -e\n\n# Prepare the workspace\nmkdir -p "$HOME/work"\ncd "$HOME/work"\ngh repo clone owner/project\n';
  await setup.fill(script);
  await p.locator(".script-body .sh-comment").first().waitFor();
  await button(p, "Machine size, Small").click();
  await option(/^Large/).waitFor();
  assert.equal(await p.getByRole("menuitemradio").count(), 4);
  await option(/^Large/).click();
  release();
  await notice.getByText("Machine size updated").waitFor();
  assert.deepEqual(edits, [{ revision: 1, script }, { revision: 2, size: "large" }]);
  await p.reload();
  await button(p, "Machine size, Large").waitFor();
  assert.equal(await setup.inputValue(), script);
  await shot(p, "machines");
  await button(p, "Machine size, Large").click();
  await option(/^Default/).click();
  await button(p, "Reload settings").waitFor();
  await button(p, "Machine size, Large").waitFor();
  await setup.fill("echo '<strong>literal</strong>'");
  await setup.press("Control+s");
  await notice.getByText("Machine setup script updated").waitFor();
  assert.equal(await p.locator(".script-body strong").count(), 0);
  const cleared = p.waitForResponse((response) => response.url().endsWith(machines) && response.request().method() === "PATCH");
  await setup.fill("");
  await setup.blur();
  assert.ok((await cleared).ok());
  assert.equal(config.script, "");
  await setup.fill("echo stale");
  config.script = "echo elsewhere";
  config.revision++;
  server.changed("project", "pr-one");
  await setup.blur();
  await p.getByRole("main").getByText(/project changed elsewhere/i).waitFor();
  assert.equal(await setup.inputValue(), "echo stale");
  await button(p, "Reload settings").click();
  await p.waitForFunction(() => document.querySelector<HTMLTextAreaElement>("[aria-label='Machine setup script']")?.value === "echo elsewhere");
});

test("only build a saved draft, show progress and logs, rebuild and confirm reset", async () => {
  const { server } = await settings();
  let view = { ...idle };
  const edits: EditTemplate[] = [];
  const keys: string[] = [];
  server.routes.set("GET " + template, () => view);
  server.routes.set("POST " + template, ({ body, key }) => {
    assert.ok(key);
    keys.push(key);
    const edit = body as EditTemplate;
    edits.push(edit);
    assert.equal(edit.revision, view.revision);
    if (keys.length === 1) throw new Failure("unavailable");
    const revision = view.revision + 1;
    if (edit.action === "update") view = { ...view, revision, script: edit.script!, changed: true };
    if (edit.action === "build") view = { ...view, revision, busy: true, state: "building" };
    if (edit.action === "clear") view = { ...idle, revision };
    return view;
  });
  function built() {
    view = { ...view, active: true, busy: false, state: "ready", built_at: new Date().toISOString(), changed: false, logs: "Built from " + view.script };
    server.changed("project", "pr-one");
  }
  const p = await paired(server, { path: "/settings/machines" });
  const draft = p.getByLabel("Template build script");
  await draft.waitFor();
  assert.ok(await button(p, "Build").isDisabled());
  await draft.fill("echo browser-build");
  await button(p, "Build").click();
  await button(p, "Reload template").waitFor();
  assert.equal(edits.length, 1);
  await draft.focus();
  await button(p, "Build").click();
  await p.getByText("Building…").waitFor();
  assert.ok(!(await draft.isEditable()));
  assert.equal(keys[0], keys[1]);
  assert.notEqual(keys[1], keys[2]);
  assert.deepEqual(edits[2], { revision: 2, action: "build" });
  built();
  await p.getByText(/Last built/).waitFor();
  await button(p, "Logs").click();
  await p.getByText("Built from echo browser-build").waitFor();
  await p.setViewportSize(phone);
  await shot(p, "machines-phone");
  await p.reload();
  await button(p, "Rebuild").click();
  await p.getByText("Building…").waitFor();
  built();
  await p.getByText(/Last built/).waitFor();
  await button(p, "Reset").click();
  await button(p, "Cancel").click();
  await button(p, "Reset").click();
  await button(p, "Reset template").click();
  await p.getByText("Template reset").waitFor();
  assert.equal(await draft.inputValue(), "");
  assert.deepEqual(edits.map((e) => e.action), ["update", "update", "build", "build", "clear"]);
});

test("large scripts stay editable without highlighting and oversized UTF-8 is never sent", async () => {
  const { server } = await settings();
  server.routes.set("PATCH " + machines, () => assert.fail("rejected scripts must stay local"));
  const p = await paired(server, { path: "/settings/machines" });
  const setup = p.getByRole("textbox", { name: "Machine setup script" });
  await setup.fill("#" + "é".repeat(524288));
  assert.equal(await p.locator(".script-body .sh-comment").count(), 0);
  await setup.press("Control+s");
  await p.getByRole("main").getByText(/at most 1 MiB/).waitFor();
  await button(p, "Reload settings").click();
  assert.equal(await setup.inputValue(), "");
});
