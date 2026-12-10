import assert from 'node:assert/strict';
import { globSync, readFileSync } from 'node:fs';
import test from 'node:test';
import { parse } from 'yaml';
import { browserSuite } from '../scripts/verify-manifest.mjs';

function readYaml(file) {
  return parse(readFileSync(file, 'utf8'));
}

for (const file of globSync(['.github/workflows/*.{yml,yaml}', '.github/actions/**/action.{yml,yaml}'])) {
  test(`GitHub Actions 配置可以解析 · ${file}`, () => readYaml(file));
}

test('发布任务把已识别的启动器版本类型传给解包验收', () => {
  const release = readYaml('.github/workflows/release.yml');
  const verify = release.jobs['package-verify'].steps.find(step => step.uses === './tools/.github/actions/verify-package');
  assert.equal(verify.with['release-profile'], '${{ needs.resolve.outputs.release_profile }}');
  assert.equal(verify.with['legacy-windows'], undefined);
  const action = readYaml('.github/actions/verify-package/action.yml');
  assert.equal(action.inputs['release-profile'].default, 'native');
  assert.equal(action.inputs['legacy-windows'], undefined);
  const smoke = action.runs.steps.find(step => step.run?.startsWith('./tools/scripts/test-release.ps1 '));
  assert.equal(smoke.env.RELEASE_PROFILE, '${{ inputs.release-profile }}');
  assert.match(smoke.run, /-ReleaseProfile\s+\$env:RELEASE_PROFILE\b/);
});

for (const [workflow, job, profile, directory] of [
  ['check', 'verify', 'pr', 'source'],
  ['release', 'browser-e2e-full', 'release', 'source'],
  ['deep-check', 'browser-e2e-full', 'deep', '.'],
]) {
  test(`${workflow} 的浏览器检查与本地清单一致`, () => {
    const { steps } = readYaml(`.github/workflows/${workflow}.yml`).jobs[job];
    const found = steps.filter(step => step.run?.startsWith('node tests/browser-'));
    assert.deepEqual(found.map(step => ({
      command: step.run,
      directory: step['working-directory'] ?? '.',
      env: step.env ?? {},
      condition: step.if,
    })), browserSuite(profile).map(({ script, args, env }) => ({
      command: ['node', script, ...args].join(' '), directory, env: env ?? {}, condition: undefined,
    })));
  });
}
