import { test } from "node:test";
import assert from "node:assert/strict";
import { readKey, ready } from "./key.ts";

test("read full pairing keys, never an eight-character prefix", () => {
  const key = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  for (const value of [
    key,
    "pk_" + key,
    "https://example.com/pair#pk_" + key,
    " pk_" + key.toLowerCase() + "\n",
  ]) {
    assert.equal(readKey(value), key);
    assert.ok(ready(readKey(value)));
  }
  for (const value of [key.slice(0, 8), key + "A", key.replace("A", "!")]) {
    assert.ok(!ready(readKey(value)));
  }
});
