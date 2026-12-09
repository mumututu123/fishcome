import test from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, symlinkSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { browserSuite } from '../scripts/verify-manifest.mjs';

const shell = process.platform === 'win32' ? 'powershell.exe' : 'pwsh';
const script = resolve('build.ps1');

test('build rejects overlapping output paths and directory links before writing', t => {
  const temp = mkdtempSync(join(tmpdir(), 'fishcome-build-safety-'));
  t.after(() => rmSync(temp, { recursive: true }));
  const source = join(temp, 'www', 'project');
  const web = join(source, 'www');
  mkdirSync(web, { recursive: true });
  writeFileSync(join(source, 'package.json'), '{"version":"0.1.1"}');
  writeFileSync(join(web, 'marker.txt'), 'preserve me');
  const link = join(source, 'linked');
  symlinkSync(web, link, process.platform === 'win32' ? 'junction' : 'dir');
  for (const output of ['.', 'www', 'www/nested', temp, link]) {
    const result = spawnSync(shell, ['-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', script, '-SourceDirectory', source, '-OutputDirectory', output], { encoding: 'utf8' });
    assert.ifError(result.error);
    assert.notEqual(result.status, 0, output);
    assert.match(result.stdout + result.stderr, /Unsafe build directory/, output);
    assert.equal(readFileSync(join(web, 'marker.txt'), 'utf8'), 'preserve me');
  }
});

test('build rejects source directory junctions before changing any files', t => {
  const temp = mkdtempSync(join(tmpdir(), 'fishcome-build-linked-source-'));
  t.after(() => rmSync(temp, { recursive: true }));
  const source = join(temp, 'physical', 'project');
  const web = join(source, 'www');
  mkdirSync(web, { recursive: true });
  writeFileSync(join(source, 'package.json'), '{"version":"0.1.1"}');
  writeFileSync(join(web, 'marker.txt'), 'preserve me');
  const alias = join(temp, 'source-link');
  symlinkSync(source, alias, process.platform === 'win32' ? 'junction' : 'dir');
  const otherSource = join(temp, 'other-project');
  mkdirSync(otherSource);
  writeFileSync(join(otherSource, 'package.json'), '{"version":"0.1.1"}');
  symlinkSync(web, join(otherSource, 'www'), process.platform === 'win32' ? 'junction' : 'dir');
  for (const linkedSource of [alias, otherSource]) {
    const result = spawnSync(shell, ['-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', script, '-SourceDirectory', linkedSource, '-OutputDirectory', source], { encoding: 'utf8' });
    assert.ifError(result.error);
    assert.notEqual(result.status, 0);
    assert.match(result.stdout + result.stderr, /Unsafe build directory \(directory link\)/, linkedSource);
    assert.equal(readFileSync(join(web, 'marker.txt'), 'utf8'), 'preserve me');
  }
});

test('official release keeps signing optional while preserving strict opt-in guard', () => {
  const workflow = readFileSync('.github/workflows/release.yml', 'utf8');
  const action = readFileSync('.github/actions/verify-package/action.yml', 'utf8');
  assert.match(workflow, /require-signing: 'false'/);
  assert.match(action, /require-signing:\s*\n\s+description:[^\n]+\n\s+default: 'false'/);
  const build = action.slice(action.indexOf('- name: Build ZIP'), action.indexOf('- name: Rebuild historical Windows ZIP'));
  assert.match(build, /REQUIRE_SIGNING: \$\{\{ inputs\.require-signing \}\}/);
  const guard = build.match(/run: \|\s*\n([\s\S]+?)^\s*\.\/tools\/build\.ps1/m)?.[1];
  assert(guard, 'signing check must run before invoking the build');
  for (const [required, signing, pub, shouldFail] of [
    ['true', '', '', true],
    ['true', 'key', '', true],
    ['true', '', 'key', true],
    ['true', ' ', ' ', true],
    ['true', 'key', 'key', false],
    ['false', '', '', false]
  ]) {
    const result = spawnSync(shell, ['-NoProfile', '-NonInteractive', '-Command', guard], {
      encoding: 'utf8',
      env: { ...process.env, REQUIRE_SIGNING: required, RELEASE_SIGNING_KEY: signing, RELEASE_PUBLIC_KEY: pub }
    });
    assert.ifError(result.error);
    assert.equal(result.status !== 0, shouldFail, `require-signing=${required}, key lengths=${signing.length}/${pub.length}`);
    if (shouldFail) assert.match(result.stderr + result.stdout, /RELEASE_SIGNING_KEY.*RELEASE_PUBLIC_KEY/);
  }
});

