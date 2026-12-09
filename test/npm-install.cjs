'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const [directory, archive] = process.argv.slice(2);
const {install} = require(path.join(directory, 'install.cjs'));

async function main() {
  const binary = path.join(directory, 'bin/argocd-cli');
  await assert.rejects(install(() => new Response('damaged')), /SHA-256 mismatch/);
  assert.equal(fs.existsSync(binary), false);
  const pkg = require(path.join(directory, 'package.json'));
  const url = 'https://github.com/cognelis/argocd-cli/releases/download/v' + pkg.version + '/' + path.basename(archive);
  assert.equal(await install(address => {
    assert.equal(address, url);
    return new Response(fs.createReadStream(archive));
  }), binary);
  assert.equal(await install(() => { throw new Error('unexpected duplicate download'); }), binary);
}

main().catch(error => { console.error(error.message); process.exitCode = 1; });
