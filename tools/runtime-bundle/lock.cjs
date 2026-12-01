'use strict';
const fs = require('node:fs/promises');
const path = require('node:path');
const zlib = require('node:zlib');
const crypto = require('node:crypto');

const release = 'v3.21';
const base = `https://dl-cdn.alpinelinux.org/alpine/${release}`;
const approvedKeys = new Map([
  ['alpine-devel@lists.alpinelinux.org-6165ee59.rsa.pub', '207e4696d3c05f7cb05966aee557307151f1f00217af4143c1bcaf33b8df733f'],
  ['alpine-devel@lists.alpinelinux.org-616ae350.rsa.pub', 'd11f6b21c61b4274e182eb888883a8ba8acdbf820dcc7a6d82a7d9fc2fd2836d'],
]);
const cache = path.resolve(__dirname, '../../.tools/runtime-apk');
const keyPromises = new Map();
const sha256 = bytes => crypto.createHash('sha256').update(bytes).digest('hex');

async function download(url, limit) {
  let cause;
  for (let attempt = 0; attempt < 4; attempt++) {
    try {
      const response = await fetch(url, { redirect: 'error', signal: AbortSignal.timeout(120000) });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      let size = 0;
      const chunks = [];
      for await (const chunk of response.body) {
        size += chunk.byteLength;
        if (size > limit) throw new Error('download size exceeds limit');
        chunks.push(chunk);
      }
      return Buffer.concat(chunks, size);
    } catch (error) { cause = error; }
  }
  throw new Error(`download failed: ${url}: ${cause.message}`);
}

function gzipParts(bytes, contentLimit, skipLast = false) {
  const parts = [];
  for (let pos = 0; pos < bytes.length;) {
    if (bytes[pos] !== 31 || bytes[pos + 1] !== 139 || bytes[pos + 2] !== 8 || bytes[pos + 3] !== 0) {
      throw new Error('unexpected gzip member header');
    }
    if (skipLast && parts.length === 2) {
      parts.push({ compressed: bytes.subarray(pos) });
      break;
    }
    const { buffer, engine } = zlib.inflateRawSync(bytes.subarray(pos + 10), { info: true, maxOutputLength: contentLimit });
    const end = pos + 10 + engine.bytesWritten + 8;
    if (end > bytes.length) throw new Error('truncated gzip member');
    parts.push({ compressed: bytes.subarray(pos, end), content: buffer });
    pos = end;
  }
  return parts;
}

function* tarEntries(bytes) {
  for (let pos = 0; pos + 512 <= bytes.length;) {
    const header = bytes.subarray(pos, pos + 512);
    const name = header.subarray(0, 100).toString().split('\0')[0];
    const size = Number.parseInt(header.subarray(124, 136).toString().replaceAll('\0', '').trim() || '0', 8);
    const end = pos + 512 + size;
    if (!Number.isSafeInteger(size) || size < 0 || end > bytes.length) throw new Error('invalid TAR size');
    if (name) yield { name, content: bytes.subarray(pos + 512, end) };
    pos += 512 + 512 * Math.ceil(size / 512);
  }
}

async function signingKey(name) {
  const expected = approvedKeys.get(name);
  if (!expected) throw new Error(`unknown Alpine signing key: ${name}`);
  if (!keyPromises.has(name)) keyPromises.set(name, (async () => {
    const bytes = await download(`https://alpinelinux.org/keys/${encodeURIComponent(name)}`, 4096);
    if (sha256(bytes) !== expected) throw new Error(`Alpine signing key fingerprint mismatch: ${name}`);
    return bytes;
  })());
  return keyPromises.get(name);
}

async function verifySignature(signaturePart, signedPart) {
  const files = [...tarEntries(signaturePart.content)];
  const prefix = '.SIGN.RSA.';
  if (files.length !== 1 || !files[0].name.startsWith(prefix)) throw new Error('invalid Alpine signature member');
  const { name, content } = files[0];
  if (!crypto.verify('RSA-SHA1', signedPart.compressed, await signingKey(name.slice(prefix.length)), content)) {
    throw new Error('Alpine RSA signature does not match');
  }
  return name.slice(prefix.length);
}

async function index(arch, repo) {
  const url = `${base}/${repo}/${arch}/APKINDEX.tar.gz`;
  const bytes = await download(url, 5 * 1024 * 1024);
  const members = gzipParts(bytes, 24 * 1024 * 1024);
  if (members.length !== 2) throw new Error('invalid APKINDEX gzip envelope');
  const key = await verifySignature(members[0], members[1]);
  const entry = [...tarEntries(members[1].content)].find(item => item.name === 'APKINDEX');
  if (!entry) throw new Error('APKINDEX missing from signed archive');
  return {
    source: { url, sha256: sha256(bytes), verified_by: key },
    packages: entry.content.toString().trim().split(/\r?\n\r?\n/).map(block => {
      const item = { repo };
      for (const line of block.split('\n')) item[line[0]] = line.slice(2);
      return item;
    }),
  };
}

