import assert from "node:assert/strict";
import { test } from "node:test";
import { parseRoute, pathOf, type Route } from "./route.ts";
import { currentProject } from "./selection.ts";

test("every screen has an address that leads back to it", () => {
  const routes: Route[] = [
    { at: "manager" },
    { at: "member", project: "pr-a", member: "mb-b" },
    { at: "new-member", project: "pr-a" },
    { at: "crew", project: "pr-a" },
    { at: "new-project" },
    { at: "settings", page: "general" },
    { at: "settings", page: "accounts" },
    { at: "settings", page: "machines" },
    { at: "settings", page: "resources" },
  ];
  for (const route of routes) assert.deepEqual(parseRoute(pathOf(route)), route);
});

test("other addresses mean the Manager", () => {
  for (const path of ["/pair", "/settings/general", "/settings/x", "/projects/pr-a", "/projects/pr-a/crew/x", "/projects/x/crew", "/projects/pr-a/members/th-b", "/projects/x/members/mb-b"])
    assert.deepEqual(parseRoute(path), { at: "manager" }, path);
});

test("the address wins over the remembered project, then comes the first", () => {
  const all = [{ id: "pr-a" }, { id: "pr-b" }, { id: "pr-c" }];
  const pick = (route: Route, remembered: string | null) => currentProject(all, route, remembered)?.id;
  assert.equal(pick({ at: "new-member", project: "pr-c" }, "pr-b"), "pr-c");
  assert.equal(pick({ at: "manager" }, "pr-b"), "pr-b");
  assert.equal(pick({ at: "manager" }, "pr-gone"), "pr-a");
  assert.equal(pick({ at: "new-member", project: "pr-gone" }, "pr-b"), "pr-a");
  assert.equal(currentProject([], { at: "manager" }, "pr-a"), undefined);
});
