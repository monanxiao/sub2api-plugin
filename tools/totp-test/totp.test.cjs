'use strict';

const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const test = require('node:test');
const { parseSecret, generate, remaining } = require('../../ui/totp/totp.js');

const base32 = 'GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ';
const otpauth = (params = '') => `otpauth://totp/Test?secret=${base32}${params}`;

// RFC 4226 Appendix D. Timestamps put each known HOTP counter into a TOTP window.
test('matches every six-digit RFC 4226 vector', () => {
  const config = parseSecret(base32);
  const codes = ['755224', '287082', '359152', '969429', '338314', '254676', '287922', '162583', '399871', '520489'];
  for (const [counter, expected] of codes.entries()) {
    assert.equal(generate(config, counter * 30_000), expected);
  }
});

// RFC 6238 Appendix B, SHA-1 values for the standard 30-second step.
test('matches every eight-digit RFC 6238 SHA-1 vector including leading zeros', () => {
  const config = parseSecret(otpauth('&digits=8'));
  const vectors = [
    [59, '94287082'],
    [1_111_111_109, '07081804'],
    [1_111_111_111, '14050471'],
    [1_234_567_890, '89005924'],
    [2_000_000_000, '69279037'],
    [20_000_000_000, '65353130'],
  ];
  for (const [seconds, expected] of vectors) assert.equal(generate(config, seconds * 1000), expected);
});

function referenceCode(config, now) {
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(now) / BigInt(config.period * 1000));
  const mac = crypto.createHmac('sha1', config.key).update(counter).digest();
  const highBitCleared = mac.readUInt32BE(mac.at(-1) % 16) % 2 ** 31;
  return String(highBitCleared % 10 ** config.digits).padStart(config.digits, '0');
}

test('agrees with Node crypto for large counters, nondefault periods and long keys', () => {
  for (const key of [Buffer.from('test with a 32-octet fixture key'), Buffer.alloc(97, 0xa5)]) {
    for (const period of [5, 30, 45, 300]) {
      for (const digits of [6, 8]) {
        const config = { key, period, digits, algorithm: 'sha1' };
        const edge = (2 ** 32 + 1) * period * 1000;
        for (const now of [0, period * 1000 - 1, period * 1000, edge - 1, edge, Number.MAX_SAFE_INTEGER]) {
          assert.equal(generate(config, now), referenceCode(config, now));
        }
      }
    }
  }
});

test('counts down in whole seconds and renews at each exact period boundary', () => {
  const config = parseSecret(otpauth('&period=45'));
  for (const [now, expected] of [[0, 45], [999, 45], [1_000, 44], [44_999, 1], [45_000, 45], [46_000, 44]]) {
    assert.equal(remaining(config, now), expected);
  }
});

test('accepts spaced, lowercase and canonically padded Base32', () => {
  const formatted = ' gezd gnbv gy3t qojq\n gezd gnbv gy3t qojq ';
  const key = Buffer.from('12345678901234567890');
  assert.deepEqual(parseSecret(formatted), { key: Uint8Array.from(key), digits: 6, period: 30, algorithm: 'sha1' });

  const padded = 'GEZDGNBVGY3TQOJQGE======';
  assert.deepEqual(Buffer.from(parseSecret(padded).key), Buffer.from('12345678901'));
  assert.deepEqual(parseSecret(padded), parseSecret(padded.replace(/=/g, '')));
});

test('uses URL provisioning values, including escaped parameters and labels', () => {
  const url = `otpauth://TOTP/My%20Service%3Auser%40example.test?%73ecret=${base32}&issuer=My%20Service&digits=8&algorithm=sHa1&period=45`;
  assert.deepEqual(parseSecret(url), {
    key: Uint8Array.from(Buffer.from('12345678901234567890')),
    digits: 8,
    period: 45,
    algorithm: 'sha1',
    label: 'My Service:user@example.test',
    issuer: 'My Service',
  });
});

test('rejects invalid Base32, pasted codes, noncanonical tail bits and oversized input', () => {
  for (const input of [null, '', '  ', '123456', '23456722', 'MY======', 'A'.repeat(4097),
    `${base32}1`, `${base32}=`, `${base32}A`, 'GEZDGNBVGY3TQOJQGF======', 'GEZDGNBVGY3TQOJQGE=====',
    'GEZDGNBVGY3TQOJQGE======A']) {
    assert.throws(() => parseSecret(input));
  }
});

test('rejects conflicting and unsupported provisioning parameters without echoing values', () => {
  const badParameters = [
    '&secret=other', '&Secret=other', '&%73ecret=other', '&algorithm=SHA256', '&ALGORITHM=SHA512',
    '&algorithm=', '&algorithm=SHA1&algorithm=SHA1', '&digits=7', '&digits=06', '&digits=6&digits=8',
    '&period=4', '&period=301', '&period=NaN', '&period=1e2', '&period=30.0', '&period=30&period=45',
    '&issuer=A&issuer=B', '&issuer=%ff', '&issuer=%',
  ];
  for (const parameter of badParameters) {
    assert.throws(() => parseSecret(otpauth(parameter)), (error) => !error.message.includes(base32));
  }
  for (const uri of ['otpauth://hotp/Test?secret=', 'otpauth://totp/?secret=', 'otpauth://totp/%00?x=y&secret=',
    'otpauth://totp:123/Test?secret=', 'otpauth://user@totp/Test?secret=', 'otpauth:///totp/Test?secret=']) {
    assert.throws(() => parseSecret(uri + base32));
  }
  assert.throws(() => parseSecret('otpauth://totp/Test?issuer=Service'));
  assert.throws(() => parseSecret(`${otpauth()}#fragment`));
});

test('rejects nonfinite and invalid times and mutated configuration', () => {
  const config = parseSecret(base32);
  for (const now of [NaN, Infinity, -Infinity, -1, 0.5, '123', Number.MAX_SAFE_INTEGER + 1]) {
    assert.throws(() => generate(config, now), /设备时间/u);
    assert.throws(() => remaining(config, now), /设备时间/u);
  }
  for (const period of [0, 301, 5.5, NaN]) assert.throws(() => generate({ ...config, period }, 0), /周期/u);
  assert.throws(() => generate({ ...config, digits: NaN }, 0), /参数/u);
  assert.throws(() => generate({ ...config, algorithm: 'sha256' }, 0), /参数/u);
});
