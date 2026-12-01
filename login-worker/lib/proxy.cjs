"use strict";
const crypto = require("node:crypto");
const net = require("node:net");
const { Failure } = require("./admin.cjs");

function proxySelection(account, login) {
  const bound = account.proxy_id;
  const override = login.proxy_id;
  if (bound != null && (!Number.isSafeInteger(bound) || bound <= 0))
    throw new Failure("proxy_invalid");
  if (override != null && (!Number.isSafeInteger(override) || override <= 0))
    throw new Failure("proxy_invalid");
  if (bound && override && bound !== override)
    throw new Failure("proxy_mismatch");
  const id = bound || override;
  if (!id) throw new Failure("proxy_required");
  // A standalone URL cannot be matched reliably to the proxy used by the host.
  if (login.proxy) throw new Failure("proxy_legacy_config");
  return id;
}

function validateProxy(data, id, now = Date.now()) {
  if (!data || data.id !== id || data.status !== "active")
    throw new Failure("proxy_invalid");
  if (data.expires_at) {
    const expiry = Date.parse(data.expires_at);
    if (!Number.isFinite(expiry) || expiry <= now)
      throw new Failure("proxy_expired");
  }
  const protocol = data.protocol;
  if (!["http", "https", "socks5", "socks5h"].includes(protocol))
    throw new Failure("proxy_invalid");
  let host = data.host;
  if (typeof host !== "string" || !host || /[\s\\\/@?#\0]/.test(host))
    throw new Failure("proxy_invalid");
  if (host.startsWith("[") && host.endsWith("]")) host = host.slice(1, -1);
  if (host.includes(":") && net.isIP(host) !== 6)
    throw new Failure("proxy_invalid");
  if (!Number.isInteger(data.port) || data.port < 1 || data.port > 65535)
    throw new Failure("proxy_invalid");
  const username = data.username || "",
    password = data.password || "";
  if (
    typeof username !== "string" ||
    typeof password !== "string" ||
    /[\r\n\0]/.test(username + password)
  )
    throw new Failure("proxy_invalid");
  // Match sub2api Proxy.URL: credentials are attached only as a complete pair.
  if (Boolean(username) !== Boolean(password))
    throw new Failure("proxy_invalid");
  const url = new URL(
    `${protocol}://${net.isIP(host) === 6 ? `[${host}]` : host}:${data.port}`,
  );
  if (username) {
    url.username = encodeURIComponent(username);
    url.password = encodeURIComponent(password);
  }
  const digest = crypto
    .createHash("sha256")
    .update(
      JSON.stringify([
        id,
        protocol,
        host,
        data.port,
        username,
        password,
        data.status,
        data.expires_at || "",
      ]),
    )
    .digest("hex");
  return { id, upstreamURL: url.href, digest };
}

async function openBrowserProxy(resolved) {
  if (!resolved?.upstreamURL) throw new Failure("proxy_required");
  const { Server } = await import("proxy-chain");
  const server = new Server({
    host: "127.0.0.1",
    port: 0,
    verbose: false,
    prepareRequestFunction: () => ({ upstreamProxyUrl: resolved.upstreamURL }),
  });
  // Proxy errors may contain authentication details; keep them out of logs.
  server.on("requestFailed", () => {});
  try {
    await server.listen();
  } catch {
    throw new Failure("proxy_unavailable", true);
  }
  return {
    settings: {
      server: `http://127.0.0.1:${server.port}`,
      bypass: "<-loopback>",
    },
    close: () => server.close(true),
  };
}

module.exports = { proxySelection, validateProxy, openBrowserProxy };
