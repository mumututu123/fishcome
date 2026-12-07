import assert from 'node:assert/strict';
import test from 'node:test';
import { World, CONFIG, EYES, key } from '../www/engine.js';
import { indexSchoolBodies, lifeContext } from '../www/life.js';
import { motionOrder, writeBreedingRecord } from '../www/breeding.js';
import { BodyLayout, compileHull, fitsHullAt, sweepsHullAt } from '../www/motion-hull.js';
import { MovementGrid } from '../www/movement-grid.js';
import { foodSight } from '../www/swimming.js';
import { indexContactBodies } from '../www/breeding-contacts.js';

test('接触检测在鱼身次序变化后只重查改变的鱼，保留旧形状校验', () => {
  const first = [{ id: 'a:1', x: 0, y: 0 }], second = [{ id: 'b:1', x: 0, y: 0 }];
  const original = new BodyLayout(new Map([['a', first], ['b', second]]));
  const grid = new MovementGrid(original);
  const roster = { males: [{ id: 'a' }], females: new Set(['b']), probeCount: grid.cells.length };
  assert(indexContactBodies(grid, roster));

  const extended = [...second, { id: 'b:2', x: 1, y: 0 }];
  const layout = original.updated(new Map([['b', extended], ['a', first]]), new Set(['b']), false);
  const hull = layout.hull.bind(layout), inspected = [];
  layout.hull = cells => { inspected.push(cells); return hull(cells); };
  grid.layout = layout;
  assert(indexContactBodies(grid, roster));
  assert.deepEqual(inspected, [extended]);

  const unnamed = [{ x: 0, y: 0 }];
  const invalid = new Map([['b', extended], ['a', unnamed]]);
  grid.layout = layout.updated(invalid, new Set(['a']), false);
  assert.equal(indexContactBodies(grid, roster), false);

  const unchecked = layout.updated(invalid, new Set(['a']), false);
  grid.layout = unchecked;
  assert.equal(indexContactBodies(grid, { ...roster, probeCount: 0 }), false);
  grid.layout = unchecked.updated(new Map([['a', unnamed], ['b', second]]), new Set(['b']), false);
  assert.equal(indexContactBodies(grid, roster), false);

  grid.layout = layout.updated(new Map([['a', first]]), new Set(['b']), false);
  assert(indexContactBodies(grid, roster));
});

test('食物视线跨海缝时只查有食物的列，仍按原分区顺序返回', t => {
  const first = { x: 6, y: 11 }, seam = { x: 983, y: 9 }, shared = { x: 1, y: 12 },
    upper = { x: 982, y: -3 }, outside = { x: 90, y: 10 };
  const sight = foodSight([first, seam, shared, upper, outside]);
  const read = Map.prototype.get;
  let lookups = 0;
  const observed = t.mock.method(Map.prototype, 'get', function (key) { lookups++; return read.call(this, key); });
  const visible = sight(995, 10, 20), count = lookups;
  observed.mock.restore();
  assert.deepEqual(visible, [upper, seam, first, shared]);
  assert(count <= 11, `两列食物用了 ${count} 次查找`);
  assert.equal(sight(991, 19, 20), visible);
});

test('食物视野只保留实际范围内的鱼，横跨海缝并合并多个目标', () => {
  const grid = new MovementGrid(new BodyLayout(new Map()));
  const positions = { left: [997, 2], seam: [1, 2], pastLeft: [996, 2], pastBottom: [1, 3],
    right: [7, 10], sameSector: [5, 8], pastRight: [8, 10], pastTop: [5, 5] };
  for (const [id, [x, y]] of Object.entries(positions)) grid.update({ id, x, y, facing: 1 }, [{ x: 0, y: 0 }]);
  const candidates = grid.ownersNear([{ x: 999, y: 0 }, { x: 5, y: 8 }], 2);
  assert.deepEqual(Object.keys(positions).filter(id => candidates[grid.slots.get(id)]), ['left', 'seam', 'right', 'sameSector']);
  assert.equal(grid.ownersNear([{ x: .5, y: 3 }], 2), undefined);
});

test('旧档超大横坐标的绕海距离仍交给原判定', () => {
  const grid = new MovementGrid(new BodyLayout(new Map()));
  grid.update({ id: 'old', x: -9007199254738979, y: 20, facing: 1 }, [{ x: 0, y: 0 }]);
  assert.equal(grid.ownersNear([{ x: 2000, y: 20 }], 20), undefined);
});
import { wrapX } from '../www/geography.js';
import { WorkerSimulation } from '../www/simulation-worker.js';
import { makeFishWorld } from './capacity-fish.mjs';

