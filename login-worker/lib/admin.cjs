"use strict";
class Failure extends Error {
  constructor(code, retryable = false) {
    super(code);
    this.code = code;
    this.retryable = retryable;
  }
}
class Admin {
  constructor(config) {
    this.config = config;
  }
  async call(method, route, payload, idempotencyKey) {
    let res;
    try {
      res = await fetch(this.config.admin_base_url + route, {
        method,
        redirect: "manual",
        headers: {
          "X-API-Key": this.config.admin_api_key,
          "Content-Type": "application/json",
          ...(idempotencyKey ? { "Idempotency-Key": idempotencyKey } : {}),
        },
        body: payload === undefined ? undefined : JSON.stringify(payload),
        signal: AbortSignal.timeout(45000),
      });
    } catch {
      throw new Failure(
        method === "GET" ? "admin_unavailable" : "outcome_unknown",
        method === "GET",
      );
    }
    let raw;
    try {
      raw = await res.text();
      if (raw.length > 4 * 1024 * 1024) throw Error();
    } catch {
      throw new Failure(
        method === "GET" ? "admin_unavailable" : "outcome_unknown",
      );
    }
    if (!res.ok) {
      const { explicitCode } = require("./profile.cjs");
      const code = explicitCode(raw);
      if (code && route === "/api/v1/admin/openai/exchange-code")
        throw new Failure(code);
      if ([401, 403].includes(res.status)) throw new Failure("admin_auth");
      if (res.status === 404) throw new Failure("account_unavailable");
      if (method !== "GET" && res.status >= 500)
        throw new Failure("outcome_unknown");
      throw new Failure("admin_unavailable", true);
    }
    let env;
    try {
      env = JSON.parse(raw);
    } catch {
      throw new Failure(
        method === "GET" ? "admin_unavailable" : "outcome_unknown",
      );
    }
    if (env.code !== 0 || !env.data)
      throw new Failure(
        method === "GET" ? "admin_unavailable" : "outcome_unknown",
      );
    return env.data;
  }
  get(id) {
    return this.call("GET", `/api/v1/admin/accounts/${id}`);
  }
  getProxy(id) {
    return this.call("GET", `/api/v1/admin/proxies/${id}`);
  }
  listOpenAIOAuthAccounts(page, pageSize) {
    const query = new URLSearchParams({
      page: String(page),
      page_size: String(pageSize),
      platform: "openai",
      type: "oauth",
      sort_by: "id",
      sort_order: "asc",
    });
    return this.call("GET", `/api/v1/admin/accounts?${query}`);
  }
  listActiveProxies() {
    return this.call("GET", "/api/v1/admin/proxies/all");
  }
  createProxy(proxy, idempotencyKey) {
    return this.call("POST", "/api/v1/admin/proxies", proxy, idempotencyKey);
  }
  createOpenAIOAuthAccount(email, proxyID, credentials, idempotencyKey) {
    return this.call(
      "POST",
      "/api/v1/admin/accounts",
      {
        name: email,
        platform: "openai",
        type: "oauth",
        credentials,
        proxy_id: proxyID,
        concurrency: 1,
        priority: 1,
      },
      idempotencyKey,
    );
  }
  setAccountProxy(accountID, proxyID) {
    return this.call("PUT", `/api/v1/admin/accounts/${accountID}`, {
      // The host update API clears a binding with 0; null leaves it unchanged.
      proxy_id: proxyID === null ? 0 : proxyID,
    });
  }
  generate(proxyID) {
    return this.call(
      "POST",
      "/api/v1/admin/openai/generate-auth-url",
      proxyID ? { proxy_id: proxyID } : {},
    );
  }
  exchange(sessionID, code, state, proxyID) {
    return this.call("POST", "/api/v1/admin/openai/exchange-code", {
      session_id: sessionID,
      code,
      state,
      ...(proxyID ? { proxy_id: proxyID } : {}),
    });
  }
  apply(id, credentials) {
    return this.call(
      "POST",
      `/api/v1/admin/accounts/${id}/apply-oauth-credentials`,
      { type: "oauth", credentials },
    );
  }
}
function eligible(a, now = Date.now()) {
  if (
    !a ||
    a.platform !== "openai" ||
    a.type !== "oauth" ||
    a.parent_account_id ||
    a.schedulable !== true ||
    !["active", "error"].includes(a.status)
  )
    return false;
  if (a.expires_at && Number(a.expires_at) * 1000 <= now) return false;
  if (
    [a.rate_limit_reset_at, a.overload_until].some(
      (x) => x && Date.parse(x) > now,
    )
  )
    return false;
  const auth = (s) =>
    /401|unauthorized|authentication failed|access_token expired|invalid_grant|refresh_token|token_expired|token revoked/i.test(
      s || "",
    );
  return (
    (a.status === "error" && auth(a.error_message)) ||
    auth(a.temp_unschedulable_reason)
  );
}
function healthy(a) {
  return (
    a.status === "active" &&
    a.schedulable === true &&
    !a.error_message &&
    !a.temp_unschedulable_reason
  );
}
function identity(account, login, tokens) {
  if (
    !tokens.access_token ||
    !tokens.refresh_token ||
    !tokens.email ||
    tokens.email.toLowerCase() !== login.email.toLowerCase()
  )
    throw new Failure("identity_mismatch");
  const old = account.credentials || {};
  // The host treats legacy organization_id as the ChatGPT workspace ID when
  // chatgpt_account_id was not persisted. Preserve that identity on recovery.
  if (!old.chatgpt_account_id && old.organization_id) {
    const workspace = tokens.chatgpt_account_id || tokens.organization_id;
    if (
      !workspace ||
      String(workspace).toLowerCase() !==
        String(old.organization_id).toLowerCase()
    )
      throw new Failure("identity_mismatch");
  }
  for (const k of ["email", "chatgpt_account_id", "chatgpt_user_id"])
    if (
      old[k] &&
      (!tokens[k] ||
        String(old[k]).toLowerCase() !== String(tokens[k]).toLowerCase())
    )
      throw new Failure("identity_mismatch");
}
function credentials(t) {
  const out = { access_token: t.access_token, refresh_token: t.refresh_token };
  if (Number(t.expires_at) > 0) out.expires_at = t.expires_at;
  for (const k of [
    "id_token",
    "client_id",
    "email",
    "chatgpt_account_id",
    "chatgpt_user_id",
    "organization_id",
    "plan_type",
    "subscription_expires_at",
  ])
    if (typeof t[k] === "string" && t[k]) out[k] = t[k];
  return out;
}
module.exports = { Admin, Failure, eligible, healthy, identity, credentials };
