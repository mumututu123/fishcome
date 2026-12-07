import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import { World } from '../www/engine.js';
import { ContactField } from '../www/contact-field.js';
import { compileHull } from '../www/motion-hull.js';
import { packedGrid, singlePose, swimHeading, swimOne } from '../www/swim-kernel.js';

test('配送的游动程序由当前源码生成', async () => {
  const load = name => readFile(new URL(name, import.meta.url), 'utf8');
  const inputs = createHash('sha256');
  for (const path of ['../native/swimming.c', '../native/contacts.c']) inputs.update((await load(path)).replaceAll('\r\n', '\n'));
  const hash = inputs.digest('hex');
  assert((await load('../www/swim-program.js')).split('\n')[0].trimEnd().endsWith(' SHA-256 ' + hash),
    '修改游动规则后请运行 node scripts/build-swimming.mjs 重建浏览器产物');
});

test('旧小数位置保留负零，失败的转身保留原朝向并尝试避让', () => {
  const fish = { x: 2.25, y: -0, facing: 1, cx: 0, cy: 0 };
  const fits = (x, y) => x === 2.25 && y === 1;
  const path = swimOne(fish, 3.25, 0.5, 2, 2, { dx: -1, dy: 0 }, 0, true, { turns: () => false, fits });
  assert.deepEqual([...singlePose], [2.25, 1, 1, 0, 0]);
  assert.equal(path, 7);
  assert.equal(swimOne(fish, 3.25, 0.5, 2, 2, { dx: -1, dy: 0 }, 0, false, { turns: () => false, fits }), 4 | 16);
  assert(Object.is(singlePose[1], -0));
  assert.equal(singlePose[0], 2.25);
});

test('游动表扩容后保留即时占格，跨海界的下一条鱼能看见前一条', () => {
  const world = new World(100, 'test', { populate: false });
  const shape = [{ x: 0, y: 0 }], hull = compileHull(shape);
  const east = { id: 'east', x: 999, y: 10, facing: 1 };
  const west = { id: 'west', x: 1, y: 10, facing: -1 };
  const grid = world.movementGrid(new Map());
  grid.update(east, shape);
  grid.update(west, shape);
  grid.prepareMovement(world.data, new Map(), new Set(), []);
  const first = packedGrid(grid, 1);
  const large = packedGrid(grid, 10000);
  assert.equal(first, large);
  for (const [i, fish] of [east, west].entries()) {
    large.put(i, { hull, fish, slot: grid.slot(fish.id), speedX: 2, speedY: 2 }, swimHeading({ dx: fish.facing, dy: 0 }), 0);
  }
  large.advance(2, 0.5, 0, 0b11100100);
  assert.deepEqual([...grid.get(0, 10)], ['east']);
  assert.deepEqual([...grid.get(1, 9)], ['west']);
  assert.equal(grid.get(999, 10), undefined);
});