test('同形鱼复用轮廓，布局缩小后旧占格仍能读取已缓存的几何', () => {
  const first = [{ x: 0, y: -0 }, { x: 1, y: 0 }];
  const second = first.map(cell => ({ ...cell }));
  const initial = new Map([['first', first], ['second', second]]);
  const old = new BodyLayout(initial);
  const same = old.hull(first);
  assert.equal(old.hull(second), same);
  assert(Object.is(same.xy[1], -0));
  assert.notEqual(old.hull([{ x: 0, y: 0 }, { x: 1, y: 0 }]), same);
  assert.equal(old.hull([{ x: 0.25, y: 0 }]), null);

  const removed = [{ x: -1, y: -2 }, { x: 0, y: -2 }];
  const full = old.updated(new Map(initial).set('removed', removed), new Set(['removed']));
  const previous = full.hull(removed);
  let layout = full;
  for (let x = 1; x <= 20; x++) {
    const body = [{ x, y: 0 }, { x: x + 1, y: 1 }];
    layout = layout.updated(new Map(initial).set('changing', body), new Set(['removed', 'changing']));
    assert(layout.hull(body));
    assert.equal(layout.hull(first), same);
    assert.equal(layout.hull(second), same);
    assert(layout.geometries.size <= 2 * layout.groups.size);
  }
  layout = layout.updated(new Map([['first', first]]), new Set(['second', 'changing']));
  assert.deepEqual([...layout.geometries.values()], [same]);
  assert.equal(full.hull(removed), previous);
});

test('游动意向跨过饥饿与换相边界，投食、改时和丢弃缓存后仍与逐鱼判向一致', () => {
  const start = Date.UTC(2025, 5, 15, 12, 17), day = 86400000;
  const reference = makeFishWorld(World, 12, 1000, { now: start, mixedGenders: true, spacingX: 3 });
  const ids = Object.keys(reference.data.fishes);
  for (const [i, id] of ids.entries()) Object.assign(reference.data.fishes[id], {
    created: start - day + (i % 3) * 350, lastFed: start - day + (i % 2 ? 750 : -500), hungerAt: start + day
  });
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  function replace(field, id, value) {
    if (value === undefined) delete reference.data[field][id];
    else reference.data[field][id] = value;
    worker.receive({ kind: 'restore', rows: [[field, id, structuredClone(value)]] });
  }
  let planned = false;
  for (let step = 1; step <= 38; step++) {
    if (step === 8) {
      const fish = reference.data.fishes[ids[1]];
      replace('fishes', fish.id, { ...fish, lastFed: reference.data.tick, created: fish.created - 3000 });
    }
    if (step === 13) replace('chars', 'food', { id: 'food', kind: 'food', entity: '',
      x: 999, y: 5, ch: '*', color: '#fff', born: reference.data.tick, fall: 0, moveAt: reference.data.tick, path: [] });
    if (step === 19 && reference.data.chars.food?.kind === 'food') replace('chars', 'food', undefined);
    if (step === 25) {
      reference.data.tick -= 1500;
      worker.receive({ kind: 'restore', rows: [], previous: { tick: reference.data.tick }, foodRevision: 0 });
    }
    if (step === 32 && worker.world.movingPopulation) delete worker.world.movingPopulation.grid.intentPlan;
    const base = reference.data.tick;
    reference.step(base + 500);
    worker.receive({ kind: 'step', base, names: [], foods: [] });
    planned ||= !!worker.world.movingPopulation?.grid.intentPlan;
    assert.deepEqual(JSON.parse(JSON.stringify(worker.world.data)), JSON.parse(JSON.stringify(reference.data)), '第 ' + step + ' 步');
  }
  assert(planned);
});

test('只更新共同的避让顺序时，原位复用每条鱼尚未换相的游动方向', t => {
  const boundary = Date.UTC(2025, 5, 15, 12, 17), base = boundary - 1000;
  const reference = makeFishWorld(World, 12, 1000, { now: base });
  for (const fish of Object.values(reference.data.fishes)) {
    fish.created = fish.lastFed = boundary - CONFIG.hunger - 3000;
    fish.hungerAt = boundary + CONFIG.hunger;
  }
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  function step() {
    const previous = reference.data.tick;
    reference.step(previous + CONFIG.step);
    worker.receive({ kind: 'step', base: previous, names: [], foods: [] });
    assert.deepEqual(JSON.parse(JSON.stringify(worker.world.data)), JSON.parse(JSON.stringify(reference.data)));
  }
  step();
  const packed = worker.world.currentSwimColumns().grid;
  assert.equal(packed.runs.list[0].allWander, true);
  const aim = t.mock.method(packed, 'aim', packed.aim);
  step();
  assert.equal(aim.mock.callCount(), 0);
});

