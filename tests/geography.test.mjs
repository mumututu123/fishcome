import test from 'node:test';
import assert from 'node:assert/strict';
import { World, CONFIG, displayNick } from '../www/engine.js';
import { wrapX, worldKey, deltaX, makeTerrain, validTerrain, chooseTerrain } from '../www/geography.js';
import { fishCatalog } from '../www/fish-profile.js';
import { addFixture } from './capacity-fish.mjs';
const t = Date.now() - 1000;
test('海底生成1000列固定周期折线，深度80到100且接缝连续', () => {
  const world = new World(t), terrain = world.data.terrain; assert.equal(CONFIG.width, 1000); assert.equal(terrain.depths.length, 1000); assert(validTerrain(terrain, world.data.roots));
  assert(terrain.depths.every(depth => Number.isInteger(depth) && depth >= 80 && depth <= 100)); assert(new Set(terrain.depths).size > 1);
  for (let x = 0; x < 1000; x++) assert(Math.abs(world.floorAt(x) - world.floorAt(x + 1)) <= 1);
  assert.deepEqual(makeTerrain(terrain.seed, t), terrain); assert.equal(world.floorAt(-1), world.floorAt(999)); assert.equal(world.floorAt(1000), world.floorAt(0));
});
test('terrain validation rejects tampering and preserves the deterministic selection', () => {
  const a = new World(t), b = new World(t+1);
  const roots = { ...a.data.roots, ...b.data.roots };
  assert.deepEqual(chooseTerrain(a.data.terrain, b.data.terrain, roots), chooseTerrain(b.data.terrain, a.data.terrain, roots));
  const broken = structuredClone(a.data.terrain); broken.depths[0]++;
  assert(!validTerrain(broken, roots));
  assert.equal(wrapX(-1), 999); assert.equal(worldKey(1000, 20), worldKey(0, 20)); assert.equal(deltaX(0, 999), 1);
});
test('昵称完整写入作品及鱼谱，旧打码显示可由已知完整昵称更新而不改签名源', () => {
  assert.equal(displayNick(' 小鱼老师 '), '小鱼老师'); const world = new World(t), id = 'f'; addFixture(world, { id, actor: id, t, kind: 'fish', x: 20, y: 20, cells: [], nick: '小鱼老师' }); assert.equal(world.data.fishes[id].nick, '小鱼老师'); assert.equal(fishCatalog(world.data).get(id).nick, '小鱼老师');
  world.data.ops[id].nick = '小＊＊师'; world.data.participants[id] = '小鱼老师'; assert.equal(fishCatalog(world.data).get(id).nick, '小鱼老师'); assert.equal(world.data.ops[id].nick, '小＊＊师');
});
test('邻近海域与远处旧坐标沿用相同的循环边界和小数舍入', () => {
  for (const x of [NaN, Infinity, -Infinity, -0, '12.5', undefined,
    ...[-3000, -1000, -500, 0, 500, 1000, 2000, 5000].flatMap(edge =>
      [-1, -.5, -1e-13, -Number.EPSILON, 0, Number.EPSILON, 1e-13, .5, 1].map(offset => edge + offset))]) {
    assert(Object.is(wrapX(x), ((x % CONFIG.width) + CONFIG.width) % CONFIG.width));
  }
});
