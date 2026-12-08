import test from 'node:test';
import { addFixture } from './capacity-fish.mjs';
import assert from 'node:assert/strict';
import { World, clone, hash } from '../www/engine.js';
import { EVENTS, EVENT_KINDS, eventSchedule, eventPosition, eventLetter, radioLines, radioTranscript } from '../www/random-events.js';
import { eventGlyphs } from '../www/random-event-visuals.js';

import { pairKey } from '../www/ambient-view.js';
const t = Math.floor((Date.now() - 24 * 3600000) / EVENTS.period) * EVENTS.period;
function make() { return new World(t, crypto.randomUUID(), { populate: false }); }
const cells = [{ x: 0, y: 0, ch: 'o', color: '#88aacc' }, { x: 1, y: 0, ch: '鱼', color: '#88aacc' }];
function populated(w) {
  const at = w.data.tick, fishes = [];
  for (let i = 0; i < 4; i++) { const id = crypto.randomUUID(); addFixture(w, { id, kind: 'fish', actor: `author-${i}`, nick: '鱼', t: at, x: 370 + i * 3, y: 24, cells, cost: 2, gender: 'male' }); fishes.push(id); }
  for (const a of fishes) for (const b of fishes) if (a < b) w.data.life.bonds[pairKey(a, b)] = { a, b, seconds: 50, run: 0, at, lastNear: at };
  for (let i = 0; i < 5; i++) w.data.chars[`grass-${i}`] = { id: `grass-${i}`, kind: 'seaweed', x: 373 + i, y: 28, created: at - 3600000, wild: { source: 'floor:373' }, path: [], ch: '草', color: '#88aa88' };
  return fishes;
}
function schedule(w, kind, rare) { let slot = Math.floor(w.data.tick / EVENTS.period) + 1, found; do { found = eventSchedule(w.data.roots, w.id, slot++); } while (!found || found.kind !== kind || rare !== undefined && found.rare !== rare); return found; }
test('整片海稳定抽签，八类与稀有变体均可出现，事件间有安静间隔', () => {
  const roots = { sea: 0 }, counts = new Map(), rare = new Set(); let occurred = 0;
  for (let slot = 0; slot < 10000; slot++) {
    const s = eventSchedule(roots, 'sea', slot); assert.deepEqual(eventSchedule(clone(roots), 'sea', slot), s); if (!s) continue;
    occurred++; counts.set(s.kind, (counts.get(s.kind) || 0) + 1); if (s.rare) rare.add(s.kind); assert(s.duration <= 60000 && EVENTS.period - s.duration >= 300000);
  }
  assert.deepEqual(new Set(counts.keys()), new Set(EVENT_KINDS)); assert.deepEqual(rare, new Set(EVENT_KINDS)); assert(occurred > 4000 && occurred < 5000);
  assert.equal(eventSchedule(roots, 'unknown', 1), null); assert.equal(eventSchedule(roots, '__proto__', 1), null); assert.equal(eventSchedule(roots, 'sea', -1), null);
});
test('所有事件有对应画面；字符、碰撞、余额与食物数量不因视觉事件增加', () => {
  for (const kind of EVENT_KINDS) {
    const w = make(); populated(w); const before = { counts: w.counts(), chars: Object.keys(w.data.chars), wallet: w.wallet('author-0') };
    const s = schedule(w, kind); const event = { at: s.started, x: 370, y: 24, direction: 1, fishes: Object.keys(w.data.fishes), plants: Object.keys(w.data.chars).filter(id => id.startsWith('grass-')) };
    const full = { ...event, ...s }; assert(eventGlyphs(w.data, full, s.started + 4000).length > 0, kind);
    assert.equal(eventGlyphs(w.data, full, s.started - 1).length, 0); assert.equal(eventGlyphs(w.data, full, s.started + s.duration).length, 0);
    assert.deepEqual({ counts: w.counts(), chars: Object.keys(w.data.chars), wallet: w.wallet('author-0') }, before);
  }
});
test('漂流瓶与流星支持环形接缝，稀有来信与电台文字稳定', () => {
  const w = make(), normal = schedule(w, 'bottle', false), rare = schedule(w, 'bottle', true), rareRadio = schedule(w, 'radio', true);
  assert.deepEqual(eventLetter(rare), { text: '？', author: '全文完' }); assert(eventLetter(normal).text.length > 5); assert.equal(eventLetter(clone(normal)).text, eventLetter(normal).text);
  assert.match(radioLines(rareRadio).at(-1), /吃草/);
  assert.equal(radioTranscript(rareRadio, rareRadio.started - 1).length, 0); assert.equal(radioTranscript(rareRadio, rareRadio.started + 8000).length, 2); assert.equal(radioTranscript(rareRadio, rareRadio.started + 22000).length, 4);
  const p = eventPosition({ ...normal, x: 999, y: 5, direction: 1 }, normal.started + 10000); assert(p.x >= 0 && p.x < 10);
  const star = schedule(w, 'meteor'); const trail = eventGlyphs(w.data, { ...star, at: star.started, x: 999, y: 2, direction: 1 }, star.started + 8000); assert(trail.every(g => g.x >= 0 && g.x < 1000));
});
test('world hash retains its JS unicode values', () => {
  assert.equal(hash('鱼🐟'), 2963087020);
  assert.equal(hash('鱼🐟', 0), 3839220913);
  assert.equal(hash(String.fromCharCode(0xd800, 0x61, 0xdc00)), 420870318);
});