test('稳定的批次直接写入紧凑避让方向，剩余鱼仍逐条选方向', t => {
  const at = Date.UTC(2025, 5, 15, 12, 17);
  const reference = makeFishWorld(World, 12, 1000, { now: at, spacingX: 3 });
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const world = worker.world;
  indexSchoolBodies(world, world.movementGrid(world.fishGroups()).layout).denseCrowd = true;
  function step(foods = []) {
    const base = reference.data.tick;
    const swims = [];
    for (const [id, food] of foods) reference.data.chars[id] = structuredClone(food);
    reference.step(base + CONFIG.step, swims);
    const cut = worker.receive({ kind: 'step', base, names: [], foods });
    const ids = Object.keys(reference.data.fishes);
    assert.deepEqual(cut.patch.swims?.map(rows => rows.map(ref => ids[ref] ?? ref)), swims.length ? swims : undefined);
    assert.deepEqual(JSON.parse(JSON.stringify(world.data)), JSON.parse(JSON.stringify(reference.data)));
  }
  step();
  const packed = world.currentSwimColumns().grid;
  const aim = t.mock.method(packed, 'aim', packed.aim);
  step();
  assert.equal(aim.mock.callCount(), 1, '仅缺少近邻的一条鱼需要逐条选方向');
  aim.mock.resetCalls();
  const food = { id: 'food', kind: 'food', entity: '', x: 0, y: 4, ch: '*', color: '#fff',
    born: world.data.tick, fall: 0, moveAt: world.data.tick, path: [] };
  step([[food.id, food]]);
  const bulk = packed.runs.list.reduce((sum, run) => sum + run.lastRank - run.rank, 0);
  assert(aim.mock.callCount() > 0 && aim.mock.callCount() < bulk, '食物附近逐条选方向，远处复用避让方向');
});

test('已入册鱼身可直接用眼睛追食，原地改字后只重查改过的鱼', t => {
  const at = Date.UTC(2025, 5, 15, 12, 17);
  const reference = makeFishWorld(World, 12, 1000, { now: at });
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const hasEye = t.mock.method(EYES, 'has', EYES.has);
  const food = { id: 'food', x: 5, y: 9, kind: 'food', entity: '', ch: '*', color: '#fff', born: at, fall: 0, moveAt: at, path: [] };

  function step(foods, budget) {
    const base = reference.data.tick;
    for (const [id, cell] of foods) reference.data.chars[id] = structuredClone(cell);
    hasEye.mock.resetCalls();
    worker.receive({ kind: 'step', base, names: [], foods });
    assert.equal(hasEye.mock.callCount(), budget);
    reference.step(base + CONFIG.step);
    assert.deepEqual(JSON.parse(JSON.stringify(worker.world.data)), JSON.parse(JSON.stringify(reference.data)));
  }
  step([[food.id, food]], 0);
  const id = Object.keys(reference.data.fishes)[0] + ':0';
  reference.data.chars[id].ch = worker.world.data.chars[id].ch = '尾';
  step([], 2);
  step([], 0);
});

test('可转移的泳姿、独立观察与后续鱼位修正使用各自正确的鱼行', () => {
  const at = Date.UTC(2025, 5, 15, 12), reference = makeFishWorld(World, 24, 1000, { now: at });
  const ids = Object.keys(reference.data.fishes);
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const observe = w => lifeContext(w, w.data.tick, w.sceneryMap(), w.fishGroups()).points;
  const positions = points => [...points].map(([id, p]) => [id, p.x, p.y]);
  let retained, original;
  for (let step = 0; step < 7; step++) {
    for (const w of [reference, worker.world]) {
      const fish = w.data.fishes[ids[3]];
      if (step === 1) { fish.cx = 0.3; fish.cy = 0.7; }
      if (step === 2) { fish.x += 0.25; fish.facing *= -1; }
      if (step === 3) { fish.x = Math.round(fish.x); fish.lastFed = w.data.tick; }
      if (step === 4) {
        delete w.data.fishes[ids[1]];
        delete w.data.chars[ids[1] + ':0'];
        delete w.data.chars[ids[1] + ':1'];
      }
      if (step === 5) w.data.fishes[ids[6]] = { ...w.data.fishes[ids[6]], x: 973 };
    }
    const base = reference.data.tick;
    reference.step(base + 500);
    const reply = worker.receive({ kind: 'step', base, names: [], foods: [] });
    const wire = reply.patch.tables.fishes.motion;
    assert(wire?.length);
    wire.fill(999);
    structuredClone(wire, { transfer: [wire.buffer] });
    assert.deepEqual(positions(observe(worker.world)), positions(observe(reference)), '鱼体中心第 ' + step + ' 步');
    assert.deepEqual(JSON.parse(JSON.stringify(worker.world.data)), JSON.parse(JSON.stringify(reference.data)), '生态第 ' + step + ' 步');
    if (step === 0) { retained = observe(worker.world); original = positions(retained); }
    assert.deepEqual(positions(retained), original);
  }
});

