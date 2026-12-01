"use strict";
const crypto = require("node:crypto");
function parseSecret(input) {
  let secret = input,
    digits = 6,
    period = 30,
    algorithm = "sha1";
  if (typeof input !== "string") throw Error("invalid TOTP secret");
  if (input.startsWith("otpauth://")) {
    const u = new URL(input);
    if (u.protocol !== "otpauth:" || u.hostname !== "totp")
      throw Error("only TOTP supported");
    secret = u.searchParams.get("secret");
    digits = Number(u.searchParams.get("digits") || 6);
    period = Number(u.searchParams.get("period") || 30);
    algorithm = (u.searchParams.get("algorithm") || "SHA1").toLowerCase();
  }
  if (
    ![6, 8].includes(digits) ||
    !Number.isInteger(period) ||
    period < 15 ||
    period > 120 ||
    !["sha1", "sha256", "sha512"].includes(algorithm)
  )
    throw Error("invalid TOTP parameters");
  const normalized = String(secret || "")
    .toUpperCase()
    .replace(/[\s=-]/g, "");
  if (!/^[A-Z2-7]+$/.test(normalized))
    throw Error("invalid Base32 TOTP secret");
  let bits = 0,
    value = 0;
  const bytes = [];
  for (const c of normalized) {
    value = (value << 5) | "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567".indexOf(c);
    bits += 5;
    if (bits >= 8) {
      bytes.push((value >>> (bits - 8)) & 255);
      bits -= 8;
      value &= (1 << bits) - 1;
    }
  }
  if (bytes.length < 10) throw Error("TOTP secret too short");
  return { key: Buffer.from(bytes), digits, period, algorithm };
}
function totp(secret, now = Date.now()) {
  const p = parseSecret(secret);
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(Math.floor(now / 1000 / p.period)));
  const mac = crypto.createHmac(p.algorithm, p.key).update(counter).digest();
  const offset = mac.at(-1) & 15;
  return String(
    (mac.readUInt32BE(offset) & 0x7fffffff) % 10 ** p.digits,
  ).padStart(p.digits, "0");
}
module.exports = { totp, parseSecret };
