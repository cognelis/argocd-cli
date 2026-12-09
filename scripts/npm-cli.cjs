#!/usr/bin/env node
'use strict';

const {install} = require('../install.cjs');

install().then(binary => {
  process.execve(binary, [binary, ...process.argv.slice(2)], process.env);
}).catch(error => { console.error(error.message); process.exitCode = 1; });