test('旧坐标回到普通行、配对开始结束、暂时投食和修改余量后，仍逐鱼按当前的食物和游向前进', () => {
  const at = Date.UTC(2025, 5, 15, 12) + 1200;
  const reference = makeFishWorld(World, 32, 1000, { now: at, spacingX: 10, mixedGenders: true });
  const fish = Object.values(reference.data.fishes);
  for (const row of fish) { row.created = at - 2 * 86400000; row.lastFed = at - 86400001; }
  fish[0].x += 3000;
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  for (let step = 0; step < 10; step++) {
    for (const w of [reference, worker.world]) {
      if (step === 1) w.data.chars.bait = {
        id: 'bait', kind: 'food', entity: '', x: 24, y: 11, ch: '*', color: '#fff', born: at, fall: 0, moveAt: at, path: []
      };
      if (step === 2) delete w.data.chars.bait;
      if (step === 3) writeBreedingRecord(w.data.breeding, '临时配对', {
        id: '临时配对', male: fish[10].id, female: fish[11].id, started: at, ends: at + 60000, at, status: 'active', motion: { cx: 0, cy: 0 }
      });
      if (step === 4) w.data.fishes[fish[7].id].cx = 1.8;
      if (step === 5) writeBreedingRecord(w.data.breeding, '临时配对', { ...w.data.breeding['临时配对'], at: w.data.tick, status: 'cancelled' });
      if (step === 6) w.data.fishes[fish[9].id].lastFed = w.data.tick;
    }
    const base = reference.data.tick, swims = [];
    reference.step(base + 500, swims);
    const { patch } = worker.receive({ kind: 'step', base, names: [], foods: [] });
    assert.deepEqual((patch.swims || []).map(ids => ids.map(i => typeof i === 'number' ? fish[i].id : i)), swims);
    assert.deepEqual(JSON.parse(JSON.stringify(worker.world.data)), JSON.parse(JSON.stringify(reference.data)), '第 ' + step + ' 步');
  }
});

test('亲鱼跨海界平移、转身、被分开或恢复旧小数位置，联合鱼体始终与重新摆放相同', () => {
  const world = new World(100, 'test', { populate: false });
  const male = { id: 'a' }, female = { id: 'b' };
  world.data.fishes = { a: male, b: female };
  world.data.breeding = { pair: { id: 'pair', status: 'active', male: 'a', female: 'b', started: 100, motion: { cx: 0, cy: 0 } } };
  const groups = new Map([
    ['a', [{ id: 'eye', ch: 'O', x: -1, y: 0 }, { id: 'tail', ch: '鱼', x: 1, y: 1 }]],
    ['b', [{ id: 'brow', ch: '头', x: 0, y: -1 }]]
  ]);
  const layout = new BodyLayout(groups), roster = [male, female];
  world.stableFishRoster = () => roster;
  const fresh = { data: world.data };
  for (const [mx, my, mf, fx, fy, ff] of [
    [998, 50, 1, 1, 50, 1], [999, 51, 1, 2, 51, 1], [0, 52, 1, 3, 52, 1],
    [10, 51, -1, 7, 51, -1], [11, 51, -1, 500, 52, 1], [10.3, 51.25, -1, 8.4, 52.25, 1],
    [12, 50, 1, 15, 50, 1]
  ]) {
    Object.assign(male, { x: mx, y: my, facing: mf });
    Object.assign(female, { x: fx, y: fy, facing: ff });
    assert.deepEqual(motionOrder(world, groups, layout), motionOrder(fresh, groups, new BodyLayout(groups)));
  }
});