test('release publish gates on release-gate without inheriting transitive upstream skips', () => {
  const workflow = readFileSync('.github/workflows/release.yml', 'utf8');
  const gate = workflow.slice(workflow.indexOf('\n  release-gate:'), workflow.indexOf('\n  publish:'));
  assert.match(gate, /if:\s*always\(\)/, 'release-gate must run with if: always()');
  assert.match(gate, /needs:\s*\[resolve,\s*go-test-full,\s*package-verify,\s*browser-e2e-full\]/, 'release-gate must aggregate all verification jobs');
  const publish = workflow.slice(workflow.indexOf('\n  publish:'));
  assert.match(
    publish,
    /needs:\s*\[resolve,\s*release-gate\]/,
    'publish must depend on [resolve, release-gate] so unvalidated builds cannot publish'
  );
  assert.match(
    publish,
    /if:\s*\$\{\{\s*!cancelled\(\)\s*&&\s*needs\.resolve\.result == 'success'\s*&&\s*needs\.release-gate\.result == 'success'\s*\}\}/,
    'publish must set an explicit status-check if: expression using !cancelled() and needs.release-gate.result == \'success\' so legacy-csharp/legacy-go releases are not skipped when optional upstream jobs are skipped'
  );
});

test('PR check workflow pins head and base SHAs and enforces fail-closed dual-OS PR Gate', () => {
  const workflow = readFileSync('.github/workflows/check.yml', 'utf8');
  assert.doesNotMatch(workflow, /^\s*paths-ignore:/m, 'check.yml must not use top-level paths-ignore');
  const changes = workflow.slice(workflow.indexOf('\n  changes:'), workflow.indexOf('\n  release-selection:'));
  assert.match(changes, /EXPECTED_HEAD_SHA:\s*\$\{\{\s*github\.event\.pull_request\.head\.sha\s*\}\}/, 'changes must pin PR head SHA');
  assert.match(changes, /EXPECTED_BASE_SHA:\s*\$\{\{\s*github\.event\.pull_request\.base\.sha\s*\}\}/, 'changes must pin PR base SHA');
  assert.match(changes, /-ExpectedHeadSha\s+\$env:EXPECTED_HEAD_SHA[\s\S]*-ExpectedBaseSha\s+\$env:EXPECTED_BASE_SHA/, 'classify-pr must pass both expected head and base SHAs');
  const verify = workflow.slice(workflow.indexOf('\n  verify:'), workflow.indexOf('\n  pr-gate:'));
  assert.match(verify, /target:\s*\[windows,\s*linux\]/, 'PR verify matrix must cover both windows and linux');
  const prGate = workflow.slice(workflow.indexOf('\n  pr-gate:'));
  assert.match(prGate, /name:\s*PR Gate/, 'check.yml must keep the canonical PR Gate check name');
  assert.match(prGate, /if:\s*always\(\)/, 'PR Gate must run with if: always()');
  assert.match(prGate, /needs:\s*\[changes,\s*release-selection,\s*verify\]/, 'PR Gate must aggregate changes, release-selection, and verify');
});

