import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

const root = path.resolve(import.meta.dirname, '..');
const windows = process.platform === 'win32';
const [command, ...flags] = process.argv.slice(2);
const perf = command === 'full' && flags.length === 1 && flags[0] === '--perf';

if (!['quick', 'full', 'release'].includes(command) || (flags.length && !perf)) {
  console.error('Usage: node scripts/verify.mjs quick | full [--perf] | release');
  process.exit(1);
}

function run(name, executable, args, env = {}) {
  console.log(`\n=== ${name} ===`);
  const result = spawnSync(executable, args, {
    cwd: root,
    env: { ...process.env, ...env },
    stdio: 'inherit',
  });
  if (result.status !== 0) {
    process.exitCode = result.status ?? 1;
    throw new Error(`${name} failed: ${result.error?.message ?? result.signal ?? `exit ${result.status}`}`);
  }
}

function node(name, args, env) {
  run(name, process.execPath, args, env);
}

function powershell(name, args, env) {
  run(name, windows ? 'powershell.exe' : 'pwsh',
    [...(windows ? ['-NoProfile', '-ExecutionPolicy', 'Bypass'] : ['-NoProfile']), '-File', ...args], env);
}

function unitTests(full) {
  const files = fs.readdirSync(path.join(root, 'tests'))
    .filter(name => name.endsWith('.test.mjs')).sort()
    .map(name => `tests/${name}`);
  node('JS unit tests', ['--test', ...files]);
  node('Release cleanup tests', ['--test', 'tests/release-cleanup.test.cjs']);
  powershell('Release workflow tests', ['./tests/release-workflow.ps1']);
  run('Packaging tests', 'go', ['-C', 'scripts/packaging', 'test', './...']);
  run('Go tests', 'go', ['test', ...(full ? ['-p', '1', '-count=1'] : ['-short']), './...']);
}

function browserTests() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'fishcome-verify-'));
  const launcher = path.join(dir, `fishcome-test-launcher${windows ? '.exe' : ''}`);
  try {
    run('Build shared test launcher', 'go', ['build', '-o', launcher, './launcher'], { CGO_ENABLED: '0' });
    const env = { TIDE_TEST_LAUNCHER: launcher };
    const browsers = [
      ['tests/browser-migrate-native.cjs'],
      ['tests/browser-save.cjs'],
      ['tests/browser-frame-rate.cjs'],
      perf ? ['tests/browser-webgl2.cjs'] : ['tests/browser-webgl2.cjs', '--mode=functional'],
      ['tests/browser-diagnostics.cjs'],
      ['tests/browser-startup-reconnect.cjs'],
      ['tests/browser-archive-continuity.cjs'],
      ['tests/browser-fish-capacity.cjs', ...(perf ? ['1000', '10'] : ['120', '5'])],
      ['tests/browser-creator-beads.cjs'],
      ['tests/browser-smoke.cjs'],
    ];
    for (const args of browsers) node(args[0], args, env);
  } finally {
    fs.rmSync(launcher, { force: true });
    fs.rmdirSync(dir);
  }
}

function releaseTests() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'fishcome-verify-'));
  const envFile = path.join(dir, 'github-env');
  let archive;
  try {
    fs.writeFileSync(envFile, '');
    powershell(`Build release (${process.platform} only)`, ['./build.ps1'], { GITHUB_ENV: envFile });
    archive = fs.readFileSync(envFile, 'utf8').match(/^RELEASE_ARCHIVE=(.+)$/m)?.[1];
    if (!archive || !fs.existsSync(archive) || !fs.statSync(archive).isFile()) {
      throw new Error('Build release failed: RELEASE_ARCHIVE does not identify an existing file');
    }
  } finally {
    fs.rmSync(envFile, { force: true });
    fs.rmdirSync(dir);
  }

  powershell('Verify release archive', ['./scripts/test-release.ps1', '-ArchivePath', archive]);
  const env = { RELEASE_SIGNING_KEY: '', RELEASE_PUBLIC_KEY: '' };
  node('Launcher hot-update', ['tests/hot-update-launcher.cjs'], env);
  node('Hot-update', ['tests/hot-update.cjs'], env);
  if (windows) node('Legacy Windows hot-update', ['tests/hot-update-legacy-windows.cjs'], env);
  console.log('\n仅验证当前系统的打包和热更新，不替代 npm run verify:full 或跨系统构建检查。');
  console.log('请手动检查桌面托盘，并在启动器运行时执行 node tests/served-ui.cjs。');
}

const started = Date.now();
try {
  if (command === 'release') {
    releaseTests();
  } else {
    unitTests(command === 'full');
    if (command === 'full') browserTests();
  }
} catch (error) {
  console.error(error.message);
  process.exitCode ||= 1;
} finally {
  console.log(`\n${command} ${process.exitCode ? 'failed' : 'passed'} in ${((Date.now() - started) / 1000).toFixed(1)}s`);
}
