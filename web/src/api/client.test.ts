import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { call, CallError, explain, onSignedOut, request } from "./client.ts";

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

test("adds the query and leaves out what is undefined", async () => {
  const seen = answer(200, "{}");
  await call("GET /v1/status", { query: { next: "a/b&c", limit: 0, after: undefined } });
  await call("GET /v1/status", { query: { after: undefined } });
  assert.deepEqual(seen.map(({ url }) => url), ["/v1/status?next=a%2Fb%26c&limit=0", "/v1/status"]);
});

test("throws the error of Core", async () => {
  answer(409, `{"code":"conflict","message":"already used","current":{"revision":2}}`);
  await assert.rejects(call("GET /v1/status", {}), (e) => e instanceof CallError && e.code === "conflict" && e.message === "Already used." && (e.current as { revision: number }).revision === 2);
  answer(502, "bad gateway");
  await assert.rejects(call("GET /v1/status", {}), (e) => e instanceof CallError && e.code === "unreachable");
  answer(404, "404 page not found"); // Gateway does not know the route.
  await assert.rejects(call("GET /v1/status", {}), (e) => e instanceof CallError && e.code === "not_found");
});

test("sends the cookie to this origin only and follows no redirect", async () => {
  const seen = answer(200, "{}");
  await call("GET /v1/status", {});
  assert.equal(seen[0]?.init.credentials, "same-origin");
  assert.equal(seen[0]?.init.redirect, "error");
});

test("gives up after the deadline, and tells that from a cancelled call", async () => {
  globalThis.fetch = (_, init) =>
    new Promise((_, reject) => init!.signal!.addEventListener("abort", () => reject(init!.signal!.reason)));
  // The deadline alone does not keep Node running.
  const alive = setInterval(() => {}, 1000);
  try {
    await assert.rejects(request("GET", "/x", { timeout: 5 }), (e) => e instanceof CallError && e.code === "timeout");
    const cancel = new AbortController();
    const cancelled = request("GET", "/x", { signal: cancel.signal });
    cancel.abort();
    await assert.rejects(cancelled, (e) => !(e instanceof CallError));
  } finally {
    clearInterval(alive);
  }
});

test("announces that the browser was signed out", async () => {
  answer(401, `{"code":"signed_out"}`);
  let times = 0;
  const forget = onSignedOut(() => times++);
  await assert.rejects(call("GET /v1/status", {}), { message: "This device was signed out." });
  forget();
  await assert.rejects(call("GET /v1/status", {}));
  assert.equal(times, 1);
});

test("lets a screen use its own words", () => {
  const conflict = new CallError("conflict", "already used");
  assert.equal(explain(conflict), "already used");
  assert.equal(explain(conflict, { conflict: "This name is taken." }), "This name is taken.");
  assert.equal(explain(new TypeError("x")), "Can’t reach your core. Try again.");
});
