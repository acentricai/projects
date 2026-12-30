import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { call, CallError } from "./client.ts";

const real = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = real;
});

function answer(status: number, body: string) {
  const seen: { url: string; init: RequestInit }[] = [];
  globalThis.fetch = async (url, init) => {
    seen.push({ url: String(url), init: init ?? {} });
    return new Response(status === 204 ? null : body, { status });
  };
  return seen;
}

test("returns the response", async () => {
  const seen = answer(200, `{"version":"1","started_at":"2026-12-30T00:00:00Z"}`);
  assert.equal((await call("GET /v1/status", {})).version, "1");
  assert.equal(seen[0]?.url, "/v1/status");
});

test("fills in the path, the body and the request key", async () => {
  const seen = answer(204, "");
  // No route like this exists yet, so the types do not apply.
  const any = call as unknown as (route: string, options: object) => Promise<unknown>;
  assert.equal(await any("POST /v1/projects/{project}/members", { params: { project: "a/b" }, body: { name: "A" }, key: "k" }), undefined);
  assert.equal(seen[0]?.url, "/v1/projects/a%2Fb/members");
  assert.equal(seen[0]?.init.body, `{"name":"A"}`);
  assert.deepEqual(seen[0]?.init.headers, { "Content-Type": "application/json", "Idempotency-Key": "k" });
});

test("throws the error of Core", async () => {
  answer(409, `{"code":"conflict","message":"already used"}`);
  await assert.rejects(call("GET /v1/status", {}), (e) => e instanceof CallError && e.code === "conflict" && e.message === "already used");
  answer(502, "bad gateway");
  await assert.rejects(call("GET /v1/status", {}), (e) => e instanceof CallError && e.code === "internal");
});
