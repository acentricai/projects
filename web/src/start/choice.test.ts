import assert from "node:assert/strict";
import { test } from "node:test";
import type { Model } from "../api/generated.ts";
import type { ProviderId } from "../ui/providers.ts";
import { chooseManager, withModels, type DraftAccount } from "./choice.ts";

const model = (id: string, is_default = false): Model => ({
  id,
  name: id,
  is_default,
  reasoning: [],
  requires_reasoning: false,
  persistent: false,
});
const account = (provider: ProviderId, ...models: Model[]): DraftAccount =>
  withModels(
    {
      id: "a-" + provider,
      name: provider,
      provider,
      state: "connected",
      compaction: 0,
      revision: 1,
      loading: true,
      failed: false,
      grants: {},
      earlier: {},
    },
    models,
  );
const chosen = (...args: Parameters<typeof chooseManager>) => {
  const { account, model } = chooseManager(...args);
  return [account?.id, model?.id];
};

test("everything is allowed at first, and reading again allows nothing new", () => {
  const first = account("codex", model("a"), model("b"), model("c"));
  assert.deepEqual(Object.keys(first.grants), ["a", "b", "c"]);
  const edited = { ...first, grants: { a: {}, c: { disabled_reasoning: ["low"] } } };
  const again = withModels(edited, [model("a"), model("b"), model("c"), model("new")]);
  assert.deepEqual(again.grants, edited.grants);
  assert.deepEqual(withModels(edited, [model("a")]).grants, { a: {} });
});

test("suggests a Manager by provider, then by model", () => {
  const codex = account("codex", model("x"), model("gpt-6.3-astra"));
  const claude = account("claude", model("claude-haiku", true), model("claude-opus-5-6"));
  assert.deepEqual(chosen([claude, codex]), ["a-codex", "gpt-6.3-astra"]);
  assert.deepEqual(chosen([claude]), ["a-claude", "claude-opus-5-6"]);
  assert.deepEqual(chosen([account("claude", model("x"), model("y", true))]), ["a-claude", "y"]);
  assert.deepEqual(chosen([account("antigravity", model("x"), model("y"))]), ["a-antigravity", "x"]);
  assert.deepEqual(chosen([{ ...codex, failed: true }, claude]), ["a-claude", "claude-opus-5-6"]);
  assert.deepEqual(chosen([{ ...codex, grants: {} }]), [undefined, undefined]);
});

test("keeps a wish only while it is allowed", () => {
  const codex = account("codex", model("x"), model("gpt-6.3-astra"));
  const claude = account("claude", model("claude-haiku"), model("claude-opus-5-6"));
  const wish = { account: "a-claude", model: "claude-haiku" };
  assert.deepEqual(chosen([codex, claude], wish), ["a-claude", "claude-haiku"]);
  assert.deepEqual(chosen([codex, { ...claude, grants: { "claude-opus-5-6": {} } }], wish), ["a-claude", "claude-opus-5-6"]);
  assert.deepEqual(chosen([codex, { ...claude, grants: {} }], wish), ["a-codex", "gpt-6.3-astra"]);
});
