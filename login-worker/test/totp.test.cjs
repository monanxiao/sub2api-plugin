"use strict";
const { test } = require("node:test"),
  assert = require("node:assert/strict");
const { totp } = require("../lib/totp.cjs");
test("RFC 6238 SHA1 vectors", () => {
  const s = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";
  for (const [seconds, code] of [
    [59, "94287082"],
    [1111111109, "07081804"],
    [1111111111, "14050471"],
    [1234567890, "89005924"],
    [2000000000, "69279037"],
    [20000000000, "65353130"],
  ])
    assert.equal(
      totp(`otpauth://totp/test?secret=${s}&digits=8`, seconds * 1000),
      code,
    );
});
test("reject malformed TOTP seed", () => {
  assert.throws(() => totp("not a key!"));
});
