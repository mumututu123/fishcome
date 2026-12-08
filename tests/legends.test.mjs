import test from 'node:test';
import assert from 'node:assert/strict';
import { World } from '../www/engine.js';
import { LEGEND_MODELS, modelCells, tentacleCells, atomicCells, legendaryModel } from '../www/legendary-models.js';
import { LEGENDS, legendSchedule, legendPosition, legendGeometry, capturedFish, activeLegend } from '../www/legends.js';
import { wrapX, deltaX, makeTerrain } from '../www/geography.js';

const started = Math.floor((Date.now() - 3600000) / LEGENDS.period) * LEGENDS.period, born = started - 7200000;
function fixture(kind) {
  let seed, s; do { seed = crypto.randomUUID(); s = legendSchedule({ [seed]: born }, seed, started / LEGENDS.period); } while (s?.kind !== kind);
  const w = new World(born, seed, { populate: false, ambient: false }); const e = { seed, slot: s.slot, at: started, arms: {}, minute: 0, drops: [] }; w.data.legends.events[s.id] = e; return { w, s, e };
}
test('三种形体只使用指定鱼元，八根触须独立运动，吐息只使用四个字', () => {
  for (const [kind, chars] of [['cthulhu', '克苏鲁'], ['godzilla', '哥斯拉'], ['ship', '幽灵船']]) { assert(modelCells(kind).length > 30); assert(modelCells(kind).every(c => chars.includes(c.ch))); assert.equal(new Set(modelCells(kind).map(c => c.index)).size, modelCells(kind).length); }
  const a = tentacleCells(22), b = tentacleCells(27); assert.equal(new Set(a.map(c => c.arm)).size, 8); assert.notDeepEqual(a, b);
  assert(atomicCells(29).every(c => '原子吐息'.includes(c.ch))); assert.equal(atomicCells(27).length, 0); assert.equal(atomicCells(32).length, 0);
  assert(legendaryModel('godzilla', 24).some(c => c.role === 'charge')); assert(modelCells('ship').some(c => c.y === 0));
  assert(legendaryModel('godzilla', 27).filter(c => c.role === 'charge').length > legendaryModel('godzilla', 21).filter(c => c.role === 'charge').length);
  assert(Math.max(...tentacleCells(590).map(c => Math.abs(c.x))) < Math.max(...tentacleCells(560).map(c => Math.abs(c.x))));
});
test('整海抽签概率约0.2%、0.2%、1%，形体起源、位置和时长稳定', () => {
  const count = { cthulhu: 0, godzilla: 0, ship: 0 }; for (let slot = 0; slot < 30000; slot++) { const s = legendSchedule({ sea: 0 }, 'sea', slot); if (s) { count[s.kind]++; assert.deepEqual(legendSchedule({ sea: 0 }, 'sea', slot), s); } }
  assert(count.cthulhu > 30 && count.cthulhu < 100); assert(count.godzilla > 30 && count.godzilla < 100); assert(count.ship > 220 && count.ship < 380);
  const { w, s } = fixture('cthulhu'); assert.equal(s.duration, 600000); assert.equal(legendPosition(w.data.roots, s, started + 20000).y, s.floor - 1); assert.equal(legendSchedule(w.data.roots, '__proto__', s.slot), null);
});
test('historical capture records resolve only during their active legendary event', () => {
  const { w, s, e } = fixture('cthulhu');
  e.arms[0] = { fish: 'f', at: started + 21000, x: s.x, y: s.floor - 2, cells: [] };
  assert.equal(capturedFish(w.data, 'f', started + 22000).arm, 0);
  assert.equal(capturedFish(w.data, 'f', s.ends), null);
  assert(legendGeometry(w.data, e, started + 22000).length);
});
