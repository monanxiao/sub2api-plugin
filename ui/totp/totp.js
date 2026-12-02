(() => {
  'use strict';

  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  const maxInputLength = 4096;
  const minKeyLength = 10;

  function decodeBase32(secret) {
    const normalized = secret.replace(/\s/gu, '');
    const match = /^([A-Za-z2-7]+)(=*)$/u.exec(normalized);
    if (!match) throw new Error('请输入有效的 Base32 原始密钥。');
    const data = match[1].toUpperCase();
    const padLength = (8 - data.length % 8) % 8;
    if (match[2] && match[2].length !== padLength) throw new Error('Base32 密钥的填充长度无效。');

    if (data.length * 5 < minKeyLength * 8) throw new Error('Base32 密钥太短，请输入至少 16 个字符的原始密钥。');
    const key = new Uint8Array(Math.floor(data.length * 5 / 8));
    let value = 0;
    let bits = 0;
    let index = 0;
    for (const character of data) {
      value = (value << 5) | alphabet.indexOf(character);
      bits += 5;
      if (bits >= 8) {
        bits -= 8;
        key[index++] = value >>> bits;
        value &= (1 << bits) - 1;
      }
    }
    if (bits >= 5 || value !== 0) {
      key.fill(0);
      throw new Error('Base32 密钥的长度或末尾编码无效。');
    }
    return key;
  }

  function parseSecret(input) {
    if (typeof input !== 'string' || input.length > maxInputLength || !input.trim()) {
      throw new Error('请输入 2FA 密钥，长度不能超过 4096 个字符。');
    }
    const value = input.trim();
    if (!/^otpauth:/iu.test(value)) {
      return { key: decodeBase32(value), digits: 6, period: 30, algorithm: 'sha1' };
    }

    let uri;
    let label;
    try {
      const parts = /^otpauth:\/\/([a-z]+)\/([^/?#]+)\?([^#]+)$/iu.exec(value);
      if (!parts || /[\u0000-\u0020\u007f]/u.test(value)) throw new Error();
      uri = new URL(value);
      label = decodeURIComponent(parts[2]);
      decodeURIComponent(parts[3]); // URLSearchParams otherwise tolerates invalid escapes.
      if (!label.trim() || /[\u0000-\u001f\u007f]/u.test(label)) throw new Error();
    } catch {
      throw new Error('otpauth 链接格式无效。');
    }
    if (uri.hostname.toLowerCase() !== 'totp') throw new Error('仅支持 TOTP 链接。');
    const params = new Map();
    const recognized = ['secret', 'algorithm', 'digits', 'period', 'issuer'];
    for (const [parameter, setting] of uri.searchParams) {
      const name = parameter.toLowerCase();
      if (!recognized.includes(name)) continue;
      if (params.has(name)) throw new Error('otpauth 链接包含重复参数。');
      params.set(name, setting);
    }
    const algorithm = (params.get('algorithm') ?? 'SHA1').toLowerCase();
    if (algorithm !== 'sha1') throw new Error('仅支持 SHA1 算法的 TOTP 密钥。');
    const digits = params.get('digits') ?? '6';
    if (digits !== '6' && digits !== '8') throw new Error('验证码位数必须为 6 或 8。');
    const period = params.get('period') ?? '30';
    if (!/^[1-9][0-9]{0,2}$/u.test(period) || Number(period) < 5 || Number(period) > 300) {
      throw new Error('验证码周期必须为 5 至 300 秒之间的整数。');
    }
    return { key: decodeBase32(params.get('secret') ?? ''), digits: Number(digits), period: Number(period),
      algorithm, label, issuer: params.get('issuer') ?? '' };
  }

  const rotateLeft = (value, count) => (value << count) | (value >>> (32 - count));

  // SHA-1 keeps the tool available on HTTP hosts where Web Crypto is unavailable.
  function sha1(bytes) {
    const padded = new Uint8Array(Math.ceil((bytes.length + 9) / 64) * 64);
    padded.set(bytes);
    padded[bytes.length] = 0x80;
    const input = new DataView(padded.buffer);
    input.setUint32(padded.length - 4, bytes.length * 8);
    const words = new Int32Array(80);
    let h0 = 0x67452301, h1 = 0xefcdab89, h2 = 0x98badcfe, h3 = 0x10325476, h4 = 0xc3d2e1f0;
    for (let offset = 0; offset < padded.length; offset += 64) {
      for (let i = 0; i < 16; i++) words[i] = input.getInt32(offset + 4 * i);
      for (let i = 16; i < 80; i++) {
        words[i] = rotateLeft(words[i - 3] ^ words[i - 8] ^ words[i - 14] ^ words[i - 16], 1);
      }
      let a = h0, b = h1, c = h2, d = h3, e = h4;
      for (let i = 0; i < 80; i++) {
        let f, k;
        if (i < 20) {
          f = (b & c) | (~b & d);
          k = 0x5a827999;
        } else if (i < 40) {
          f = b ^ c ^ d;
          k = 0x6ed9eba1;
        } else if (i < 60) {
          f = (b & c) | (b & d) | (c & d);
          k = 0x8f1bbcdc;
        } else {
          f = b ^ c ^ d;
          k = 0xca62c1d6;
        }
        const next = (rotateLeft(a, 5) + f + e + k + words[i]) | 0;
        e = d;
        d = c;
        c = rotateLeft(b, 30);
        b = a;
        a = next;
      }
      h0 = (h0 + a) | 0;
      h1 = (h1 + b) | 0;
      h2 = (h2 + c) | 0;
      h3 = (h3 + d) | 0;
      h4 = (h4 + e) | 0;
    }
    padded.fill(0);
    words.fill(0);
    const digest = new Uint8Array(20);
    const output = new DataView(digest.buffer);
    [h0, h1, h2, h3, h4].forEach((word, index) => output.setInt32(index * 4, word));
    return digest;
  }

  function hmacSha1(key, message) {
    const block = key.length > 64 ? sha1(key) : key;
    const inner = new Uint8Array(64 + message.length);
    const outer = new Uint8Array(64 + 20);
    for (let i = 0; i < 64; i++) {
      const byte = block[i] ?? 0;
      inner[i] = byte ^ 0x36;
      outer[i] = byte ^ 0x5c;
    }
    inner.set(message, 64);
    const digest = sha1(inner);
    outer.set(digest, 64);
    const mac = sha1(outer);
    if (block !== key) block.fill(0);
    inner.fill(0);
    outer.fill(0);
    digest.fill(0);
    return mac;
  }

  function periodMs(config, timeMs) {
    if (!Number.isSafeInteger(timeMs) || timeMs < 0) throw new Error('设备时间无效。');
    if (!Number.isInteger(config?.period) || config.period < 5 || config.period > 300) {
      throw new Error('验证码周期无效。');
    }
    return config.period * 1000;
  }

  function generate(config, timeMs = Date.now()) {
    const counter = Math.floor(timeMs / periodMs(config, timeMs));
    const { key, digits, algorithm } = config;
    if (!(key instanceof Uint8Array) || key.length < minKeyLength || key.length > maxInputLength ||
        (digits !== 6 && digits !== 8) || algorithm !== 'sha1') {
      throw new Error('验证码参数无效。');
    }
    const message = new Uint8Array(8);
    const view = new DataView(message.buffer);
    view.setUint32(0, Math.floor(counter / 0x100000000));
    view.setUint32(4, counter);
    const mac = hmacSha1(key, message);
    const offset = mac[mac.length - 1] & 15;
    const value = new DataView(mac.buffer).getUint32(offset) & 0x7fffffff;
    mac.fill(0);
    return String(value % 10 ** digits).padStart(digits, '0');
  }

  function remaining(config, timeMs = Date.now()) {
    const duration = periodMs(config, timeMs);
    return Math.ceil((duration - timeMs % duration) / 1000);
  }

  const api = Object.freeze({ parseSecret, generate, remaining });
  if (typeof module === 'object' && module.exports) module.exports = api;
  else globalThis.GptTotp = api;
})();