test('相同配对每步取新位置，亲鱼替换、配对结束和鱼序更换即时生效', () => {
  const world = new World(100, 'test', { populate: false });
  const groups = new Map();
  for (const [i, id] of ['a', 'b', 'c', 'd', 'e', 'f'].entries()) {
    world.data.fishes[id] = { id, x: i * 3, y: 10, facing: 1 };
    groups.set(id, [{ id: id + '-eye', ch: 'O', x: 0, y: 0 }]);
  }
  const layout = new BodyLayout(groups);
  world.stableFishRoster = () => Object.values(world.data.fishes);
  const pair = { id: 'cc', male: 'a', female: 'e', status: 'active', started: 100 };
  writeBreedingRecord(world.data.breeding, 'cc', pair);
  const assertOrder = (singles = layout.ordered) => {
    const actual = motionOrder(world, groups, layout, singles);
    assert.deepEqual(actual, motionOrder({ data: world.data }, groups, new BodyLayout(groups), singles));
    return actual;
  };
  const initial = assertOrder();
  const lastPose = initial.find(([id]) => id === 'cc')[2].fish;
  world.data.fishes.a.x++;
  world.data.fishes.e.x++;
  assert.notEqual(assertOrder().find(([id]) => id === 'cc')[2].fish.x, lastPose.x);
  pair.female = 'b';
  assert.deepEqual(assertOrder().map(row => row[0]), ['c', 'cc', 'd', 'e', 'f']);
  writeBreedingRecord(world.data.breeding, 'cc', { ...pair, status: 'cancelled' });
  assert.deepEqual(assertOrder().map(row => row[0]), ['a', 'b', 'c', 'd', 'e', 'f']);
  writeBreedingRecord(world.data.breeding, 'cc', { ...pair, male: 'c' });
  assertOrder(layout.ordered.filter(([id]) => id !== 'e'));
  delete world.data.fishes.c;
  assertOrder();
});

test('逐行转身和占位与逐鱼元判定一致，包括越界、重叠、食物和鱼体内部空隙', () => {
  const world = new World(100, 'test', { populate: false });
  const shapes = [
    [[-2, 0], [-1, -1], [0, 0], [1, 1], [2, 1]],
    [[0, 0], [0, 0]],
    [[0, 0], [5, 0], [4, 1]]
  ].map(body => body.map(([x, y]) => ({ x, y })));
  for (const facing of [-1, 1]) for (const cells of shapes) {
    const hull = compileHull(cells), grid = world.movementGrid(new Map());
    for (const base of [0, 123, 999]) for (const depth of [0, 23, world.floorAt(base) - 1]) {
      const pose = { id: 'a', x: base, y: depth, facing };
      for (const obstacle of ['scene', 'food', 'grass', 'fish', 'pair', 'overlap']) {
        for (let i = -5; i <= 5; i++) {
          const x = base + i, y = depth + i % 2, k = key(x, y);
          const scenery = new Map(), food = new Set(), grass = [], owners = new Map();
          if (obstacle === 'scene') scenery.set(k, {});
          if (obstacle === 'grass') grass.push({ kind: 'seaweed', x: Number(k.split(',')[0]), y });
          if (obstacle === 'food' || grass.length) food.add(k);
          if (['fish', 'pair', 'overlap'].includes(obstacle)) {
            const ids = obstacle === 'overlap' ? ['a', 'b', 'c'] : ['b'];
            for (const id of ids) grid.add(x, y, id);
            owners.set(k, new Set(ids));
          }
          world.data.breeding.a = obstacle === 'pair' ? { status: 'active', male: 'a', female: 'b' } : undefined;
          grid.prepareMovement(world.data, scenery, food, grass);
          const expectedFit = world.canOccupy(pose, cells, scenery, owners, food);
          assert.equal(world.canOccupy(pose, cells, scenery, grid, food, hull), expectedFit, JSON.stringify({ pose, cells, obstacle, x, y }));
          const turning = new Map(scenery);
          if (grass.length) turning.set(k, {});
          const a = { ...pose }, b = { ...pose };
          const expectedTurn = world.turn(b, cells, turning, owners);
          assert.equal(world.turn(a, cells, turning, grid, hull.bounds, hull), expectedTurn, JSON.stringify({ pose, cells, obstacle, x, y }));
          assert.deepEqual(a, b);
          if (obstacle !== 'pair') {
            const slot = grid.slot(pose.id);
            assert.equal(fitsHullAt(hull, pose.x, pose.y, facing, grid, slot), expectedFit);
            assert.equal(sweepsHullAt(hull, pose.x, pose.y, facing, grid, slot), expectedTurn);
          }
          grid.clear(x, y);
        }
      }
    }
  }
  assert.equal(compileHull([{ x: .25, y: 1 }]), null);
  assert.equal(compileHull([{ x: -501, y: 0 }, { x: 499, y: 0 }]), null);
});

