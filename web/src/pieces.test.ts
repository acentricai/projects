import assert from "node:assert/strict";
import { globSync, readFileSync } from "node:fs";
import { dirname, join, sep } from "node:path";
import { test } from "node:test";

/** What each directory may import, besides itself. README.md says why. */
const shared = ["api", "data", "ui", "app/route.ts", "app/selection.ts"];
const allowed: Record<string, string[]> = {
  api: [],
  ui: ["api/client.ts"],
  data: ["api", "ui"],
  pair: ["api", "ui"],
  chat: shared,
  pane: shared,
  project: shared,
  account: shared,
  start: [...shared, "account", "project", "chat"],
};

test("the pieces stay apart", () => {
  const root = import.meta.dirname;
  const wrong: string[] = [];
  for (const file of globSync("**/*.{ts,tsx}", { cwd: root })) {
    const [directory] = file.split(sep) as [string];
    const may = allowed[directory];
    if (!may || /\.(test|journey|system)\.ts$/.test(file)) continue;
    for (const [, target] of readFileSync(join(root, file), "utf8").matchAll(/(?:from|import) "(\.[^"]+)"/g)) {
      const to = join(dirname(file), target!).split(sep).join("/");
      if (![directory, ...may].some((path) => to === path || to.startsWith(path + "/"))) wrong.push(`${file} imports ${to}`);
    }
  }
  assert.deepEqual(wrong, []);
});
