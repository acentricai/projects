import assert from "node:assert/strict";
import { test } from "node:test";
import { readTokens } from "./tokens.ts";

test("reads a number of tokens", () => {
  for (const [text, claude, codex] of [
    ["", 0, 0],
    ["0", 0, 0],
    [" 140000 ", 140_000, 140_000],
    ["100000", 100_000, 100_000],
    ["99999", undefined, 99_999],
    ["-1", undefined, undefined],
    ["1.5", undefined, undefined],
    ["1e6", undefined, undefined],
    ["99999999999999999", undefined, undefined],
  ] as const) {
    assert.equal(readTokens(text, "claude"), claude, text);
    assert.equal(readTokens(text, "codex"), codex, text);
  }
});
