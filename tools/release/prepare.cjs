'use strict';

const { createHash } = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '../..');
const release = path.join(root, 'releases');
const { version } = JSON.parse(fs.readFileSync(path.join(root, 'manifest.source.json'), 'utf8'));
const artifactName = `iq-guard-${version}.s2plugin`;
const publisherName = 'publisher-config.yaml';
const artifact = fs.readFileSync(path.join(release, artifactName));
const publisher = fs.readFileSync(path.join(root, publisherName));

const checksums = [[artifactName, artifact], [publisherName, publisher]].map(([name, bytes]) => {
  const sum = createHash('sha256').update(bytes).digest('hex');
  return `${sum}  ${name}`;
});
fs.writeFileSync(path.join(release, publisherName), publisher);
fs.writeFileSync(path.join(release, 'CHECKSUMS.sha256'), `${checksums.join('\n')}\n`);