function dependencyClosure(database) {
  const byName = new Map(database.map(item => [item.P, item]));
  const providers = new Map();
  for (const item of database) {
    for (const provide of (item.p || '').split(' ')) {
      const name = provide.split('=')[0];
      if (name && !providers.has(name)) providers.set(name, item);
    }
  }
  const selected = new Map();
  // Alpine's existing POSIX shell is used by the browser launcher. The
  // certificate bundle is included without the package maintenance scripts.
  const hostPaths = new Set(['/bin/sh', 'cmd:sh', 'ca-certificates']);
  function resolve(dependency) {
    const name = dependency.split(/[>=<~]/)[0];
    if (!name || name.startsWith('!') || hostPaths.has(name)) return;
    const pkg = byName.get(name) || providers.get(name);
    if (!pkg) throw new Error(`unresolved Alpine dependency: ${dependency}`);
    if (dependency.startsWith(`${name}=`) && pkg.P === name && pkg.V !== dependency.slice(name.length + 1)) {
      throw new Error(`version mismatch resolving ${dependency}: got ${pkg.V}`);
    }
    if (selected.has(pkg.P)) return;
    selected.set(pkg.P, pkg);
    for (const child of (pkg.D || '').split(' ')) resolve(child);
  }
  for (const name of ['chromium', 'chromium-swiftshader', 'nodejs', 'ca-certificates-bundle', 'musl', 'xkeyboard-config']) resolve(name);
  return [...selected.values()].sort((a, b) => a.P.localeCompare(b.P));
}

async function pinPackage(arch, pkg) {
  const filename = `${pkg.P}-${pkg.V}.apk`;
  const url = `${base}/${pkg.repo}/${arch}/${filename}`;
  const file = path.join(cache, arch, filename);
  let bytes;
  try { bytes = await fs.readFile(file); }
  catch (error) { if (error.code !== 'ENOENT') throw error; }
  if (!bytes || bytes.length !== Number(pkg.S)) bytes = await download(url, Number(pkg.S));
  if (bytes.length !== Number(pkg.S)) throw new Error(`${filename}: unexpected APK size`);
  const members = gzipParts(bytes, 1024 * 1024, true);
  if (members.length !== 3) throw new Error(`${filename}: invalid APKv2 gzip member count`);
  const actualChecksum = 'Q1' + crypto.createHash('sha1').update(members[1].compressed).digest('base64');
  if (actualChecksum !== pkg.C) throw new Error(`${filename}: APKINDEX signed checksum mismatch`);
  const key = await verifySignature(members[0], members[1]);
  const info = [...tarEntries(members[1].content)].find(item => item.name.replace(/^\.\//, '') === '.PKGINFO');
  const parsed = Object.fromEntries((info?.content.toString() || '').split('\n').map(line => line.split(' = ', 2)).filter(x => x.length === 2));
  if (parsed.pkgname !== pkg.P || parsed.pkgver !== pkg.V) throw new Error(`${filename}: APK metadata mismatch`);
  const dataHash = sha256(members[2].compressed);
  if (dataHash !== parsed.datahash) throw new Error(`${filename}: APK datahash mismatch`);
  await fs.writeFile(file, bytes);
  return { name: pkg.P, version: pkg.V, license: pkg.L, url, size: bytes.length, sha256: sha256(bytes), data_sha256: dataHash, archive_sha1: pkg.C, verified_by: key };
}

async function run(arch, output) {
  if (!['x86_64', 'aarch64'].includes(arch) || !output) throw new Error('usage: node lock.cjs <x86_64|aarch64> <output.json>');
  const indices = await Promise.all(['main', 'community'].map(repo => index(arch, repo)));
  const packages = dependencyClosure(indices.flatMap(item => item.packages));
  await fs.mkdir(path.join(cache, arch), { recursive: true });
  console.log(`Locking ${packages.length} packages (~${Math.ceil(packages.reduce((total, item) => total + Number(item.S), 0) / 1048576)} MiB APK download) for ${arch}`);
  let cursor = 0;
  const pinned = new Array(packages.length);
  await Promise.all(Array.from({ length: Math.min(9, packages.length) }, async () => {
    for (;;) {
      const i = cursor++;
      if (i >= packages.length) return;
      pinned[i] = await pinPackage(arch, packages[i]);
      console.log(`verified ${arch} ${pinned[i].name} ${pinned[i].size}`);
    }
  }));
  const result = { schema: 1, release, arch, node: 'usr/bin/node', chromium: 'usr/lib/chromium/chromium', loader: `lib/ld-musl-${arch}.so.1`, sources: indices.map(item => item.source), packages: pinned };
  await fs.writeFile(output, JSON.stringify(result, null, 2) + '\n');
}

run(process.argv[2], process.argv[3]).catch(error => { console.error(error); process.exitCode = 1; });
