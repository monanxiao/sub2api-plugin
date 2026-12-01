"use strict";
const { test } = require("node:test"),
  assert = require("node:assert/strict"),
  fs = require("node:fs"),
  os = require("node:os"),
  path = require("node:path");
const {
  profile,
  ProfileStore,
  codeStatus,
  explicitCode,
  pageAccountCode,
} = require("../lib/profile.cjs");
test("OAuth metadata separates subscription and token expiry", () => {
  const p = profile({
    id: 7,
    email: "fixture@example.test",
    authenticated: true,
    tokens: {
      plan_type: "plus",
      subscription_expires_at: "2027-03-01T00:00:00Z",
      expires_at: 1900000000,
    },
    now: "2026-12-01T00:00:00Z",
  });
  assert.equal(p.plan_type, "plus");
  assert.equal(p.subscription_expires_at, "2027-03-01T00:00:00.000Z");
  assert.notEqual(p.subscription_expires_at, p.token_expires_at);
  assert.equal(p.account_status, "authenticated");
  assert.equal(p.status_source, "host_oauth_exchange");
});
test("missing subscription never uses token or host account expiration", () => {
  const p = profile({
    authenticated: true,
    tokens: { expires_at: 1900000000 },
    account: { expires_at: 2000000000 },
  });
  assert.equal(p.subscription_expires_at, "");
  assert.equal(p.plan_type, "");
  assert.ok(p.profile_error.includes("subscription_expiry_unavailable"));
});
test("401, 403 and generic auth failures are not a ban", () => {
  assert.equal(codeStatus("401"), "unknown");
  assert.equal(codeStatus("token_revoked"), "unknown");
  assert.equal(
    explicitCode({ error: { code: "invalid_api_key" }, status: 401 }),
    "",
  );
  assert.equal(codeStatus("invalid_grant"), "auth_failed");
  assert.equal(codeStatus("deactivated_workspace"), "restricted");
  assert.equal(codeStatus("account_deactivated"), "deactivated");
  assert.equal(codeStatus("account_banned"), "banned");
});
test("recognizes explicit upstream code and visible account messages", () => {
  assert.equal(
    explicitCode({ error: { code: "account_deactivated" } }),
    "account_deactivated",
  );
  assert.equal(
    pageAccountCode("Your account has been deactivated"),
    "account_deactivated",
  );
  assert.equal(
    pageAccountCode("Your account is suspended"),
    "account_suspended",
  );
  assert.equal(pageAccountCode("Your account is banned"), "account_banned");
  assert.equal(pageAccountCode("Unauthorized: try signing in again"), "");
});
test("profile persistence only stores an allowlist and survives restart", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "profile-fixture-"));
  try {
    const s = new ProfileStore(dir);
    s.set({
      ...profile({
        id: 7,
        email: "fixture@example.test",
        authenticated: true,
        tokens: {
          plan_type: "pro",
          subscription_expires_at: "2027-01-01T00:00:00Z",
        },
      }),
      access_token: "DO_NOT_STORE_TOKEN",
      password: "DO_NOT_STORE_PASSWORD",
      totp_secret: "DO_NOT_STORE_SEED",
    });
    const raw = fs.readFileSync(
      path.join(dir, "account-profiles.v1.json"),
      "utf8",
    );
    assert.ok(!raw.includes("DO_NOT_STORE"));
    assert.equal(
      new ProfileStore(dir).get("fixture@example.test").plan_type,
      "pro",
    );
    assert.equal(s.list(["other@example.test"]).length, 0);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
