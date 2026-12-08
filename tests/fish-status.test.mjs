import test from 'node:test';
import assert from 'node:assert/strict';
import { World } from './empty-world.mjs';
import { DAY, shanghaiDay, mealIndex, fishStatus, mergeTravel, validTravel } from '../www/fish-status.js';
import { addFixture } from './capacity-fish.mjs';
const t = Date.now() - 10000;
test('北京时间午夜分开记账，跨日后今日运动从0开始', () => {
  const before = Date.parse('2026-11-23T15:59:59.999Z'), after = before + 1;
  assert.equal(shanghaiDay(before), '2026-11-23'); assert.equal(shanghaiDay(after), '2026-11-24');
  const fish = { created: t, lastFed: t }, travel = { since: t, days: { '2026-11-23': 3 } };
  assert.equal(fishStatus(fish, travel, [], after).movement, 0);
  travel.days['2026-11-24'] = 2;
  assert.equal(fishStatus(fish, travel, [], after).movement, 2);
});
test('24小时进食窗口严格过滤边界、未来记录，并去重脱落或烧毁鱼元的历史', () => {
  const events = [{ id: 'old', reason: 'eat', target: 'fish', t: t - DAY - 1 }, { id: 'boundary', reason: 'eat', target: 'fish', t: t - DAY }, { id: 'recent', reason: 'eat', target: 'fish', t: t - DAY + 1 }, { id: 'latest', reason: 'eat', target: 'fish', t }, { id: 'future', reason: 'eat', target: 'fish', t: t + 1000 }];
  const index = mealIndex({ a: { id: 'a', kind: 'burn', path: events }, b: { id: 'b', kind: 'food', path: [events[2]] } }, t);
  const f = { created: t - 2 * DAY, lastFed: t }; assert.equal(fishStatus(f, undefined, index.get('fish'), t).meals24, 2); assert.equal(fishStatus(f, undefined, index.get('fish'), t + 1000).meals24, 2);
});
test('连续24小时未进食即饥饿，饥饿退化不会解除饥饿状态', () => {
  const f = { created: t - 2 * DAY, lastFed: t - DAY, hungerAt: t + DAY };
  assert.equal(fishStatus(f, undefined, [], t - 1).hungry, false); assert.equal(fishStatus(f, undefined, [], t).hungry, true); assert.equal(fishStatus(f, undefined, [], t + 1).hungry, true);
  f.lastFed = t; assert.equal(fishStatus(f, undefined, [], t).hungry, false);
  assert.equal(fishStatus({ created: t - DAY }, undefined, [], t).hungry, true);
});
test('ownership follows the original operation rather than the mutable pose, and dead fish leave the list', () => {
  const world = new World(t);
  addFixture(world, { id: 'own', actor: 'alice', t, kind: 'fish', x: 20, y: 20, cells: [] });
  addFixture(world, { id: 'other', actor: 'bob', t, kind: 'fish', x: 30, y: 20, cells: [] });
  world.data.fishes.other.actor = 'alice';
  assert.deepEqual(world.myFishes('alice').map(f => f.id), ['own']);
  delete world.data.fishes.own;
  assert.equal(world.myFishes('alice').length, 0);
});
test('无效运动日期、负数和无穷值被拒绝，合并不修改原始记录', () => {
  const original = { since: t, days: { '2026-11-23': 3 } }, other = { since: t + 1000, days: { '2026-11-23': 2, '2026-11-24': 4 } };
  assert.deepEqual(mergeTravel(original, other).days, { '2026-11-23': 3, '2026-11-24': 4 }); assert.equal(Object.keys(original.days).length, 1);
  for (const record of [{ since: t, days: 1 }, { since: t, days: { '2026-02-31': 1 } }, { since: t, days: { '2026-11-23': -1 } }, { since: t, days: { '2026-11-23': Infinity } }]) assert.equal(!!validTravel(record), false);
});
test('运动日期按公历校验闰年、月和日', () => {
  for (const day of ['0000-02-29', '2000-02-29', '2024-02-29', '2026-04-30', '9999-12-31']) {
    assert(validTravel({ since: t, days: { [day]: 1 } }), day);
  }
  for (const day of ['1900-02-29', '2026-02-29', '2026-04-31', '2026-00-10', '2026-01-00', '2026-13-01', '2026-01-01\n']) {
    assert(!validTravel({ since: t, days: { [day]: 1 } }), day);
  }
});
