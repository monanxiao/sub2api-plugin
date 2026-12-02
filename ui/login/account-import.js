(function (root, factory) {
  "use strict";
  if (typeof module === "object" && module.exports) module.exports = factory();
  else root.accountImport = factory();
})(globalThis, () => {
  "use strict";
  const maxAccounts = 500;
  const maxImportChars = 1024 * 1024;
  const protocols = new Set(["http", "https", "socks5", "socks5h"]);
  const excluded = /[\u0000-\u001f\u007f]/u;

  function emailKey(email) {
    return email.toLowerCase();
  }

  function isHost(value) {
    if (value.startsWith("[") && value.endsWith("]")) {
      try {
        return new URL(`http://${value}/`).hostname.startsWith("[");
      } catch {
        return false;
      }
    }
    if (value.length > 253) return false;
    const parts = value.split(".");
    if (/^[0-9.]+$/u.test(value)) {
      return (
        parts.length === 4 &&
        parts.every(
          (part) => /^(0|[1-9][0-9]{0,2})$/u.test(part) && Number(part) <= 255,
        )
      );
    }
    return parts.every((part) =>
      /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/iu.test(part),
    );
  }

  function credentials(protocol, host, portString, username, password) {
    if (
      (!protocols.has(protocol) && protocol !== "auto") ||
      !isHost(host) ||
      !/^[0-9]{1,5}$/u.test(portString) ||
      Number(portString) < 1 ||
      Number(portString) > 65535 ||
      !username ||
      !password ||
      excluded.test(username) ||
      excluded.test(password) ||
      username !== username.trim() ||
      password !== password.trim()
    )
      throw new Error("代理地址、端口或认证信息无效");
    const normalizedHost = host.startsWith("[")
      ? new URL(`http://${host}/`).hostname.slice(1, -1)
      : host.toLowerCase();
    return {
      protocol,
      host: normalizedHost,
      port: Number(portString),
      username,
      password,
    };
  }

  function parseProxy(value) {
    const scheme = value.match(/^([a-z][a-z0-9+.-]*):\/\//iu);
    const protocol = scheme ? scheme[1].toLowerCase() : "auto";
    if (scheme && !protocols.has(protocol))
      throw new Error("代理协议仅支持 HTTP、HTTPS、SOCKS5 或 SOCKS5H");
    const address = scheme ? value.slice(scheme[0].length) : value;
    const hostAndPort = "(\\[[^\\]]+\\]|[^:\\s]+):([0-9]{1,5})";
    if (scheme) {
      // Parse the explicit port before URL normalization can remove a default port.
      const standard = address.match(
        new RegExp(
          `^([^:@/?#\\\\\\s|]+):([^:@/?#\\\\\\s|]+)@${hostAndPort}/?$`,
          "u",
        ),
      );
      if (standard) {
        try {
          return credentials(
            protocol,
            standard[3],
            standard[4],
            decodeURIComponent(standard[1]),
            decodeURIComponent(standard[2]),
          );
        } catch {
          throw new Error("代理地址、端口或认证信息无效");
        }
      }
    }
    const colon = address.match(
      new RegExp(`^${hostAndPort}:([^:]+):(.+)$`, "u"),
    );
    if (!colon)
      throw new Error(
        "代理应为 IP:端口:用户名:密码，或带协议和认证信息的代理 URL",
      );
    return credentials(
      protocol,
      colon[1].trim(),
      colon[2],
      colon[3].trim(),
      colon[4].trim(),
    );
  }

  function parseLine(line) {
    const split = line.indexOf("|");
    const login = split < 0 ? line : line.slice(0, split);
    const proxy = split < 0 ? "" : line.slice(split + 1).trim();
    const first = login.indexOf("----");
    const last = login.lastIndexOf("----");
    if (first < 0 || last < first + 4)
      throw new Error("账号应为 邮箱----密码----TOTP原始密钥");
    const email = login.slice(0, first).trim();
    const password = login.slice(first + 4, last);
    const totp_secret = login
      .slice(last + 4)
      .trim()
      .replaceAll(" ", "")
      .toUpperCase();
    if (
      email.length > 254 ||
      excluded.test(email) ||
      !/^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/u.test(email)
    )
      throw new Error("邮箱格式无效");
    if (
      !password.trim() ||
      new TextEncoder().encode(password).length > 1024 ||
      excluded.test(password)
    )
      throw new Error("密码为空或格式无效");
    if (!/^[A-Z2-7]{16,}={0,6}$/u.test(totp_secret))
      throw new Error("TOTP 密钥应为验证器的 Base32 原始密钥");
    if (![0, 2, 4, 5, 7].includes(totp_secret.replace(/=+$/u, "").length % 8))
      throw new Error("TOTP 密钥的 Base32 长度无效");
    return {
      email,
      password,
      totp_secret,
      ...(proxy ? { proxy: parseProxy(proxy) } : {}),
    };
  }

  function parseBatch(raw) {
    if (typeof raw !== "string" || raw.length > maxImportChars)
      throw new Error("导入文本过长，请分批导入");
    const result = [];
    const seen = new Set();
    const lines = raw.split(/\r\n|\n|\r/u);
    for (const [index, original] of lines.entries()) {
      const line = original.trim();
      if (!line) continue;
      try {
        const account = parseLine(line);
        const key = emailKey(account.email);
        if (seen.has(key)) throw new Error("同一批次的邮箱重复");
        if (result.length === maxAccounts)
          throw new Error(`最多导入 ${maxAccounts} 个账号`);
        seen.add(key);
        result.push(account);
      } catch (e) {
        // Return only errors generated by our validators, never a URL or input fragment.
        const message =
          e instanceof TypeError ? "账号或代理格式无效" : e.message;
        throw new Error(`第 ${index + 1} 行：${message}`);
      }
    }
    return result;
  }

  function mergeAccounts(saved, imported) {
    const accounts = new Map(
      saved.map((account) => [emailKey(account.email), account]),
    );
    for (const account of imported)
      accounts.set(emailKey(account.email), account);
    if (accounts.size > maxAccounts)
      throw new Error(`已保存和本次导入合计最多 ${maxAccounts} 个账号`);
    return Array.from(accounts.values());
  }
  return { parseBatch, mergeAccounts };
});
