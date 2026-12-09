'use strict';

const {createHash} = require('node:crypto');
const {execFileSync} = require('node:child_process');
const {createWriteStream, existsSync} = require('node:fs');
const fs = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const {pipeline} = require('node:stream/promises');
const pkg = require('./package.json');

async function install(download = fetch) {
  const target = process.platform + '-' + process.arch;
  const asset = 'argocd-cli-' + pkg.version + '-' + target + '.tgz';
  const checksum = pkg.releaseChecksums[asset];
  if (!checksum) throw new Error('Unsupported platform: ' + target);
  let directory = path.join(__dirname, 'bin');
  let binary = path.join(directory, 'argocd-cli');
  if (existsSync(binary)) return binary;

  let work;
  try {
    work = await fs.mkdtemp(path.join(directory, '.install-'));
  } catch (err) {
    if (!['EACCES', 'EPERM', 'EROFS'].includes(err.code)) throw err;
    // Global installs with lifecycle scripts disabled can be read-only at first use.
    directory = path.join(process.env.XDG_CACHE_HOME || path.join(os.homedir(), '.cache'),
                          'argocd-cli', pkg.version, target);
    binary = path.join(directory, 'argocd-cli');
    if (existsSync(binary)) return binary;
    await fs.mkdir(directory, {recursive: true});
    work = await fs.mkdtemp(path.join(directory, '.install-'));
  }

  try {
    const url = 'https://github.com/cognelis/argocd-cli/releases/download/v' + pkg.version + '/' + asset;
    const response = await download(url, {signal: AbortSignal.timeout(600_000)});
    if (!response.ok) throw new Error('Download of ' + asset + ' returned HTTP ' + response.status);
    const archive = path.join(work, asset);
    const hash = createHash('sha256');
    await pipeline(response.body, async function* (source) {
      for await (const chunk of source) {
        hash.update(chunk);
        yield chunk;
      }
    }, createWriteStream(archive, {flags: 'wx'}));
    if (hash.digest('hex') !== checksum) throw new Error('SHA-256 mismatch for ' + asset);
    execFileSync('tar', ['-xzf', archive, '-C', work, 'package/bin/argocd-cli']);
    await fs.rename(path.join(work, 'package/bin/argocd-cli'), binary);
    return binary;
  } finally {
    await fs.rm(work, {recursive: true, force: true});
  }
}

module.exports = {install};

if (require.main === module) {
  install().catch(error => { console.error(error.message); process.exitCode = 1; });
}
