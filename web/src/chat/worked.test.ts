import assert from "node:assert/strict";
import { test } from "node:test";
import { workedAgo } from "./worked.ts";

test("says how long ago somebody worked", () => {
  const minute = 60_000;
  const day = 24 * 60 * minute;
  for (const [ms, text] of [
    [-5000, "Just now"], // The clocks differ.
    [minute - 1, "Just now"],
    [minute, "1 min"],
    [60 * minute - 1, "59 min"],
    [60 * minute, "1 h"],
    [day - 1, "23 h"],
    [day, "1 day"],
    [13 * day, "13 days"],
    [14 * day, "2 weeks"],
    [70 * day, "10 weeks"],
  ] as const)
    assert.equal(workedAgo(ms), text);
});
