import assert from "node:assert/strict";
import test from "node:test";
import { planName } from "./providers.ts";

test("format plan IDs without changing display names", () => {
  assert.equal(planName("prolite"), "Pro Lite");
  assert.equal(planName("pro"), "Pro");
  assert.equal(planName("Google AI Pro"), "Google AI Pro");
});
