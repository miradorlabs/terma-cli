#!/usr/bin/env node
'use strict';

const path = require('node:path');
const { spawnSync } = require('node:child_process');

const bin = path.join(__dirname, '..', 'vendor', process.platform === 'win32' ? 'terma.exe' : 'terma');
const result = spawnSync(bin, process.argv.slice(2), { stdio: 'inherit' });
if (result.error) {
  if (result.error.code === 'ENOENT') {
    console.error('terma: binary not found; reinstall the package (npm rebuild @miradorlabs/terma) or run install.sh');
    process.exit(127);
  }
  console.error(`terma: ${result.error.message}`);
  process.exit(1);
}
if (result.signal) {
  process.kill(process.pid, result.signal);
}
process.exit(result.status ?? 1);
