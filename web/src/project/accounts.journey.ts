import assert from "node:assert/strict";
import { test } from "node:test";
import { button, journeys, phone, shot } from "../../journeys/browser.ts";
import { Failure, fakeProject } from "../../journeys/fake.ts";
import { withAccounts } from "../../journeys/accounts.ts";
import type { EditProjectGrants, ProjectGrants } from "../api/generated.ts";

const { fake, paired } = journeys();
const codex = "ac-codex";
const managerModel = "gpt-6.3-astra";
const list = "/v1/projects/pr-one/grants";
const put = "PUT /v1/projects/{project}/accounts/{account}";
const path = "/settings/accounts";

async function settings() {
  const server = await fake();
  server.projects = [fakeProject("pr-one", "Design")];
  const { models, accounts } = withAccounts(server);
  for (const profile of accounts.accounts) delete profile.email;
  Object.assign(models.codex.find((m) => m.id === managerModel)!, { reasoning: ["medium", "xhigh"], persistent: true });
  models.claude[1].reasoning = ["low", "max"];
  const access: ProjectGrants = {
    grants: {
      [codex]: { [managerModel]: {}, "gpt-6.2-sol": {}, "gpt-basic": {}, retired: {} },
      "ac-antigravity": { "gemini-4-neon": {} },
    },
    inactive: {}, manager: { account: codex, model: managerModel, reasoning: "medium" },
  };
  server.routes.set("GET " + list, () => access);
  function update(account: string, edit: EditProjectGrants) {
    assert.deepEqual(edit.before, access.grants[account] ?? {});
    if (account === codex && edit.before[managerModel] && !edit.grants[managerModel]) {
      if (!edit.confirmed) throw new Failure("conflict", { ...access, confirm: true });
      assert.deepEqual(edit.confirmed, access.manager);
    }
    access.inactive[account] = { ...access.inactive[account], ...edit.before };
    access.grants[account] = edit.grants;
    return access;
  }
  server.routes.set(put, ({ params, body }) => update(params.account, body as EditProjectGrants));
  const p = await paired(server, { path });
  const idle = () => p.locator('.model-page[aria-busy="false"]').waitFor();
  const toggle = (name: string) => p.getByRole("switch", { name: "Allow " + name, exact: true });
  const astra = toggle("GPT-6.3 Astra");
  const sol = toggle("GPT-6.2 Sol");
  const basic = toggle("Basic");
  await astra.waitFor();
  return { server, models, access, update, p, idle, astra, sol, basic, toggle };
}

test("capabilities survive disable and restore; confirm the Manager's current choice", async () => {
  const { p, idle, toggle, astra } = await settings();
  await p.getByText("3 of 3 models").waitFor();
  await toggle("retired").click();
  await idle();
  const details = button(p, "GPT-6.3 Astra capabilities");
  await details.click();
  await button(p, "Persistent").click();
  await idle();
  await button(p, "Extra high").click();
  await idle();
  assert.ok(await button(p, "Medium").isDisabled());
  assert.equal(await toggle("Fast mode").count(), 0);
  await shot(p, "accounts");
  await details.click();
  await button(p, "Claude, ac-claude").click();
  await button(p, "Claude Opus 5.6 capabilities").click();
  await button(p, "Max").waitFor();
  await button(p, "Claude, ac-claude").click();
  await button(p, "Antigravity, ac-antigravity").click();
  await button(p, "Gemini 4 Neon capabilities").click();
  await button(p, "Low").click();
  await idle();
  await astra.click();
  await button(p, "Cancel").click();
  await idle();
  assert.ok(await astra.isChecked());
  await astra.click();
  await button(p, "Change access").click();
  await idle();
  await p.reload();
  await astra.waitFor();
  assert.ok(!(await astra.isChecked()));
  assert.equal(await toggle("retired").count(), 0);
  await astra.click();
  await idle();
  await details.click();
  for (const level of ["Persistent", "Extra high"]) {
    assert.equal(await button(p, level).getAttribute("aria-pressed"), "false");
  }
  await p.setViewportSize(phone);
  await shot(p, "accounts-phone");
});

for (const outcome of ["success", "unavailable", "conflict"] as const) {
  test(`queued switch after ${outcome}: preview, then reapply or drop stale edits`, async () => {
    const { p, idle, server, access, update, basic, sol, astra } = await settings();
    let release!: () => void;
    const held = new Promise<void>((resolve) => { release = resolve; });
    let writes = 0;
    server.routes.set(put, async ({ body }) => {
      if (++writes === 1) {
        await held;
        if (outcome === "conflict") {
          delete access.grants[codex].retired;
          throw new Failure("conflict", access);
        }
        if (outcome === "unavailable") throw new Failure("unavailable");
      }
      return update(codex, body as EditProjectGrants);
    });
    try {
      await basic.click();
      assert.ok(!(await basic.isChecked()));
      await sol.click();
      assert.ok(!(await sol.isChecked()));
      assert.ok(await astra.isEnabled());
    } finally {
      release();
    }
    await idle();
    await astra.waitFor();
    assert.equal(writes, outcome === "conflict" ? 1 : 2);
    assert.equal(await basic.isChecked(), outcome !== "success");
    assert.equal(await sol.isChecked(), outcome === "conflict");
    if (outcome === "conflict") await p.getByText("Unavailable", { exact: true }).waitFor({ state: "hidden" });
  });
}

test("re-enabling during a rejected disable must not turn a model off again", async () => {
  const { p, idle, server, models, basic } = await settings();
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  let count = 0;
  server.routes.set(put, async () => {
    count++;
    await held;
    throw new Failure("unavailable");
  });
  try {
    await basic.click();
    await basic.click();
  } finally {
    release();
  }
  await idle();
  assert.ok(await basic.isChecked());
  assert.equal(count, 1);
  server.routes.set("GET /v1/accounts/ac-codex/models", () => { throw new Failure("unavailable"); });
  await button(p, "Refresh accounts and models").click();
  await button(p, "Retry").waitFor();
  server.routes.set("GET /v1/accounts/ac-codex/models", () => models.codex.slice(0, 1));
  await button(p, "Retry").click();
  await p.locator(".account-card").first().getByText("1 of 1 model", { exact: true }).waitFor();
  await button(p, "Retry").waitFor({ state: "hidden" });
});
