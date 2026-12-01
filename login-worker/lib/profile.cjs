"use strict";
const fs = require("node:fs"),
  path = require("node:path");
const states = new Set([
  "authenticated",
  "available",
  "banned",
  "deactivated",
  "suspended",
  "auth_failed",
  "restricted",
  "unknown",
]);
function codeStatus(code) {
  switch (code) {
    case "account_banned":
    case "user_banned":
      return "banned";
    case "account_suspended":
    case "user_suspended":
      return "suspended";
    case "account_deactivated":
    case "user_deactivated":
    case "account_disabled":
      return "deactivated";
    case "deactivated_workspace":
    case "workspace_deactivated":
      return "restricted";
    case "invalid_credentials":
    case "totp_rejected":
    case "invalid_grant":
      return "auth_failed";
    default:
      return "unknown";
  }
}
function explicitCode(raw) {
  if (typeof raw === "string") {
    try {
      raw = JSON.parse(raw);
    } catch {
      return "";
    }
  }
  const candidates = [
    raw?.error?.code,
    raw?.error?.type,
    raw?.detail?.code,
    raw?.response?.error?.code,
    raw?.code,
    raw?.reason,
    raw?.metadata?.upstream_error_code,
  ];
  for (const value of candidates)
    if (typeof value === "string" && codeStatus(value) !== "unknown")
      return value;
  // Only the known host wrapper may embed upstream JSON in a message. An
  // arbitrary message can echo user input, so it is never status evidence.
  if (
    raw?.reason === "OPENAI_OAUTH_TOKEN_EXCHANGE_FAILED" &&
    typeof raw.message === "string" &&
    raw.message.length <= 8192
  ) {
    const match = raw.message.match(
      /^token exchange failed: status \d{3}, body: ([\s\S]+)$/,
    );
    if (match) {
      try {
        const body = JSON.parse(match[1]);
        for (const value of [
          body?.error?.code,
          body?.detail?.code,
          body?.response?.error?.code,
          body?.code,
        ])
          if (codeStatus(value) !== "unknown") return value;
      } catch {}
    }
  }
  return "";
}
function pageAccountCode(text) {
  if (
    /\b(?:your\s+)?account (?:has been |is )(?:permanently )?banned\b/i.test(
      text,
    )
  )
    return "account_banned";
  if (/\b(?:your\s+)?account (?:has been |is )suspended\b/i.test(text))
    return "account_suspended";
  if (
    /\b(?:your\s+)?account (?:has been |is )deactivated\b|账号已停用|账户已停用/i.test(
      text,
    )
  )
    return "account_deactivated";
  return "";
}
function date(value) {
  if (value == null || value === "") return "";
  let milliseconds;
  if (typeof value === "number")
    milliseconds = value < 1e12 ? value * 1000 : value;
  else if (typeof value === "string" && /^\d{10}(?:\.\d+)?$/.test(value))
    milliseconds = Number(value) * 1000;
  else if (typeof value === "string" && /^\d{4}-\d{2}-\d{2}T/.test(value))
    milliseconds = Date.parse(value);
  else return "";
  if (!Number.isFinite(milliseconds) || milliseconds <= 0) return "";
  const d = new Date(milliseconds);
  return Number.isNaN(d.getTime()) ? "" : d.toISOString();
}
function plan(value) {
  return typeof value === "string" && /^[a-zA-Z0-9_. -]{1,80}$/.test(value)
    ? value
    : "";
}
function profile({
  id = 0,
  email = "",
  tokens = {},
  account,
  code = "",
  source,
  now = new Date().toISOString(),
  authenticated = false,
} = {}) {
  const credentials = account?.credentials || {};
  const values = authenticated ? tokens : credentials;
  const status = codeStatus(code);
  const planType = plan(values.plan_type),
    subscription = date(values.subscription_expires_at),
    tokenExpiry = date(values.expires_at);
  return {
    id: Number.isSafeInteger(id) && id > 0 ? id : 0,
    email: String(email).slice(0, 254),
    plan_type: planType,
    subscription_expires_at: subscription,
    token_expires_at: tokenExpiry,
    account_status:
      status !== "unknown"
        ? status
        : authenticated
          ? "authenticated"
          : "unknown",
    status_source:
      source ||
      (status !== "unknown" && code
        ? "upstream_error_code"
        : authenticated
          ? "host_oauth_exchange"
          : account
            ? "host_stored_credentials"
            : "unknown"),
    checked_at: now,
    profile_error: [
      !planType ? "plan_unavailable" : "",
      !subscription ? "subscription_expiry_unavailable" : "",
      !authenticated && !code ? "upstream_status_unconfirmed" : "",
    ]
      .filter(Boolean)
      .join(","),
    status_code: codeStatus(code) !== "unknown" ? code : "",
  };
}
function sanitize(p) {
  return {
    id: Number.isSafeInteger(p?.id) && p.id > 0 ? p.id : 0,
    email: typeof p?.email === "string" ? p.email.slice(0, 254) : "",
    plan_type: plan(p?.plan_type),
    subscription_expires_at: date(p?.subscription_expires_at),
    token_expires_at: date(p?.token_expires_at),
    account_status: states.has(p?.account_status)
      ? p.account_status
      : "unknown",
    status_source: [
      "host_oauth_exchange",
      "host_stored_credentials",
      "upstream_error_code",
      "upstream_login_page",
    ].includes(p?.status_source)
      ? p.status_source
      : "unknown",
    checked_at: date(p?.checked_at),
    profile_error:
      typeof p?.profile_error === "string" &&
      /^[a-z_,]{0,160}$/.test(p.profile_error)
        ? p.profile_error
        : "",
    status_code: codeStatus(p?.status_code) !== "unknown" ? p.status_code : "",
  };
}
class ProfileStore {
  constructor(directory) {
    this.file = path.join(directory, "account-profiles.v1.json");
    this.rows = new Map();
    if (fs.existsSync(this.file)) {
      let raw;
      try {
        raw = JSON.parse(fs.readFileSync(this.file, "utf8"));
      } catch {
        throw Error("profile state invalid");
      }
      if (!Array.isArray(raw) || raw.length > 500)
        throw Error("profile state invalid");
      for (const item of raw) {
        const p = sanitize(item);
        if (p.email) this.rows.set(p.email.toLowerCase(), p);
      }
    }
  }
  set(value) {
    const p = sanitize(value);
    if (!p.email) return;
    if (this.rows.size >= 500 && !this.rows.has(p.email.toLowerCase())) return;
    this.rows.set(p.email.toLowerCase(), p);
    fs.mkdirSync(path.dirname(this.file), { recursive: true, mode: 0o700 });
    const tmp = this.file + ".tmp";
    fs.writeFileSync(tmp, JSON.stringify([...this.rows.values()]), {
      mode: 0o600,
    });
    fs.renameSync(tmp, this.file);
  }
  get(email) {
    return this.rows.get(String(email).toLowerCase());
  }
  list(emails) {
    const allowed = emails ? new Set(emails.map((e) => e.toLowerCase())) : null;
    return [...this.rows.values()].filter(
      (p) => !allowed || allowed.has(p.email.toLowerCase()),
    );
  }
}
module.exports = {
  profile,
  ProfileStore,
  codeStatus,
  explicitCode,
  pageAccountCode,
  date,
};