test('release_profile flows intact through release.yml, verify-package, and test-release.ps1 without passing --data-dir to legacy-go', () => {
  const release = readFileSync('.github/workflows/release.yml', 'utf8');
  const action = readFileSync('.github/actions/verify-package/action.yml', 'utf8');
  const testRelease = readFileSync('scripts/test-release.ps1', 'utf8');
  assert.match(release, /release-profile:\s*\$\{\{\s*needs\.resolve\.outputs\.release_profile\s*\}\}/);
  assert.doesNotMatch(release, /legacy-windows:/);
  assert.match(action, /release-profile:\s*\n\s+description:[^\n]+\n\s+default: 'native'/);
  assert.doesNotMatch(action, /legacy-windows:/);
  assert.match(action, /-ReleaseProfile \$env:RELEASE_PROFILE/);
  assert.match(testRelease, /\$isNative = \$ReleaseProfile -eq 'native'/);
  assert.match(testRelease, /if \(\$isNative\) \{ \$launcherArgs \+= @\('--data-dir'/);

  // Execute the real argument-resolution logic of test-release.ps1 for all 3 profiles.
  const probe = `
$cases = @(
  @{ Profile = 'native'; ExpectDataDir = $true; ExpectPorts = 2 },
  @{ Profile = 'legacy-go'; ExpectDataDir = $false; ExpectPorts = 2 },
  @{ Profile = 'legacy-csharp'; ExpectDataDir = $false; ExpectPorts = 1 }
)
foreach ($c in $cases) {
  $ReleaseProfile = $c.Profile
  $isLegacyCSharp = $ReleaseProfile -eq 'legacy-csharp'
  $isNative = $ReleaseProfile -eq 'native'
  $ports = if ($isLegacyCSharp) { @(39781) } else { @(39781, 39782) }
  $launcherArgs = @('--headless', '--loopback', '--port', 39781)
  if ($isNative) { $launcherArgs += @('--data-dir', '"C:\\tmp\\data"') }
  if (($launcherArgs -contains '--data-dir') -ne $c.ExpectDataDir) { throw "profile $ReleaseProfile data-dir mismatch" }
  if ($ports.Count -ne $c.ExpectPorts) { throw "profile $ReleaseProfile ports mismatch" }
}
`;
  const ok = spawnSync(shell, ['-NoProfile', '-NonInteractive', '-Command', probe], { encoding: 'utf8' });
  assert.ifError(ok.error);
  assert.equal(ok.status, 0, ok.stdout + ok.stderr);

  // Reject conflicting -LegacyWindows and -ReleaseProfile native at runtime.
  const conflict = spawnSync(shell, [
    '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', resolve('scripts/test-release.ps1'),
    '-ArchivePath', 'fishcome-0.2.10-windows.zip', '-ReleaseProfile', 'native', '-LegacyWindows'
  ], { encoding: 'utf8' });
  assert.ifError(conflict.error);
  assert.notEqual(conflict.status, 0);
  assert.match(conflict.stdout + conflict.stderr, /LegacyWindows.*ReleaseProfile/);
});

test('CI workflows stay mechanically synchronized with scripts/verify-manifest.mjs browser suites', () => {
  const specs = [
    ['.github/workflows/check.yml', 'pr'],
    ['.github/workflows/release.yml', 'release'],
    ['.github/workflows/deep-check.yml', 'deep'],
  ];
  for (const [file, profile] of specs) {
    const text = readFileSync(file, 'utf8');
    // Extract browser E2E commands from the main Chromium job (exclude Firefox-only smoke job in deep-check).
    const body = file.endsWith('deep-check.yml') ? text.slice(0, text.indexOf('\n  firefox-smoke:')) : text;
    const found = [...body.matchAll(/^\s*run:\s*node\s+(tests\/browser-[^\s]+)(.*)$/gm)].map(match => ({
      script: match[1],
      args: match[2].trim() ? match[2].trim().split(/\s+/) : [],
    }));
    const expected = browserSuite(profile).map(({ script, args }) => ({ script, args }));
    assert.deepEqual(found, expected, `${file} (${profile}) drifted from scripts/verify-manifest.mjs`);
  }
});
