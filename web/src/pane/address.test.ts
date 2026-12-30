import assert from "node:assert/strict";
import { test } from "node:test";
import { address, visitAddress } from "./address.ts";

const app = "https://projects.example";

test("addresses identify a Manager port or a dotted HTTPS host", () => {
  for (const local of ["8080", "localhost:8080", "HTTP://LOCALHOST:8080", "127.0.0.1:8080", "0.0.0.0:8080", "[::1]:8080"]) {
    assert.equal(address(` ${local}/test%2Fpage?a=1#name `, app), "http://localhost:8080/test%2Fpage?a=1#name");
  }
  assert.equal(address("http://[::1]", app), "http://localhost/");
  assert.equal(address("80", app), "http://localhost/");
  assert.equal(address("WWW.example.org?q=1", app), "https://www.example.org/?q=1");
  assert.equal(address("https://example.org:8443/path", app), "https://example.org:8443/path");
});

test("rejects local HTTPS, remote HTTP, credentials, the app and ambiguous shell links", () => {
  for (const link of [
    "", "0", "65536", "localhost:000", "localhost:bad", "localhost:", "[::1]:0", "example.org:0", "http://example.org",
    "https://localhost", "https://x.localhost", "https://127.0.0.1", "https://[::1]", "https://0.0.0.0", "https://127.1",
    "https://2130706433", "https://127.0.0.2", "http://127.1", "http://localhost.", "https://localhost.", "https://intranet",
    "https://user:pass@example.org", "https://@example.org", "http://test@localhost", "https://site.test@other.test",
    "https://PROJECTS.EXAMPLE.:443/path", "projects.example", "https://projects%2Eexample", "https://projects。example/",
    "javascript:alert(1)", "data:text/html,test", "file:///x", "//test.example", "https:///evil.test", "https://test.exam\nple",
    "https://test.example\\@other.example", "https://test.example%2Fother.example", "https://a..example",
  ]) assert.equal(address(link, app), undefined, link);
  assert.equal(address("8080", "http://127.0.0.1:8080"), undefined);
});

test("keep the last 50 visits; revisiting reloads, a new branch drops forward history", () => {
  let history = { urls: [] as string[], at: 0 };
  for (let i = 0; i < 53; i++) history = visitAddress(history, `https://example.org/${i}`);
  assert.equal(history.at, 49);
  assert.equal(history.urls.length, 50);
  assert.equal(history.urls[0], "https://example.org/3");
  const back = { ...history, at: 0 };
  assert.deepEqual(visitAddress(back, back.urls[0]), back);
  assert.deepEqual(visitAddress(back, "https://other.example/"), {
    urls: ["https://example.org/3", "https://other.example/"], at: 1,
  });
});
