import assert from "node:assert/strict";
import { test } from "node:test";
import { suggestName } from "./device-name.ts";

test("suggests a name from the browser", () => {
  const chrome = "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36";
  assert.equal(suggestName("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) " + chrome), "Mac Chrome");
  assert.equal(suggestName("Mozilla/5.0 (Windows NT 10.0; Win64; x64) " + chrome + " Edg/140.0"), "Windows Edge");
  assert.equal(
    suggestName("Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile/15E148 Safari/604.1"),
    "iPhone Safari",
  );
  assert.equal(suggestName("curl/8"), "Browser");
});
