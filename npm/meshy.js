#!/usr/bin/env node
'use strict';

// The meshy-cli npm package carries no binary of its own. Each supported
// platform has a package holding the meshy binary built for it, listed in
// optionalDependencies with os and cpu set, so npm installs only the one that
// matches this machine. This file finds that binary and runs it with the
// arguments, streams and environment it was given, plus the name of this
// package.

const childProcess = require('child_process');
const fs = require('fs');
const path = require('path');

const manifest = require('../package.json');

const PLATFORM_PACKAGE_PREFIX = '@meshy-ai/cli-';

function fail(message) {
  process.stderr.write('meshy-cli: ' + message + '\n');
  process.exit(1);
}

function binaryPath() {
  const name = PLATFORM_PACKAGE_PREFIX + process.platform + '-' + process.arch;
  const optional = manifest.optionalDependencies || {};
  if (!Object.prototype.hasOwnProperty.call(optional, name)) {
    const supported = Object.keys(optional)
      .map((dep) => dep.slice(PLATFORM_PACKAGE_PREFIX.length))
      .join(', ');
    fail(
      'there is no build for ' + process.platform + '-' + process.arch +
        ' (builds: ' + supported + ').'
    );
  }
  let dir;
  try {
    dir = path.dirname(require.resolve(name + '/package.json'));
  } catch (err) {
    fail(
      name + ', the package that holds the binary for this platform, is not installed. ' +
        'npm leaves it out when optional dependencies are omitted (--omit=optional, ' +
        '--no-optional, or omit=optional in .npmrc); reinstall ' + manifest.name +
        ' without that setting.'
    );
  }
  return path.join(dir, 'bin', process.platform === 'win32' ? 'meshy.exe' : 'meshy');
}

const binary = binaryPath();
const args = process.argv.slice(2);
// The binary names this package in its notice of a newer release:
// meshy-cli and @meshy-ai/cli install the same bins, and npm will not
// replace a bin the other one installed.
const env = Object.assign({}, process.env, { MESHY_CLI_NPM_PACKAGE: manifest.name });

// Where Node can replace this process with the binary (POSIX, Node 22.15 and
// later), it does: signals, the exit status and the process id are then the
// binary's own. execve aborts Node with a native stack trace instead of
// throwing when it fails, so the binary is checked first.
if (process.platform !== 'win32' && typeof process.execve === 'function') {
  try {
    fs.accessSync(binary, fs.constants.X_OK);
  } catch (err) {
    fail('cannot run ' + binary + ': ' + err.message);
  }
  process.execve(binary, [binary].concat(args), env);
}

// Otherwise the binary runs as a child process.
//
// Ctrl-C (and Ctrl-Break on Windows, and a hang-up) reach every process in
// the terminal's foreground group (on Windows, every process attached to the
// console), the binary included, so this process only
// waits for the binary to finish. Passing them on as well would deliver each
// one twice, and the binary takes a second interrupt as "stop at once". A
// terminate signal is usually sent to this process alone, so it is passed on
// (POSIX only: on Windows, terminating this process runs no handler, and the
// binary keeps running).
// The handlers go in before the binary starts: a signal that arrived between
// the two would otherwise end this process and leave the binary running.
let child;
for (const signal of ['SIGINT', 'SIGHUP', 'SIGBREAK']) {
  process.on(signal, () => {});
}
process.on('SIGTERM', () => child.kill('SIGTERM'));

child = childProcess.spawn(binary, args, { stdio: 'inherit', env });
child.on('error', (err) => fail('cannot run ' + binary + ': ' + err.message));
child.on('exit', (code, signal) => {
  if (signal) {
    // End the same way the binary did, so the caller sees the signal.
    process.removeAllListeners(signal);
    process.kill(process.pid, signal);
    return;
  }
  process.exit(code);
});
