"use strict";
const assert = require("node:assert/strict");
const { test } = require("node:test");
const { parseBatch, mergeAccounts } = require("../lib/import.cjs");

const seed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";
const directLine = (email) => `${email}----fixture----password----${seed}`;
const line = (email, proxy) => `${directLine(email)}| ${proxy}`;

test("imports one account per line, retaining separators in the passwords", () => {
  const entries = parseBatch(
    `\r\n${line("first@example.test", "192.0.2.10:443:proxy-user:fixture:pass|word")}\r\n\r\n${line("second@example.test", "[2001:db8::10]:1000:proxy-user:proxy-pass")}\r\n`,
  );
  assert.equal(entries.length, 2);
  assert.deepEqual(entries[0], {
    email: "first@example.test",
    password: "fixture----password",
    totp_secret: seed,
    proxy: {
      protocol: "auto",
      host: "192.0.2.10",
      port: 443,
      username: "proxy-user",
      password: "fixture:pass|word",
    },
  });
  assert.equal(entries[1].proxy.host, "2001:db8::10");
});

test("reads authenticated proxy URLs and keeps explicit ports, including HTTPS 443", () => {
  const [first, second, third] = parseBatch(
    [
      line(
        "first@example.test",
        "socks5://user%40fixture:pass%3Aword%25@192.0.2.10:1080",
      ),
      line(
        "second@example.test",
        "https://test:proxy_password@other.example.test:443/",
      ),
      line(
        "third@example.test",
        "socks5h://test:proxy_password@[2001:db8::5]:1080",
      ),
    ].join("\n"),
  );
  assert.deepEqual(first.proxy, {
    protocol: "socks5",
    host: "192.0.2.10",
    port: 1080,
    username: "user@fixture",
    password: "pass:word%",
  });
  assert.equal(second.proxy.protocol, "https");
  assert.equal(second.proxy.port, 443);
  assert.equal(third.proxy.protocol, "socks5h");
  assert.equal(third.proxy.host, "2001:db8::5");
});

test("imports direct and proxied accounts together, with either blank proxy syntax", () => {
  const [direct, proxied, blank] = parseBatch(
    [
      directLine("direct@example.test"),
      line("proxied@example.test", "192.0.2.10:443:test:password"),
      line("blank@example.test", "  "),
    ].join("\r\n"),
  );
  assert.deepEqual(direct, {
    email: "direct@example.test",
    password: "fixture----password",
    totp_secret: seed,
  });
  assert.deepEqual(blank, { ...direct, email: "blank@example.test" });
  assert.deepEqual(proxied.proxy, {
    protocol: "auto",
    host: "192.0.2.10",
    port: 443,
    username: "test",
    password: "password",
  });
  assert.throws(
    () => parseBatch("first@example.test----fixture-password----123456"),
    /第 1 行.*TOTP/u,
  );
});

test("unprefixed proxy protocol is automatic and never guessed from port", () => {
  const [first, second] = parseBatch(
    [
      line("first@example.test", "192.0.2.10:443:test:password"),
      line("second@example.test", "https://192.0.2.10:443:test:password"),
    ].join("\n"),
  );
  assert.equal(first.proxy.protocol, "auto");
  assert.equal(second.proxy.protocol, "https");
  assert.equal(
    parseBatch(line("port@example.test", "192.0.2.10:1080:test:password"))[0]
      .proxy.protocol,
    "auto",
  );
});

test("reports physical line numbers with no credentials when validation fails", () => {
  for (const bad of [
    "fixture-secret",
    "|",
    "192.0.2.10:443:proxy-user:",
    "192.0.2.10:65536:proxy-user:fixture-secret",
    "192.0.2.999:1080:proxy-user:fixture-secret",
    "192.0.2.10:0:proxy-user:fixture-secret",
    "http://proxy-user:fixture-secret@192.0.2.10",
    "socks5://proxy-user:fixture-secret@192.0.2.10:1080/path",
    "socks5://proxy-user:fixture-secret%zz@192.0.2.10:1080",
    "socks5://192.0.2.10:1080",
    "ftp://proxy-user:fixture-secret@192.0.2.10:1080",
  ]) {
    assert.throws(
      () => parseBatch(`\n${line("first@example.test", bad)}`),
      (error) => {
        assert.match(error.message, /^第 2 行/u);
        assert.doesNotMatch(
          error.message,
          /fixture-secret|proxy-user|first@example\.test/u,
        );
        return true;
      },
    );
  }
  assert.throws(
    () =>
      parseBatch(
        "first@example.test----fixture-password----123456|192.0.2.10:1080:test:proxy-pass",
      ),
    /第 1 行.*TOTP/u,
  );
});

test("rejects duplicate emails within a batch, and merges updates into saved accounts", () => {
  const saved = parseBatch(
    [
      line("first@example.test", "192.0.2.10:1080:test:fixture-one"),
      line("keep@example.test", "192.0.2.10:1081:test:fixture-two"),
    ].join("\n"),
  );
  const imported = parseBatch(
    line("FIRST@EXAMPLE.TEST", "192.0.2.15:1080:test:fixture-one"),
  );
  assert.deepEqual(mergeAccounts(saved, imported), [imported[0], saved[1]]);
  assert.throws(
    () =>
      parseBatch(
        [
          line("first@example.test", "192.0.2.10:1080:test:fixture-one"),
          line("FIRST@EXAMPLE.TEST", "192.0.2.10:1080:test:fixture-one"),
        ].join("\n"),
      ),
    /第 2 行.*重复/u,
  );
});
