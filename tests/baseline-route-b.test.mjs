import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

test('frozen M0 measurements preserve matching Node and browser workloads and metric definitions', () => {
  for (const name of ['baseline-m0-pre.json', 'baseline-m0-post.json']) {
    const report = JSON.parse(readFileSync(new URL('../tasks/' + name, import.meta.url), 'utf8'));
    assert.match(report.sha, /^[a-f0-9]{40}$/);
    assert.equal(typeof report.gitDirty, 'boolean');
    assert.equal(report.fish, report.browserFish);
    assert.equal(report.chars, report.browserChars);
    assert.deepEqual([...report.glyphs].sort(), [...report.browserGlyphs].sort());
    assert(report.glyphs.length >= 12);
    assert(Number.isFinite(report.segments.encodeGzipOnly.fullEncodeMs));
    assert(Number.isFinite(report.segments.rafFrameIntervalMs.p50Ms));
    assert(!Object.hasOwn(report.segments, 'encodeAndTransfer'));
    assert(!Object.hasOwn(report.segments, 'compositorRafTotal'));
  }
});
