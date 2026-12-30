import { call } from "../api/client.ts";
import type { Setup } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

export const setupFacts: Query<Setup> = {
  key: "setup",
  load: (signal) => call("GET /v1/setup", { signal }),
  changedBy: ({ kind }) => ["account", "github", "machine", "owner", "project"].includes(kind),
};

/** What this tab went past: a list that could still grow, or the start of the first project. */
export type Passed = "accounts" | "github" | "first-project";
export type Step = "accounts" | "boat" | "github" | "owner" | "done";

/**
 * The next thing to do. Core only knows facts, so whether someone wants to add
 * one more account is known here. What comes later answers it for other tabs.
 */
export function nextStep(facts: Setup, passed: readonly Passed[]): Step {
  if (facts.owner) return facts.github ? "done" : "github";
  if (!facts.accounts || !(facts.boat || passed.includes("accounts"))) return "accounts";
  if (!facts.boat) return "boat";
  if (!facts.github || !passed.includes("github")) return "github";
  return "owner";
}

const key = "projects-setup";
let passed: Passed[] | undefined;

/** It is kept for reloads of this tab. Losing it costs one more click on Continue. */
export function readPassed(): Passed[] {
  if (passed) return passed;
  try {
    passed = JSON.parse(sessionStorage.getItem(key) ?? "[]") as Passed[];
  } catch {
    passed = [];
  }
  return passed;
}

export function writePassed(next: Passed[]) {
  passed = next;
  try {
    sessionStorage.setItem(key, JSON.stringify(next));
  } catch {
    // This tab still knows it until a reload.
  }
}