test('逐鱼和批量游动共用障碍表，障碍移走和扩容后仍按当前地形和食物避让', () => {
  const world = new World(100, 'test', { populate: false }), grid = world.movementGrid(new Map());
  const reef = new Map([['100,10', {}]]), food = new Map([['101,10', 1]]);
  grid.prepareMovement(world.data, reef, food, []);
  const packed = packedGrid(grid, 1);
  const first = grid.obstacles, at = (x, y) => y * 1000 + x;
  assert(first.buffer === packed.program.memory.buffer, '普通与批量游动应共用同一张障碍表');
  assert.equal(first[at(100, 10)], 3);
  assert.equal(first[at(101, 10)], 1);

  grid.prepareMovement(world.data, new Map(), new Map([['999,11', 1]]), [{ kind: 'seaweed', x: -1, y: 11 }]);
  assert(grid.obstacles === first, '只更改动态障碍时应复用已分配的内存');
  assert.equal(first[at(100, 10)], 0);
  assert.equal(first[at(101, 10)], 0);
  assert.equal(first[at(999, 11)], 3);
  grid.prepareMovement(world.data, new Map(), new Map(), [{ kind: 'seaweed', x: -1, y: 11 }]);
  assert.equal(first[at(999, 11)], 2, '拿走食物后仍应保留同一格的海草');

  const originalBuffer = first.buffer;
  const grown = packedGrid(grid, 30000);
  assert.equal(grown, packed);
  assert(grid.obstacles.buffer !== originalBuffer, '压测行数应触发真正的内存扩容');
  assert(grid.obstacles.buffer === grown.program.memory.buffer);
  assert.equal(grid.obstacles[at(999, 11)], 2);
  const beforeContact = grid.obstacles.buffer;
  const contact = new ContactField(grid, Uint8Array.of(0), new Map());
  assert(contact.buffer !== beforeContact, '接触检查应再次扩容');
  assert(grid.obstacles.buffer === contact.buffer);
  assert.equal(grid.obstacles[at(999, 11)], 2);
  const depths = world.data.terrain.depths.map((depth, x) => x === 8 ? 10 : depth);
  grid.prepareMovement({ ...world.data, terrain: { ...world.data.terrain, depths } }, new Map(), new Map(), []);
  assert.equal(grid.obstacles[at(999, 11)], 0);
  assert.equal(grid.obstacles[at(8, 10)], 3);

  const fish = { id: 'fish', x: 998, y: 11, facing: 1 }, shape = [{ x: 0, y: 0 }];
  grid.update(fish, shape);
  grown.put(0, { fish, hull: compileHull(shape), slot: grid.slot(fish.id), speedX: 2, speedY: 2 },
    swimHeading({ dx: 1, dy: 0 }), 0);
  grown.advance(1, 0.5, 0, 0b11100100);
  assert.deepEqual(grid.get(999, 11), new Set([fish.id]), '批量游动能立即通过刚清掉障碍的位置');
});

test('批量写方向时告知逐鱼回退哪些鱼已经查过避让', () => {
  const world = new World(100, 'test', { populate: false });
  const grid = world.movementGrid(new Map());
  grid.prepareMovement(world.data, new Map(), new Map(), []);
  const packed = packedGrid(grid, 3);
  packed.aim(0, swimHeading({ dx: 1, dy: 0 }));
  const order = ['still', 'blocked', 'food'].map((id, rank) => [id, [], null, { fish: { id }, rank, slot: rank }]);
  const checks = [], fallback = [];
  function escape(id) {
    checks.push(id);
    if (id === 'still') return 0;
  }
  function aim(entry, row, prepare, checkEscape) {
    fallback.push([entry[0], row, prepare, checkEscape]);
    packed.aim(row, 1);
  }
  assert.equal(packed.aimAvoidance(0, order, 0, 3, Uint8Array.of(0, 0, 1), escape, aim), false);
  assert.equal(packed.words[packed.inputOffset / 4 + 6], 0);
  assert.deepEqual(checks, ['still', 'blocked']);
  assert.deepEqual(fallback, [['blocked', 1, false, false], ['food', 2, false, true]]);
});

test('已有批次只改本步的游动方向和避让顺序，保留每条鱼自己的避让种子', () => {
  const world = new World(100, 'test', { populate: false });
  const shape = [{ x: 0, y: 0 }], hull = compileHull(shape);
  const fishes = [
    { id: 'first', x: 100, y: 10, facing: 1 },
    { id: 'second', x: 200, y: 10, facing: 1 }
  ];
  const grid = world.movementGrid(new Map());
  for (const fish of fishes) grid.update(fish, shape);
  grid.prepareMovement(world.data, new Map([['101,10', {}], ['201,10', {}]]), new Set(), []);
  const packed = packedGrid(grid, fishes.length);
  for (const [row, fish] of fishes.entries()) {
    packed.put(row, { hull, fish, slot: grid.slot(fish.id), speedX: 2, speedY: 2 }, 0, row);
  }
  // Slots 0 and 1 prefer north and south respectively. No fish moves yet.
  packed.advance(fishes.length, 0.5, 0, 0b11100100);
  for (const fish of fishes) assert.deepEqual(grid.get(fish.x, fish.y), new Set([fish.id]));

  for (const [row] of fishes.entries()) packed.aim(row, swimHeading({ dx: 1, dy: 0 }));
  // Change both priorities without replacing either fish's row.
  packed.advance(1, 0.5, 0, 0b11010010);
  packed.advance(1, 0.5, 1, 0b11010010);
  assert.deepEqual(grid.get(99, 10), new Set(['first']));
  assert.deepEqual(grid.get(200, 9), new Set(['second']));
  assert.equal(grid.get(100, 10), undefined);
  assert.equal(grid.get(200, 10), undefined);
});