test('平移或翻转空心鱼体后，全海占格与逐格重新摆放一致', () => {
  let seed = 0x188bb70b;
  const random = limit => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
    return (seed >>> 16) % limit;
  };
  for (const x of [0, 999, 100 + random(800)]) for (const facing of [-1, 1]) {
    const body = [];
    for (let y = -1; y <= 1; y++) for (let x = -1; x <= 1; x++) {
      if (x || y) body.push({ x, y });
    }
    body.push({ x: 2, y: random(3) - 1 });
    const start = { id: 'swimmer', x, y: 10 + random(60), facing };
    const layout = new BodyLayout(new Map([[start.id, body]])), hull = layout.hull(body);
    const updated = new MovementGrid(layout), rebuilt = new MovementGrid(layout);
    const neighbor = { id: 'neighbor', x: wrapX(x + 8), y: start.y, facing: 1 };
    const singleCell = [{ x: 0, y: 0 }];
    for (const turns of [false, true]) for (const dx of [-1, 0, 1]) for (const dy of [-1, 0, 1]) {
      const turnOffset = turns ? facing * (hull.bounds.minX + hull.bounds.maxX) : 0;
      const next = { ...start, x: wrapX(x + turnOffset + dx), y: start.y + dy, facing: turns ? -facing : facing };
      for (const grid of [updated, rebuilt]) {
        grid.cells.fill(0);
        grid.update(neighbor, singleCell);
      }
      updated.update(start, body);
      updated.moveFish(next, body, start.x, start.y, facing, hull, updated.slots.get(start.id));
      rebuilt.update(next, body);
      assert.deepEqual(updated.cells, rebuilt.cells, JSON.stringify({ start, next }));
    }
  }
});
test('后台绝食日程跟随旧档、投喂、鱼行回填与绝食后延期，缺失行程按原顺序补齐', () => {
  const now = Date.UTC(2025, 5, 15, 12, 17);
  const reference = makeFishWorld(World, 4, 1000, { now, mixedGenders: true });
  reference.ambient = false;
  const [legacy, eater, due, missing] = Object.keys(reference.data.fishes);
  for (const fish of Object.values(reference.data.fishes)) {
    fish.hungerAt = now + 60000;
    fish.lastFed = now - 86400000;
  }
  delete reference.data.fishes[legacy].hungerAt;
  delete reference.data.travel[missing];
  reference.data.fishes[eater].hungerAt = now + 500;
  reference.data.chars.bait = { id: 'bait', kind: 'food', entity: '', payer: 'local', x: 8, y: 3,
    ch: '*', color: '#ffffff', created: now, born: now, fall: 0, moveAt: now, path: [] };
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: false });
  worker.receive({ kind: 'ready' });
  function advance() {
    const base = reference.data.tick;
    reference.step(base + 500);
    worker.receive({ kind: 'step', base, names: [], foods: [] });
    for (const key of ['fishes', 'chars', 'travel']) {
      assert.equal(JSON.stringify(worker.world.data[key]), JSON.stringify(reference.data[key]), key);
    }
  }
  advance();
  assert.equal(worker.world.data.chars.bait.entity, eater);
  assert.equal(worker.world.data.fishes[eater].hungerAt, now + 500 + 86400000);
  assert.equal(worker.world.data.travel[missing].since, now + 500);
  assert.equal(worker.world.hungerDue(now + 1000), false);

  const replacement = { ...reference.data.fishes[due], hungerAt: now + 1000 };
  reference.data.fishes[due] = replacement;
  worker.receive({ kind: 'restore', rows: [['fishes', due, structuredClone(replacement)]] });
  assert.equal(worker.world.hungerDue(now + 1000), true);
  advance();
  assert(Object.values(worker.world.data.chars).some(c => c.path.some(event => event.reason === 'starve')));
  assert.equal(worker.world.hungerDue(now + 1500), false);

  delete reference.data.travel[legacy];
  worker.receive({ kind: 'restore', rows: [['travel', legacy, undefined]] });
  advance();
  assert.equal(worker.world.data.travel[legacy].since, now + 1500);
});
