import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { test } from "node:test";
import { button, journeys, phone, shot } from "../../journeys/browser.ts";
import { Failure, fakeProject, LostReply } from "../../journeys/fake.ts";
import type { CreateResource, EditResource, Resource } from "../api/generated.ts";

const { fake, paired } = journeys();
const list = "/v1/projects/pr-one/resources";
const item = list + "/res-one";
const base: Resource = {
  id: "res-one", revision: 1, name: "team-docs", url: "https://docs.example.com/mcp",
  has_bearer_token: true, description: "Team reference", tool_count: 2,
};

test("connect a server, refresh tools, keep and remove a saved token, then disconnect", async () => {
  const server = await fake();
  server.projects = [fakeProject("pr-one", "Design")];
  const resources: Resource[] = [];
  let ready = false;
  const attempts: string[] = [];
  server.routes.set("GET " + list, () => ({ ready, resources }));
  server.routes.set("POST " + list, ({ body, key }) => {
    assert.ok(key);
    attempts.push(key);
    const request = body as CreateResource;
    assert.deepEqual(request.manager, { use: true, delegate: true });
    assert.ok(request.bearer_token);
    if (attempts.length < 3) throw new Failure("denied");
    resources.push({ ...base });
    return resources[0];
  });
  server.routes.set("GET " + item + "/tools", ({ query }) => {
    const revision = Number(query.get("revision"));
    assert.equal(revision, resources[0].revision);
    return [
      { name: "search", args: "<query>", summary: "Search the documentation." },
      { name: "read", args: "<id>", summary: revision > 2 ? "Read a page by its ID." : "Read a page." },
    ];
  });
  server.routes.set("PATCH " + item, ({ body }) => {
    const edit = body as EditResource;
    assert.equal(edit.revision, resources[0].revision);
    if (edit.revision === 1) assert.ok(!("bearer_token" in edit));
    else assert.ok(edit.bearer_token === "");
    return Object.assign(resources[0], {
      revision: edit.revision + 1, description: edit.description, url: edit.url,
      has_bearer_token: edit.bearer_token !== "",
    });
  });
  server.routes.set("POST " + item + "/refresh", ({ body }) => {
    assert.deepEqual(body, { revision: 2 });
    return Object.assign(resources[0], { revision: 3 });
  });
  server.routes.set("DELETE " + item, ({ body }) => {
    assert.deepEqual(body, { revision: 4 });
    resources.pop();
  });
  const p = await paired(server, { path: "/settings/resources" });
  await button(p, "Refresh").waitFor();
  ready = true;
  await button(p, "Refresh").click();
  await button(p, "Add resource").click();
  const dialog = p.getByRole("dialog");
  const submit = dialog.locator("button[type=submit]");
  const token = dialog.getByLabel("Bearer token");
  const url = dialog.getByLabel("Server URL");
  const name = dialog.getByLabel("Name", { exact: true });
  assert.equal(await dialog.locator("input, textarea, select").count(), 4);
  assert.equal(await token.getAttribute("type"), "password");
  await name.fill("Bad Name");
  assert.ok(await name.evaluate((e: HTMLInputElement) => !e.checkValidity()));
  await name.fill(base.name);
  await url.fill(base.url);
  await token.fill(randomUUID());
  await submit.click();
  await dialog.getByRole("alert").waitFor();
  await submit.click();
  await dialog.getByRole("alert").waitFor();
  await token.fill(randomUUID());
  await submit.click();
  await button(p, "team-docs tools").click();
  assert.equal(attempts[0], attempts[1]);
  assert.notEqual(attempts[1], attempts[2]);
  await p.getByText("Search the documentation.").waitFor();
  await shot(p, "resources");
  const action = async (name: string) => {
    await button(p, "Actions for team-docs").click();
    await p.getByRole("menuitem", { name, exact: true }).click();
  };
  await action("Edit");
  assert.equal(await token.inputValue(), "");
  await dialog.getByLabel("Description").fill("Internal team reference");
  await submit.click();
  await p.getByText("Internal team reference").waitFor();
  await action("Refresh tools");
  await p.getByText("Read a page by its ID.").waitFor();
  await p.setViewportSize(phone);
  await shot(p, "resources-phone");
  await action("Edit");
  await url.fill(base.url + "/public");
  assert.ok(await submit.isDisabled());
  await shot(p, "resource-edit-phone");
  await button(p, "Remove token").click();
  await submit.click();
  await p.getByText(base.url + "/public").waitFor();
  await action("Remove");
  await submit.click();
  await p.getByText("No resources yet").waitFor();
});

