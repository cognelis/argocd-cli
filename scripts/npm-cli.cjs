#!/usr/bin/env node
'use strict';

const name = `@cognelis/argocd-cli-${process.platform}-${process.arch}`;
let binary;
try {
  binary = require.resolve(`${name}/bin/argocd-cli`);
} catch (error) {
  if (error.code !== 'MODULE_NOT_FOUND') throw error;
  console.error(`Missing ${name}. Install @cognelis/argocd-cli with npm --include=optional.`);
  process.exit(1);
}
if (typeof process.execve !== 'function') {
  console.error('argocd-cli requires Node.js 22.15 or newer to start the native binary.');
  process.exit(1);
}
process.execve(binary, [binary, ...process.argv.slice(2)], process.env);
