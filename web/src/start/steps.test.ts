import assert from "node:assert/strict";
import { test } from "node:test";
import { nextStep, type Passed } from "./steps.ts";

const facts = (have: string) => ({
  accounts: have.includes("a"),
  boat: have.includes("b"),
  github: have.includes("g"),
  owner: have.includes("o"),
});

test("setup continues where it stopped", () => {
  const cases: [string, Passed[], string][] = [
    ["", [], "accounts"],
    ["a", [], "accounts"], // One more could be added.
    ["a", ["accounts"], "boat"],
    ["", ["accounts"], "accounts"], // The account was removed again.
    ["ab", [], "github"], // Another browser went past the accounts.
    ["b", [], "accounts"], // The server came with a key for Boat.
    ["abg", [], "github"],
    ["abg", ["github"], "owner"],
    ["ab", ["github"], "github"],
    ["abgo", [], "done"],
    ["go", [], "done"], // Later, accounts and Boat are repaired in the settings.
    ["abo", [], "github"],
  ];
  for (const [have, passed, step] of cases) assert.equal(nextStep(facts(have), passed), step, `${have} ${passed}`);
});
