// Single source of truth for the browser E2E verification matrix shared by
// local scripts/verify.mjs and GitHub Actions workflows (check, release, deep-check).
export function browserSuite(profile) {
  const fullScale = profile === 'release' || profile === 'deep' || profile === 'local-perf';
  const skipFirefox = profile === 'pr' || profile === 'release' || profile === 'deep';
  return [
    { script: 'tests/browser-migrate-native.cjs', args: [] },
    { script: 'tests/browser-save.cjs', args: [] },
    { script: 'tests/browser-frame-rate.cjs', args: [] },
    { script: 'tests/browser-webgl2.cjs', args: fullScale ? [] : ['--mode=functional'] },
    { script: 'tests/browser-diagnostics.cjs', args: [] },
    { script: 'tests/browser-startup-reconnect.cjs', args: [] },
    { script: 'tests/browser-archive-continuity.cjs', args: [] },
    { script: 'tests/browser-fish-capacity.cjs', args: fullScale ? ['1000', '10'] : ['120', '5'] },
    { script: 'tests/browser-creator-beads.cjs', args: [] },
    { script: 'tests/browser-smoke.cjs', args: [], env: skipFirefox ? { TIDE_SKIP_FIREFOX: '1' } : {} },
  ];
}
