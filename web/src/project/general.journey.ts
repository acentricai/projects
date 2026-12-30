import assert from "node:assert/strict";
import { test } from "node:test";
import { button, journeys, phone, shot } from "../../journeys/browser.ts";
import { Failure, fakeProject } from "../../journeys/fake.ts";
import type { EditProject } from "../api/generated.ts";

const { fake, paired } = journeys();

test("a name blur and avatar save are ordered; timezone and image survive reload", async () => {
  const server = await fake();
  const project = fakeProject("pr-orbit", "Orbit");
  server.projects = [project];
  const changes: EditProject[] = [];
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  server.routes.set("PATCH /v1/projects/pr-orbit", async ({ body }) => {
    const edit = body as EditProject;
    changes.push(edit);
    if (edit.name) await held;
    const avatar = edit.avatar?.picture ? { picture: "data:image/png;base64," + edit.avatar.picture } : edit.avatar;
    return Object.assign(project, edit, { avatar: avatar ?? project.avatar, revision: edit.revision + 1 });
  });
  const p = await paired(server, { path: "/settings" });
  const name = p.getByLabel("Project name", { exact: true });
  await name.fill("Discard");
  await name.press("Escape");
  assert.equal(await name.inputValue(), "Orbit");
  await shot(p, "general");
  await name.fill("  Research  ");
  await button(p, "Gradient 4").click();
  release();
  await button(p, "Project, Research").locator(".a3").waitFor();
  assert.deepEqual(changes, [{ name: "Research", revision: 1 }, { avatar: { gradient: 3 }, revision: 2 }]);
  await button(p, "Copy project ID").click();
  assert.equal(await p.evaluate(() => navigator.clipboard.readText()), project.id);
  await p.getByRole("button", { name: /^Timezone,/ }).click();
  const search = p.getByPlaceholder("Search timezones");
  await search.fill("Tokyo");
  await search.press("Enter");
  await button(p, "Timezone, Japan Standard Time").waitFor();
  const image = await button(p, "Gradient 4").screenshot();
  await p.getByLabel("Project image").setInputFiles({ name: "orbit.png", mimeType: "image/png", buffer: image });
  await p.locator(".avatar-picker img").waitFor();
  await p.reload();
  await button(p, "Timezone, Japan Standard Time").waitFor();
  await p.waitForFunction(() => document.querySelector<HTMLImageElement>(".avatar-picker img")?.naturalWidth === 256);
  await p.setViewportSize(phone);
  await shot(p, "general-phone");
  await button(p, "Timezone, Japan Standard Time").click();
  await shot(p, "timezone-phone");
});

test("deletion checks the exact name, refreshes on failure and selects the next project", async () => {
  const server = await fake();
  const first = { ...fakeProject("pr-orbit", "Orbit"), member_count: 2 };
  server.projects = [first, { ...fakeProject("pr-studio", "Studio"), member_count: 3 }];
  const p = await paired(server, { path: "/settings" });
  await button(p, "Delete project").waitFor();
  first.member_count = 0; // Opening the dialog must refresh the count.
  await button(p, "Delete project").click();
  const dialog = p.getByRole("dialog");
  await dialog.getByText(/no other members/).waitFor();
  const confirm = dialog.getByRole("button", { name: "Delete project" });
  await dialog.getByRole("textbox").fill("orbit");
  assert.ok(await confirm.isDisabled());
  await dialog.getByRole("textbox").fill("Orbit");
  first.name = "Design";
  first.member_count = 1;
  server.routes.set("DELETE /v1/projects/pr-orbit", () => { throw new Failure("invalid"); });
  await confirm.click(); // The list must be read again.
  await dialog.getByRole("alert").waitFor();
  await dialog.getByText("Design", { exact: true }).waitFor();
  await dialog.getByText(/Manager and 1 member\./).waitFor();
  assert.ok(await confirm.isDisabled());
  const reason = "A template build is still running. Wait for it to finish and try again.";
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  server.routes.set("DELETE /v1/projects/pr-orbit", async () => {
    await held;
    throw Object.assign(new Failure("conflict"), { message: reason });
  });
  await dialog.getByRole("textbox").fill("Design");
  await confirm.click();
  try {
    await dialog.getByText("Deleting…").waitFor();
    assert.ok(await button(p, "Cancel").isDisabled());
    assert.ok(!(await dialog.getByRole("textbox").isEditable()));
    await shot(p, "deleting");
  } finally {
    release();
  }
  await dialog.getByText(reason, { exact: true }).waitFor();
  assert.equal(await dialog.getByRole("textbox").inputValue(), "Design");
  await shot(p, "delete-retry");
  server.routes.set("DELETE /v1/projects/pr-orbit", ({ body }) => {
    assert.deepEqual(body, { name: "Design" });
    server.projects.shift();
  });
  await confirm.click();
  await p.waitForURL(server.origin + "/");
  await button(p, "Project, Studio").waitFor();
  await p.goto(server.origin + "/settings");
  await button(p, "Delete project").click();
  await dialog.getByText(/last project/).waitFor();
  await dialog.getByText(/Manager and 3 members\. The count includes archived members/).waitFor();
  await dialog.getByText(/Attached computers will be released, not deleted/).waitFor();
  await shot(p, "delete");
  await p.setViewportSize(phone);
  await shot(p, "delete-phone");
});

test("a timezone search closes when another tab changes that setting", async () => {
  const server = await fake();
  const project = fakeProject("pr-orbit", "Orbit");
  server.projects = [project];
  const p = await paired(server, { path: "/settings" });
  await p.getByRole("button", { name: /^Timezone,/ }).click();
  const search = p.getByPlaceholder("Search timezones");
  await search.fill("Berlin");
  project.timezone = "Asia/Tokyo";
  project.revision++;
  server.changed("project", project.id);
  await p.locator(".ade-toast").getByText(/changed elsewhere/).waitFor();
  await search.waitFor({ state: "hidden" });
  await button(p, "Timezone, Japan Standard Time").waitFor();
});