test("a stale catalog expansion reloads the list with the current revision", async () => {
  const server = await fake();
  server.projects = [fakeProject("pr-one", "Design")];
  let revision = 1;
  server.routes.set("GET " + list, () => ({ ready: true, resources: [{ ...base, revision }] }));
  server.routes.set("GET " + item + "/tools", ({ query }) => {
    if (query.get("revision") === "1") {
      revision++;
      throw new Failure("conflict");
    }
    return [{ name: "read", summary: "Updated catalog" }];
  });
  const p = await paired(server, { path: "/settings/resources" });
  await button(p, "team-docs tools").click();
  await p.getByText("Updated catalog").waitFor();
});

test("retry the failed setup attempt, not the resource list, and reuse the key if the reply is lost", async () => {
  const server = await fake();
  const project = fakeProject("pr-one", "Design");
  project.setup = { attempt: 0, problem: "allocation" };
  server.projects = [project];
  const keys: string[] = [];
  server.routes.set("GET " + list, () => {
    if (project.setup?.problem === "allocation") throw new Failure("unavailable");
    return { ready: !project.setup, resources: [] };
  });
  server.routes.set("POST /v1/projects/pr-one/provision", ({ body, key }) => {
    assert.ok(key);
    keys.push(key);
    const attempt = keys.length <= 2 ? 0 : 1;
    assert.deepEqual(body, { attempt, use_project_setup: false });
    if (keys.length === 1) {
      server.offline = true; // Keep Chrome from retrying the connection on its own.
      throw new LostReply();
    }
    project.setup = { attempt: attempt + 1 };
    return project;
  });
  const p = await paired(server, { path: "/settings/resources" });
  const retry = button(p, "Retry setup");
  await p.getByText("Couldn’t create the Boat sandbox.").waitFor();
  await shot(p, "retry-setup");
  await retry.click();
  await p.locator(".setting-label").getByText(/Can’t reach your core/).waitFor();
  server.offline = false;
  await retry.click();
  await button(p, "Refresh").waitFor();
  assert.equal(keys[0], keys[1]);
  project.setup = { attempt: 1, problem: "setup", reason: "timeout" };
  server.changed("project", project.id);
  await p.getByText(/script timed out/).waitFor();
  await p.setViewportSize(phone);
  await shot(p, "retry-setup-phone");
  await retry.click();
  await button(p, "Refresh").waitFor();
  assert.notEqual(keys[1], keys[2]);
  delete project.setup;
  server.changed("project", project.id);
  await button(p, "Add resource").waitFor();
});

test("an open resource menu does not adopt a newer row revision", async () => {
  const server = await fake();
  server.projects = [fakeProject("pr-one", "Design")];
  const row = { ...base };
  server.routes.set("GET " + list, () => ({ ready: true, resources: [row] }));
  const p = await paired(server, { path: "/settings/resources" });
  await button(p, "Actions for team-docs").click();
  await p.getByRole("menuitem", { name: "Remove" }).waitFor();
  row.revision++;
  row.name = "renamed";
  server.changed("project", "pr-one");
  await p.locator(".ade-toast").getByText(/changed elsewhere/).waitFor();
  await p.getByRole("menu").waitFor({ state: "hidden" });
  await button(p, "Actions for renamed").waitFor();
});
