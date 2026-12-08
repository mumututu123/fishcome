import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { World, CONFIG, clone, hash } from '../www/engine.js';
import { restoreCheckpoint } from '../www/lifecycle.js';
import { LIFE, personality, personalityText, weatherAt, indexSchoolBodies, prepareDenseNeighbors, lifeContext, updateLife, idleMotion, fishLifeText, recordStory, withStoryBatch, mergeLife, newLife, validateLife, spawnPlankton, openPlanktonCells, planktonSource, validPlankton, freshPlankton, pairKey, storiesFor, storyText, returnStory } from '../www/life.js';
import { fishCatalog } from '../www/fish-profile.js';
import { swimHeading } from '../www/swim-kernel.js';
const t = Math.floor((Date.now() - 3600000) / 180000) * 180000 + 80000;

test('一批故事中再次遇到已裁掉或保留的同一条，与逐条裁剪顺序一致', () => {
  const a = { data: { life: newLife(t) } }, b = { data: { life: newLife(t) } };
  const write = (id, at) => { recordStory(a, 'meal', id, at); recordStory(b, 'meal', id, at); };
  withStoryBatch(b, () => {
    for (let i = 0; i <= LIFE.storyLimit; i++) write(String(i), t + i);
    write('0', t + 2000);
    write('1', t);
    write('7', t + 2000);
    write('7', t);
    write('new', t);
  });
  assert.deepEqual(Object.entries(b.data.life.stories), Object.entries(a.data.life.stories));
});

test('许多鱼同时结识伙伴时，新增故事只在一批结束后排序', t => {
  const w = { data: { life: newLife(1000) } }, compare = String.prototype.localeCompare;
  const ids = Array.from({ length: 2400 }, (_, i) => `fish-${String(2400 - i).padStart(4, '0')}`);
  let comparisons = 0;
  t.mock.method(String.prototype, 'localeCompare', function (...args) {
    comparisons++;
    return compare.apply(this, args);
  });
  withStoryBatch(w, record => {
    for (const id of ids) record(w, 'friend', id, 1000, { other: 'neighbor' });
    assert.equal(comparisons, 0, '处理本批不同故事时无需反复排序');
  });
  const expected = ids.reverse().slice(0, LIFE.storyLimit).map(id => `friend:${id}:neighbor`);
  assert.deepEqual(Object.keys(w.data.life.stories), expected);
});

test('密集鱼群只保留规定数量的关系，已熟悉的鱼即使最终被裁掉也能留下故事', () => {
  const at = Date.UTC(2025, 5, 15, 12, 17);
  const w = new World(at, 'stable', { populate: false });
  const points = new Map(Array.from({ length: 160 }, (_, i) => {
    const id = 'fish-' + String(159 - i).padStart(3, '0');
    w.data.fishes[id] = { id, x: i, y: 15 };
    return [id, w.data.fishes[id]];
  }));
  const neighbors = new Map(), allKeys = new Set();
  for (const [id] of points) {
    const others = [...points.values()].filter(f => f.id !== id);
    neighbors.set(id, others);
    for (const fish of others) allKeys.add(pairKey(id, fish.id));
  }
  const lastPair = pairKey('fish-158', 'fish-159');
  w.data.life.bonds[lastPair] = { a: 'fish-158', b: 'fish-159', at, seconds: LIFE.familiar - 1, lastNear: at, run: 0 };
  updateLife(w, at + 1000, { neighbors, points, scenes: new Map() });
  const expected = [...allKeys].sort((a, b) => a.localeCompare(b)).slice(0, LIFE.bondLimit);
  assert.deepEqual(Object.keys(w.data.life.bonds), expected);
  assert(!w.data.life.bonds[lastPair]);
  assert(w.data.life.stories['friend:fish-158:fish-159']);
});

test('有序关系写入自己的鱼对记录，并保留普通存档字典', () => {
  const w = new World(t, 'bond-order', { populate: false }), key = 'bond-first|bond-second';
  const context = { orderedPairs: true, scenes: new Map(), visitBonds(visit) { visit('bond-first', 'bond-second', key); } };
  Object.defineProperty(Object.prototype, key, { configurable: true, set() { assert.fail('不能将鱼对写入继承的属性'); } });
  try {
    updateLife(w, t + 1000, context);
    const bonds = w.data.life.bonds;
    assert.equal(Object.getPrototypeOf(bonds), Object.prototype);
    assert.deepEqual(Object.keys(bonds), [key]);
    assert.deepEqual(bonds[key], { a: 'bond-first', b: 'bond-second', seconds: 1, at: t + 1000, lastNear: t + 1000, run: 0 });
  } finally { delete Object.prototype[key]; }
});

test('关系表已满时只检查还会产出故事或保留记录的旧鱼对', () => {
  const at = 1796627880000, now = at + 1000;
  const w = new World(at, 'bond-order', { populate: false });
  w.data.life.eventThrough[w.id] = Infinity;
  for (const [a, seconds, lastAt] of [
    ['stranger', LIFE.familiar - 1.25, at],
    ['new-friend', LIFE.familiar - 0.75, at],
    ['future', 1, now + 1000]
  ]) {
    w.data.life.bonds[pairKey(a, 'partner')] = { a, b: 'partner', at: lastAt, seconds, lastNear: lastAt, run: 0 };
  }
  const checks = [];
  updateLife(w, now, {
    orderedPairs: true, scenes: new Map(),
    visitBonds(visit) {
      for (let i = 0; i < LIFE.bondLimit; i++) visit('new', 'fish-' + i, 'new|fish-' + i);
    },
    visiblePair(a) { checks.push(a); return a !== 'future'; },
    orderEncounters: encounters => Array.from(encounters, story => ({ story }))
  });
  assert.deepEqual(checks, ['new-friend', 'future']);
  assert(w.data.life.stories['friend:new-friend:partner']);
  assert.equal(w.data.life.bonds[pairKey('future', 'partner')].at, now + 1000);
  assert.equal(Object.keys(w.data.life.bonds).length, LIFE.bondLimit);
});
const cell = (x, y, ch = 'o') => ({ x, y, ch, color: '#88aacc' });
function world() { return new World(t, crypto.randomUUID(), { populate: false }); }
function fish(w, x = 20, y = 20, actor = 'alice', id = crypto.randomUUID(), ch = 'o') {
  assert(w.apply({ id, actor, nick: actor, name: '小鱼', t, kind: 'fish', x, y, cells: [cell(0, 0, ch), cell(1, 0, ch)], cost: 2 }).ok); return id;
}
function scene(w, x, y) { const id = crypto.randomUUID(); assert(w.apply({ id, actor: 'maker', t, kind: 'scene', x, y, cells: [cell(0, 0, '#'), cell(0, 1, '#')], cost: 2 }).ok); return id; }
function context(w, now) { return lifeContext(w, now, w.sceneryMap(), w.fishGroups()); }
function track(w, seconds, start = t) { for (let i = 1; i <= seconds; i++) updateLife(w, start + i * 1000, context(w, start + i * 1000)); }
function source(w) { return { roots: w.data.roots, ops: w.data.ops, breeding: w.data.breeding }; }
function weatherTime(w, type) { let now = Math.ceil((t + 180000) / LIFE.weatherPeriod) * LIFE.weatherPeriod; while (weatherAt(w.data, now).type !== type) now += LIFE.weatherPeriod; return now; }

test('繁殖合体的虚拟鱼无需查找整海普通队形，实际游动方向保持一致', () => {
  const w = world(), at = Math.ceil(t / 60000) * 60000;
  for (const [index, x] of [10, 18, 26].entries()) fish(w, x, 20, 'school-' + index);
  const center = { x: 20, y: 23 }, pair = { ...center, id: 'breed:virtual', created: t, facing: 1 };
  const eager = context(w, at), expected = idleMotion(w, pair, at, eager, center);
  assert.equal(eager.school.size, 3);
  const groups = w.fishGroups(), working = lifeContext(w, at, w.sceneryMap(), groups, w.bodyLayout(groups));
  Object.defineProperty(working, 'school', { get() { throw new Error('虚拟鱼没有普通队形'); } });
  assert.deepEqual(idleMotion(w, pair, at, working, center), expected);
});

test('海中没有活动配对时，计算队形无需逐条查询配对', () => {
  const w = world(), at = Math.ceil(t / 60000) * 60000;
  const ids = [10, 18, 26].map(x => fish(w, x, 20));
  w.breedingState = () => assert.fail('空配对表不需要逐条查询');
  const school = context(w, at).school;
  assert.equal(school.size, 3);
  assert.equal(school.get(ids[0]), school.get(ids[1]));
  assert.equal(school.get(ids[0]), school.get(ids[2]));
});

test('密集队形只为实际查询到的领队计算游向', () => {
  const at = Date.UTC(2025, 5, 15, 12, 17);
  const w = new World(at, 'formation', { populate: false }), groups = new Map();
  for (let i = 0; i < 1200; i++) {
    const id = 'fish-' + String(i).padStart(4, '0');
    w.data.fishes[id] = { id, x: i % 250 * 4, y: 20 + Math.floor(i / 250) * 3, facing: 1, lastFed: at, created: at };
    groups.set(id, [cell(0, 0)]);
  }
  const layout = w.bodyLayout(groups), scenery = new Map();
  const roster = Object.values(w.data.fishes);
  w.stableFishRoster = () => roster;
  const expected = lifeContext(w, at, scenery, groups).school;
  indexSchoolBodies(w, layout).denseCrowd = true;
  const working = lifeContext(w, at, scenery, groups, layout);
  const id = 'fish-1199';
  let slotReads = 0;
  for (const point of working.points.values()) {
    const slot = point.slot;
    Object.defineProperty(point, 'slot', { get() { slotReads++; return slot; } });
  }
  assert(expected.has(id));
  assert.deepEqual(working.schoolFor(working.points.get(id)), expected.get(id));
  assert(slotReads < 10, `密集开阔水域按批次计算队形，读取序号 ${slotReads} 次`);
  assert.equal(layout.school.leaders.filter(Boolean).length, 1);
  for (const point of working.points.values()) assert.deepEqual(working.schoolFor(point), expected.get(point.id));
  assert.deepEqual([...working.school], [...expected]);
});

test('开启同游的第一步未查询队形时仍提前准备第二步', () => {
  const w = world(), groups = new Map(), first = Math.ceil(t / 60000) * 60000 + 300;
  const second = first + CONFIG.step;
  w.data.tick = first;
  for (const [i, id] of ['a', 'b', 'c'].entries()) {
    w.data.fishes[id] = { id, x: 20 + 3 * i, y: 20, facing: 1, lastFed: first, created: first };
    groups.set(id, [cell(0, 0)]);
  }
  const layout = w.bodyLayout(groups), roster = Object.values(w.data.fishes), scenery = new Map();
  const doubles = Float64Array.from(roster.flatMap(fish => [fish.x, fish.y, fish.facing, 0, 0]));
  const columns = { grid: { doubles, poseOffset: 0 }, index: Uint32Array.of(1, 2, 3) };
  w.stableFishRoster = () => roster;
  w.swimOrdinal = id => roster.findIndex(fish => fish.id === id);
  w.currentSwimColumns = () => columns;
  w.movingPopulation = { grid: { layout }, groups };
  w.fishGroups = () => groups;
  const geometry = indexSchoolBodies(w, layout);
  geometry.denseCrowd = true;
  lifeContext(w, first, scenery, groups, layout).packedAvoidance();
  prepareDenseNeighbors(w, second);
  assert.ok(geometry.prepared?.schools, '最近一步未用队形也能为空闲时之后的首次查询备好结果');
  const next = lifeContext(w, second, scenery, groups, layout);
  assert.equal(next.schoolFor(next.points.get('b'))?.leader, 'a');
});

test('空闲时建立的近邻和队形只复用在仍持有同一轮鱼位的结算', () => {
  const w = world(), groups = new Map(), at = Math.ceil(t / 60000) * 60000;
  w.data.tick = at - CONFIG.step;
  for (const [i, id] of ['left', 'middle', 'right'].entries()) {
    w.data.fishes[id] = { id, x: 20 + 2 * i, y: 20, facing: 1, lastFed: at, created: at };
    groups.set(id, [cell(0, 0)]);
  }
  const roster = Object.values(w.data.fishes), layout = w.bodyLayout(groups), scenery = new Map();
  w.stableFishRoster = () => roster;
  const ordinals = new Map(roster.map((fish, i) => [fish.id, i]));
  w.swimOrdinal = id => ordinals.get(id);
  const poses = Float64Array.from(roster.flatMap(fish => [fish.x, fish.y, fish.facing, 0, 0]));
  let columns = { grid: { doubles: poses, poseOffset: 0 }, index: Uint32Array.of(1, 2, 3) };
  w.currentSwimColumns = () => columns;
  w.movingPopulation = { grid: { layout }, groups };
  w.fishGroups = () => w.movingPopulation.groups;
  const geometry = indexSchoolBodies(w, layout);
  geometry.denseCrowd = true;
  lifeContext(w, at - CONFIG.step, scenery, groups, layout).packedAvoidance();
  const program = geometry.crowdIndex.program;
  let schoolRuns = 0, bondRuns = 0;
  geometry.crowdIndex.program = { ...program,
    school_leaders(...args) { schoolRuns++; return program.school_leaders(...args); },
    bond_neighbors(...args) { bondRuns++; return program.bond_neighbors(...args); } };
  w.data.tick = at + CONFIG.step;
  prepareDenseNeighbors(w, at + 2 * CONFIG.step);
  assert.equal(Boolean(geometry.prepared?.schools), false, '同游期间上一轮未用队形时只准备近邻');
  w.data.tick = at - CONFIG.step;
  w.data.life.at = at - 1000;
  prepareDenseNeighbors(w, at);
  const bondsPrepared = bondRuns;
  let bondKeyReads = 0;
  const bondKeys = geometry.pairNames;
  const readBondKey = bondKeys.get.bind(bondKeys);
  bondKeys.get = key => { bondKeyReads++; return readBondKey(key); };
  assert.ok(geometry.prepared?.schools, '进入新的同游时段前即准备第一轮队形');
  let reads = 0;
  const middle = geometry.points.get('middle');
  let x = middle.x;
  Object.defineProperty(middle, 'x', { get() { reads++; return x; }, set(value) { x = value; } });
  const current = lifeContext(w, at, scenery, groups, layout);
  assert.equal(current.schoolFor(middle).leader, 'left');
  assert.equal(schoolRuns, 1, '首步直接使用空闲时准备的队形');
  assert.equal(current.packedAvoidance()('middle', w.data.fishes.middle), swimHeading({ dx: 1, dy: 0 }));
  assert.equal(reads, 0, '相同鱼位的近邻读取直接复用空闲时的索引');
  const bonds = [];
  current.visitBonds((_a, _b, key) => bonds.push(key));
  assert.deepEqual(bonds, ['left|middle', 'left|right', 'middle|right']);
  assert(bondsPrepared > 0 && bondRuns === bondsPrepared, '只在空闲时查询已有鱼位之间的近邻');
  assert.equal(bondKeyReads, 0, '已核过的候选无需在结算里重新查找伙伴键');
  prepareDenseNeighbors(w, at);
  const distantWall = new Map([['800,20', { scene: { id: 'far', x: 800, y: 20 }, cell: cell(0, 0) }]]);
  const runsBeforeDistantWall = bondRuns, nextBonds = [];
  lifeContext(w, at, distantWall, groups, layout).visitBonds((_a, _b, key) => nextBonds.push(key));
  assert.deepEqual(nextBonds, bonds);
  assert.equal(bondRuns, runsBeforeDistantWall, '远处出现造景仍复用未被挡住的有序候选');
  prepareDenseNeighbors(w, at);
  const wall = new Map([['21,20', { scene: { id: 'wall', x: 21, y: 20 }, cell: cell(0, 0) }]]);
  const blockedBonds = [];
  lifeContext(w, at, wall, groups, layout).visitBonds((_a, _b, key) => blockedBonds.push(key));
  assert.deepEqual(blockedBonds, ['middle|right'], '实际出现的新墙仍会阻断相处观察');
  w.data.life.at = at;

  w.data.tick = at;
  const next = at + CONFIG.step;
  const available = geometry.crowdIndex.available, fill = available.fill.bind(available);
  let resets = 0;
  available.fill = (...args) => { resets++; return fill(...args); };
  prepareDenseNeighbors(w, next);
  assert.ok(geometry.prepared?.schools, '上一轮确实查过队形时提前准备下一轮');
  const nearbyWall = { id: 'beside', x: 21, y: 21 }, resetsAfterPrepare = resets;
  const beside = lifeContext(w, next, new Map([['21,21', { scene: nearbyWall, cell: cell(0, 0) }]]), groups, layout);
  assert.equal(beside.schoolFor(middle).leader, 'left');
  assert.equal(resets, resetsAfterPrepare, '近处有造景但没有挡住所选同伴时不用重算队形');

  prepareDenseNeighbors(w, next);
  const divider = { id: 'divider', x: 21, y: 20 };
  const dividerScenery = new Map([['21,20', { scene: divider, cell: cell(0, 0) }]]);
  const blocked = lifeContext(w, next, dividerScenery, groups, layout);
  assert.equal(blocked.schoolFor(middle), undefined);
  assert.equal(blocked.packedAvoidance()('middle', w.data.fishes.middle), undefined);
  assert.equal(blocked.crowdedNeighbor(middle).id, 'right');

  w.sceneryMap = () => dividerScenery;
  lifeContext(w, at, dividerScenery, groups, layout).schoolFor(middle);
  prepareDenseNeighbors(w, next);
  const resetsBeforeStep = resets;
  reads = 0;
  const unchanged = lifeContext(w, next, new Map(dividerScenery), groups, layout);
  assert.equal(reads, 0, '未变的占位与障碍无需再次逐鱼检查视线范围');
  assert.equal(unchanged.schoolFor(middle), undefined);
  assert.equal(resets, resetsBeforeStep, '预备时已检查过同一处障碍，结算无需重新分组');
  const oldDistant = new Map(dividerScenery).set('35,20', { scene: { id: 'far', x: 35, y: 20 }, cell: cell(0, 0) });
  const newDistant = new Map(dividerScenery).set('34,20', { scene: { id: 'far', x: 34, y: 20 }, cell: cell(0, 0) });
  w.sceneryMap = () => oldDistant;
  lifeContext(w, at, oldDistant, groups, layout).schoolFor(middle);
  prepareDenseNeighbors(w, next);
  const beforeDistantMove = resets;
  assert.equal(lifeContext(w, next, newDistant, groups, layout).schoolFor(middle), undefined);
  assert.equal(resets, beforeDistantMove, '移动未挡过候选鱼的障碍不必让全海重新分组');
  w.sceneryMap = () => dividerScenery;
  lifeContext(w, at, dividerScenery, groups, layout).schoolFor(middle);
  prepareDenseNeighbors(w, next);
  const cleared = lifeContext(w, next, new Map([['21,21', { scene: nearbyWall, cell: cell(0, 0) }]]), groups, layout);
  assert.equal(cleared.schoolFor(middle).leader, 'left', '障碍在结算前移开时须恢复完整选择');
  const besideOnly = new Map([['21,21', { scene: nearbyWall, cell: cell(0, 0) }]]);
  w.sceneryMap = () => besideOnly;
  assert.equal(lifeContext(w, at, besideOnly, groups, layout).schoolFor(middle).leader, 'left');
  prepareDenseNeighbors(w, next);
  const newlyBlocked = new Map(besideOnly).set('21,20', dividerScenery.get('21,20'));
  assert.equal(lifeContext(w, next, newlyBlocked, groups, layout).schoolFor(middle), undefined, '新障碍挡住所选同伴时须重新分组');

  const soloTick = at + 18000;
  w.data.tick = soloTick - CONFIG.step;
  w.sceneryMap = () => distantWall;
  prepareDenseNeighbors(w, soloTick);
  assert.equal(geometry.prepared?.schools, undefined);
  reads = 0;
  const solo = lifeContext(w, soloTick, new Map(distantWall), groups, layout);
  assert.equal(reads, 0, '单独游动时也复用已核实的障碍范围');
  assert.equal(solo.packedAvoidance()('middle', w.data.fishes.middle), swimHeading({ dx: 1, dy: 0 }));

  w.data.tick = at;
  w.sceneryMap = () => scenery;

  prepareDenseNeighbors(w, next);
  reads = 0;
  w.data.fishes.middle.x = poses[5] = 100;
  columns = { ...columns };
  const edited = lifeContext(w, next, scenery, groups, layout);
  assert.equal(edited.schoolFor(middle), undefined);
  assert.equal(edited.packedAvoidance()('middle', w.data.fishes.middle), undefined);
  assert(reads > 0, '权威鱼位改变后重新读取鱼体中心');

  const fed = new Map(groups);
  fed.set('middle', [cell(0, 0), cell(1, 0)]);
  const afterMeal = layout.updated(fed, new Set(['middle']), true);
  w.movingPopulation = { grid: { layout: afterMeal }, groups: fed };
  w.data.tick = next;
  const after = next + CONFIG.step;
  prepareDenseNeighbors(w, after);
  assert.equal(geometry.prepared?.groups, fed, '已确认的进食改变鱼身后仍可在空闲时准备近邻');
  assert.equal(middle.halfWidth, 0.5);
  assert.equal(lifeContext(w, after, scenery, fed, afterMeal).packedAvoidance()('middle', w.data.fishes.middle), undefined);

  w.data.tick = after;
  lifeContext(w, after, scenery, fed, afterMeal).schoolFor(middle);
  const later = after + CONFIG.step;
  prepareDenseNeighbors(w, later);
  assert.ok(geometry.prepared?.schools);
  const beforeEdit = schoolRuns;
  const editedBodies = new Map(fed);
  editedBodies.set('middle', [cell(0, 0), cell(2, 0)]);
  const afterEdit = afterMeal.updated(editedBodies, new Set(['middle']), true);
  assert.equal(lifeContext(w, later, scenery, editedBodies, afterEdit).schoolFor(middle), undefined);
  assert.equal(schoolRuns, beforeEdit + 1, '队形预先算好后再改变鱼身，旧队形不得覆盖新鱼身');
});

test('移开挡住靠前候选的墙后，即使原入选路径全通，也要换下替补鱼', () => {
  const w = world(), groups = new Map(), at = Math.ceil(t / 60000) * 60000;
  w.data.tick = at - CONFIG.step;
  const positions = [['a', 100, 20], ['b', 102, 20], ['c', 99, 20], ['d', 100, 18], ['e', 100, 22], ['f', 104, 22]];
  for (const [id, x, y] of positions) {
    w.data.fishes[id] = { id, x, y, facing: 1, lastFed: at, created: at };
    groups.set(id, [cell(0, 0)]);
  }
  const layout = w.bodyLayout(groups), roster = Object.values(w.data.fishes);
  const doubles = Float64Array.from(roster.flatMap(({ x, y }) => [x, y, 1, 0, 0]));
  const columns = { grid: { doubles, poseOffset: 0 }, index: Uint32Array.of(1, 2, 3, 4, 5, 6) };
  const wall = new Map([['101,20', { scene: { id: 'wall', x: 101, y: 20 }, cell: cell(0, 0) }]]);
  w.stableFishRoster = () => roster;
  w.swimOrdinal = id => roster.findIndex(fish => fish.id === id);
  w.currentSwimColumns = () => columns;
  w.movingPopulation = { grid: { layout }, groups };
  w.fishGroups = () => groups;
  w.sceneryMap = () => wall;
  indexSchoolBodies(w, layout).denseCrowd = true;
  const warm = lifeContext(w, w.data.tick, wall, groups, layout);
  warm.packedAvoidance();
  const formed = lifeContext(w, at, wall, groups);
  assert.equal(formed.school.get('b'), undefined);
  assert.equal(formed.school.get('f').leader, 'a');
  prepareDenseNeighbors(w, at);
  const clear = lifeContext(w, at, new Map(), groups, layout);
  assert.equal(clear.schoolFor(clear.points.get('b'))?.leader, 'a');
  assert.equal(clear.schoolFor(clear.points.get('f')), undefined);
});

test('移动障碍只重算受影响领队以后的队形，之前落单的鱼仍可入队', () => {
  const w = world(), groups = new Map(), at = Math.ceil(t / 60000) * 60000;
  w.data.tick = at - CONFIG.step;
  const positions = [['a', 5, 20], ['b', 6, 20], ['c', 7, 20],
    ['d', 90, 20], ['e', 100, 20], ['f', 110, 20], ['g', 111, 20], ['h', 112, 20]];
  for (const [id, x, y] of positions) {
    w.data.fishes[id] = { id, x, y, facing: 1, lastFed: at, created: at };
    groups.set(id, [cell(0, 0)]);
  }
  const roster = Object.values(w.data.fishes), layout = w.bodyLayout(groups);
  const doubles = Float64Array.from(roster.flatMap(({ x, y }) => [x, y, 1, 0, 0]));
  const columns = { grid: { doubles, poseOffset: 0 }, index: Uint32Array.from(roster, (_, i) => i + 1) };
  const wallAt = x => new Map([[`${x},20`, { scene: { id: 'moving-wall', x, y: 20 }, cell: cell(0, 0) }]]);
  w.stableFishRoster = () => roster;
  w.swimOrdinal = id => roster.findIndex(fish => fish.id === id);
  w.currentSwimColumns = () => columns;
  w.movingPopulation = { grid: { layout }, groups };
  w.fishGroups = () => groups;
  indexSchoolBodies(w, layout).denseCrowd = true;

  for (const [before, after] of [[95, 101], [101, 95], [95, 89]]) {
    const previous = wallAt(before), current = wallAt(after);
    const expected = lifeContext(w, at, current, groups).school;
    w.sceneryMap = () => previous;
    lifeContext(w, w.data.tick, previous, groups, layout).packedAvoidance();
    prepareDenseNeighbors(w, at);
    const prepared = lifeContext(w, at, current, groups, layout);
    if (after === 89) {
      // Sedimentation can occupy the removed wall's place after sight was read.
      current.delete('89,20');
      current.set('95,20', previous.get('95,20'));
      assert.equal(expected.get('d')?.leader, 'e');
    }
    const first = prepared.points.get('a'), firstSlot = first.slot;
    let earlySearches = 0;
    Object.defineProperty(first, 'slot', { configurable: true, get() { earlySearches++; return firstSlot; } });
    assert.deepEqual(prepared.schoolFor(prepared.points.get('h')), expected.get('h'));
    assert.equal(earlySearches, 0, '障碍两次都在后方，首个领队无需再查候选');
    Object.defineProperty(first, 'slot', { configurable: true, writable: true, value: firstSlot });
    for (const [id, point] of prepared.points) assert.deepEqual(prepared.schoolFor(point), expected.get(id), id);
  }
});

test('已确认的近邻和伙伴表在空闲时准备观察，改过的伙伴表在结算时重读', () => {
  const w = world(), groups = new Map(), now = Math.ceil(t / 180000) * 180000 + 16500;
  w.data.tick = now - CONFIG.step;
  w.data.life.at = now - 1000;
  for (const [i, id] of ['a', 'b', 'c'].entries()) {
    w.data.fishes[id] = { id, x: 20 + 2 * i, y: 20, facing: 1, lastFed: now, created: now };
    groups.set(id, [cell(0, 0)]);
  }
  const roster = Object.values(w.data.fishes), layout = w.bodyLayout(groups), scenery = new Map();
  const doubles = Float64Array.from(roster.flatMap(({ x, y }) => [x, y, 1, 0, 0]));
  const columns = { grid: { doubles, poseOffset: 0 }, index: Uint32Array.of(1, 2, 3) };
  w.stableFishRoster = () => roster;
  w.swimOrdinal = id => roster.findIndex(fish => fish.id === id);
  w.currentSwimColumns = () => columns;
  w.movingPopulation = { grid: { layout }, groups };
  w.fishGroups = () => groups;
  indexSchoolBodies(w, layout).denseCrowd = true;
  lifeContext(w, w.data.tick, scenery, groups, layout).packedAvoidance();

  let reads = 0, written;
  const previous = seconds => ({ 'a|b': { a: 'a', b: 'b', seconds, at: now - 1000, lastNear: now - 1000, run: 0 } });
  const snapshot = table => ({ table, keys: ['a|b'], retain(row) { reads++; return row; } });
  let spans = snapshot(w.data.life.bonds = previous(44));
  w.activeBondSpans = at => at === now - 1000 && spans;
  w.writeActiveBonds = (table, keys, at, patch, familiar) => { written = { table, keys, at, patch, familiar }; };

  prepareDenseNeighbors(w, now);
  assert.equal(reads, 1, '现有伙伴记录在空闲时已检查过');
  assert.equal(written, undefined);
  assert.equal(w.data.life.at, now - 1000);
  assert.deepEqual(w.data.life.stories, {});
  updateLife(w, now, lifeContext(w, now, scenery, groups, layout));
  assert.equal(reads, 1, '确认输入没变时不重复检查伙伴记录');
  assert.deepEqual(written.keys, ['a|b', 'a|c', 'b|c']);
  assert.equal(written.table['a|b'].seconds, 44);
  assert.deepEqual(written.patch.keys, ['a|c', 'b|c']);
  assert.deepEqual(written.familiar, new Set(['a', 'b']));
  assert(Object.values(w.data.life.stories).some(story => story.kind === 'friend' && story.fish === 'a' && story.other === 'b'));

  w.data.life.at = now - 1000;
  spans = snapshot(w.data.life.bonds = previous(34));
  prepareDenseNeighbors(w, now);
  assert.equal(reads, 2);
  spans = snapshot(w.data.life.bonds = previous(8));
  updateLife(w, now, lifeContext(w, now, scenery, groups, layout));
  assert.equal(reads, 3);
  assert.equal(written.table['a|b'].seconds, 8, '伙伴表在结算前改过时不能采用已过时的观察');
  assert.equal(written.familiar, undefined);

  w.data.life.at = now - 1000;
  w.data.life.stories = {};
  spans = snapshot(w.data.life.bonds = previous(44));
  prepareDenseNeighbors(w, now);
  written = undefined;
  const wall = new Map([['21,20', { scene: { id: 'wall', x: 21, y: 20 }, cell: cell(0, 0) }]]);
  updateLife(w, now, lifeContext(w, now, wall, groups, layout));
  assert.deepEqual(w.data.life.stories, {}, '新墙挡住相处时不能发布已准备的熟鱼故事');
  assert.equal(written?.familiar, undefined, '新墙挡住相处时也丢弃预备熟鱼集合');
  assert.equal(w.data.life.bonds['a|b'].seconds, 44);
  assert.equal(w.data.life.bonds['b|c'].at, now);
});

test('每条鱼的小性格稳定，创建、自然出生标识和旧鱼都有自然描述', () => {
  const w = world(), id = fish(w), saved = w.serialize();
  assert.equal(personality(id), personality(saved.fishes[id].id)); assert(personalityText(id));
  assert.equal(new Set(Array.from({ length: 100 }, (_, i) => personality(`born:${i}`))).size, 4);
  const restored = restoreCheckpoint({ world: saved, lastOnlineAt: t }, t + 1000).world;
  assert.equal(fishLifeText(restored.data, id).habit, fishLifeText(saved, id).habit);
});
test('真正相处45秒成为熟鱼，关系不靠重复快照增加，故事属于双方', () => {
  const w = world(), a = fish(w), b = fish(w, 25, 20, 'bob'); track(w, 44);
  assert.equal(w.data.life.bonds[pairKey(a, b)].seconds, 44); assert.equal(storiesFor(w.data, fishCatalog(w.data), 'bob').filter(r => r.kind === 'friend').length, 0);
  track(w, 1, t + 44000); const saved = w.serialize(); for (let i = 0; i < 4; i++) w.merge(saved);
  assert.equal(w.data.life.bonds[pairKey(a, b)].seconds, 45);
  for (const actor of ['alice', 'bob']) assert.equal(storiesFor(w.data, fishCatalog(w.data), actor).filter(r => r.kind === 'friend').length, 1);
});
test('熟鱼在实际分开后重逢，休眠和全员离线不冒充相处或重逢', () => {
  const w = world(), a = fish(w), b = fish(w, 25, 20, 'bob'); track(w, 45);
  const before = w.data.life.bonds[pairKey(a, b)].seconds;
  updateLife(w, t + 500000, context(w, t + 500000)); assert.equal(w.data.life.bonds[pairKey(a, b)].seconds, before); assert(!Object.values(w.data.life.stories).some(r => r.kind === 'reunion'));
  w.data.fishes[b].x = 80; track(w, 190, t + 500000); w.data.fishes[b].x = 25; track(w, 1, t + 690000);
  assert.equal(Object.values(w.data.life.stories).filter(r => r.kind === 'reunion').length, 1);
});
test('环形海两侧可以认识熟鱼，隔着造景不会积累关系', () => {
  const w = world(), a = fish(w, 997), b = fish(w, 2, 20, 'bob'); track(w, 45); assert.equal(w.data.life.bonds[pairKey(a, b)].seconds, 45);
  const blocked = world(), x = fish(blocked, 20), y = fish(blocked, 26, 20, 'bob'); scene(blocked, 24, 20); track(blocked, 60); assert(!blocked.data.life.bonds[pairKey(x, y)]);
});
test('环形边界的遮挡、等距邻居和常去造景在完整模拟中保持原有结果', () => {
  const start = 1749989820000, w = new World(start, 'life-neighbor-regression', { populate: false });
  const id = n => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;
  function add(n, x, y, kind, cells) {
    assert(w.apply({ id: id(n), actor: id(n), t: start, kind, gender: 'female', x, y, cells, cost: cells.length }).ok);
  }
  for (const [n, x, y] of [[1, 997, 20], [2, 991, 20], [3, 997, 26], [4, 3, 20], [5, 9, 14], [6, 9, 33], [7, 997, 38]]) {
    add(n, x, y, 'fish', [cell(0, 0, 'Q'), cell(1, 0, 'Q')]);
  }
  add(8, 0, 20, 'scene', [cell(0, 0, '#'), cell(0, 1, '#')]);
  add(9, 999, 32, 'scene', [cell(0, 0, '#'), cell(1, 0, '#')]);
  w.data.life.haunts[id(3)] = { scene: id(9), x: 0, y: 32, at: start, away: false, visited: false, found: false };

  const first = context(w, start);
  assert.deepEqual(first.neighbors.get(id(1)).map(p => p.id), [id(2), id(3), id(5)]);
  assert.deepEqual(first.scenes.get(id(7)), { id: id(9), x: 999, y: 32 });
  assert.deepEqual(first.memories.get(id(3)), { near: true, exists: true, spot: { id: id(9), x: 0, y: 32 } });

  for (let i = 1; i <= 120; i++) w.step(start + i * CONFIG.step);
  const { fishes, life } = w.serialize();
  const state = JSON.stringify({ fishes, life }, (_, value) => value && typeof value === 'object' && !Array.isArray(value)
    ? Object.fromEntries(Object.keys(value).sort().map(key => [key, value[key]])) : value);
  assert.equal(createHash('sha256').update(state).digest('hex'), '122247f3e711c3b2cad080a2f05e1a606440380e020d22db56d3f55f3b22c18d');
});
test('距离与标识排序都相等时保留跨海界的分桶和桶内顺序', () => {
  const w = world(), groups = new Map(), right = 'e\u0301', left = 'é', alsoLeft = 'é\u0001';
  assert.equal(right.localeCompare(left), 0);
  assert.equal(left.localeCompare(alsoLeft), 0);
  for (const [id, x] of [['center', 0], [right, 1], [alsoLeft, 999], [left, 999]]) {
    w.data.fishes[id] = { id, x, y: 20, facing: 1 };
    groups.set(id, [{ x: 0, y: 0 }]);
  }
  const ctx = lifeContext(w, t, new Map(), groups);
  assert.deepEqual(ctx.neighbors.get('center').map(p => p.id), [alsoLeft, left, right]);
  assert.equal(ctx.crowdedNeighbor(ctx.points.get('center')).id, alsoLeft);
});
test('避让时隔着环形边界的鱼与同侧鱼相距相同，按标识选择，再考虑遮挡', () => {
  const w = world(), groups = new Map();
  for (const [id, x, width] of [['center', 1, 2], ['first', 996, 4], ['second', 4, 2]]) {
    w.data.fishes[id] = { id, x, y: 20, facing: 1 };
    groups.set(id, Array.from({ length: width }, (_, x) => cell(x, 0)));
  }
  const open = lifeContext(w, t, w.sceneryMap(), groups);
  assert.equal(open.crowdedNeighbor(open.points.get('center')).id, 'first');
  scene(w, 0, 20);
  const blocked = lifeContext(w, t, w.sceneryMap(), groups);
  assert.equal(blocked.crowdedNeighbor(blocked.points.get('center')).id, 'second');
});
test('游动可复用方向结果，避让和饥饿漂游仍与独立调用一致', () => {
  const w = world(), groups = new Map();
  for (const [id, x] of [['right', 1], ['left', 999]]) {
    w.data.fishes[id] = { id, x, y: 20, facing: 1, lastFed: t, created: t };
    groups.set(id, [cell(0, 0)]);
  }
  const ctx = lifeContext(w, t, new Map(), groups), reused = {};
  for (const fish of Object.values(w.data.fishes)) {
    const expected = idleMotion(w, fish, t, ctx);
    assert.equal(idleMotion(w, fish, t, ctx, undefined, reused), reused);
    assert.deepEqual(reused, expected);
    assert.notEqual(idleMotion(w, fish, t, ctx), expected);
  }
  const hungry = { ...w.data.fishes.left, lastFed: t - 86400000 };
  const expected = idleMotion(w, hungry, t);
  assert.equal(idleMotion(w, hungry, t, undefined, undefined, reused), reused);
  assert.deepEqual(reused, expected);
});
test('成批游动直接读取已选的避让方向，饥饿和正在配对的鱼沿用原决策', () => {
  const w = world(), groups = new Map(), at = Math.floor(t / 180000) * 180000 + 80000;
  const placements = [['right', 1], ['left', 999], ['hungry', 3], ['alone', 120], ['still', 240], ['still-neighbor', 240]];
  for (const [id, x] of placements) {
    w.data.fishes[id] = { id, x, y: 20, facing: 1, lastFed: at, created: at };
    groups.set(id, [cell(0, 0)]);
  }
  const roster = Object.values(w.data.fishes), ordinal = new Map(roster.map((f, i) => [f.id, i]));
  w.stableFishRoster = () => roster;
  w.swimOrdinal = id => ordinal.get(id);
  const layout = w.bodyLayout(groups), scenery = new Map();
  const geometry = indexSchoolBodies(w, layout);
  geometry.denseCrowd = true;
  w.data.fishes.hungry.lastFed = at - CONFIG.hunger;
  const working = lifeContext(w, at, scenery, groups, layout);
  const avoid = working.packedAvoidance();
  assert.equal(Boolean(geometry.buckets), false, '开阔水域只构建一份密集索引');
  for (const fish of roster.slice(0, 2)) assert.equal(avoid(fish.id, fish), swimHeading(idleMotion(w, fish, at, working)));
  assert.equal(avoid('hungry', w.data.fishes.hungry), undefined);
  assert.equal(avoid('alone', w.data.fishes.alone), undefined);
  assert.equal(avoid('still', w.data.fishes.still), 0, '同一中心的鱼已有静止方向');
  const right = w.data.fishes.right, point = working.points.get(right.id), getPoint = working.points.get;
  const rightHeading = swimHeading(idleMotion(w, right, at, working));
  let lookups = 0;
  working.points.get = function (id) { lookups++; return getPoint.call(this, id); };
  assert.equal(avoid(right.id, right, point.slot), rightHeading);
  assert.equal(lookups, 0, '排名仍指向这条鱼，可以直接读取位置');
  assert.equal(avoid(right.id, right, point.slot + 1), rightHeading);
  assert.equal(lookups, 1, '缺少或错开的排名仍按鱼号找回正确位置');
  let coordinateReads = 0;
  for (const { id } of roster) {
    const center = getPoint.call(working.points, id);
    for (const axis of ['x', 'y']) {
      let value = center[axis];
      Object.defineProperty(center, axis, {
        get() { coordinateReads++; return value; },
        set(next) { value = next; }
      });
    }
  }
  assert.equal(avoid(right.id, right, point.slot), rightHeading);
  assert.equal(coordinateReads, 0, '开阔水域复用避让索引的方向，跨海缝也无需重新读取坐标');
  const rank = point.slot;
  let slotReads = 0;
  Object.defineProperty(point, 'slot', { get() { slotReads++; return rank; } });
  assert.equal(working.packedAvoidance(true)(right.id, right, rank), rightHeading);
  assert.equal(slotReads, 0, '原生行与避让索引次序对齐时直接读取已选方向');
  w.data.breeding = { pair: { id: 'pair', status: 'active', male: 'left', female: 'right' } };
  assert.equal(lifeContext(w, at, scenery, groups, layout).packedAvoidance(), undefined);
});
test('批量避让按已对齐的鱼序分辨远处的障碍和挡住视线的障碍', () => {
  const w = world(), groups = new Map(), at = Math.floor(t / 180000) * 180000 + 80000;
  for (const [id, x] of [['open-left', 18], ['open-right', 20], ['walled-left', 600], ['walled-right', 602]]) {
    w.data.fishes[id] = { id, x, y: 20, facing: 1, lastFed: at, created: at };
    groups.set(id, [cell(0, 0)]);
  }
  const roster = Object.values(w.data.fishes), layout = w.bodyLayout(groups);
  w.stableFishRoster = () => roster;
  w.swimOrdinal = id => roster.findIndex(fish => fish.id === id);
  indexSchoolBodies(w, layout).denseCrowd = true;
  const scene = { id: 'wall', x: 601, y: 20 }, scenery = new Map([['601,20', { scene, cell: cell(0, 0) }]]);
  const context = lifeContext(w, at, scenery, groups, layout), avoid = context.packedAvoidance(true);

  const open = w.data.fishes['open-right'], point = context.points.get(open.id), rank = point.slot;
  let slotReads = 0;
  Object.defineProperty(point, 'slot', { get() { slotReads++; return rank; } });
  assert.equal(avoid(open.id, open, rank), swimHeading({ dx: 1, dy: 0 }));
  assert.equal(slotReads, 0, '远处的障碍不应引入逐鱼位置查询');

  const walled = w.data.fishes['walled-left'];
  assert.equal(avoid(walled.id, walled, context.points.get(walled.id).slot), undefined, '中间的墙仍应阻断避让候选');
});
test('同一步新开的临时会议优先于成批避让', () => {
  const w = world(), groups = new Map();
  const fishes = ['first', 'second', 'third'];
  for (const [ordinal, id] of fishes.entries()) {
    w.data.fishes[id] = { id, x: 20 + ordinal, y: 20, facing: 1, lastFed: t, created: t };
    groups.set(id, [cell(0, 0)]);
  }
  const roster = Object.values(w.data.fishes), layout = w.bodyLayout(groups);
  w.stableFishRoster = () => roster;
  w.swimOrdinal = id => fishes.indexOf(id);
  const scenery = new Map();
  const warm = lifeContext(w, t, scenery, groups, layout);
  for (const point of warm.points.values()) warm.crowdedNeighbor(point);
  const current = lifeContext(w, t, scenery, groups, layout);
  assert.equal(current.packedAvoidance()('first', roster[0]), swimHeading({ dx: -1, dy: 0 }));
  // updateLife can open an event after this context was constructed.
  current.event = { kind: 'meeting', started: t, fishes };
  assert.deepEqual(idleMotion(w, roster[0], t, current), { dx: 0, dy: 0 });
  assert.equal(current.packedAvoidance(), undefined);
});
test('成批避让只读取实际查询的鱼的觅食信息', () => {
  const w = world(), groups = new Map();
  let reads = 0;
  for (const [ordinal, id] of ['first', 'second', 'third'].entries()) {
    w.data.fishes[id] = { id, x: 20 + ordinal, y: 20, facing: 1, created: t,
      get lastFed() { reads++; return t; } };
    groups.set(id, [cell(0, 0)]);
  }
  const roster = Object.values(w.data.fishes);
  w.stableFishRoster = () => roster;
  w.swimOrdinal = id => roster.findIndex(fish => fish.id === id);
  const scenery = new Map(), layout = w.bodyLayout(groups);
  const warm = lifeContext(w, t, scenery, groups, layout);
  for (const point of warm.points.values()) warm.crowdedNeighbor(point);
  const current = lifeContext(w, t, scenery, groups, layout);
  reads = 0;
  const avoid = current.packedAvoidance();
  assert.equal(reads, 0, '建立避让索引时无需读取所有鱼的觅食情况');
  assert.equal(avoid(roster[0].id, roster[0]), swimHeading({ dx: -1, dy: 0 }));
  assert.equal(reads, 1);
});
test('无熟鱼可跟随时跳过近邻排序，达到相处阈值的一步仍按距离选择', () => {
  const w = world(), groups = new Map(), at = Math.floor(t / 180000) * 180000 + 30000;
  const id = Array.from({ length: 30 }, (_, i) => 'fish-' + i).find(id => personality(id) === 'deep');
  for (const [key, x] of [[id, 1], ['friend', 993]]) {
    w.data.fishes[key] = { id: key, x, y: 20, facing: 1, lastFed: at, created: at };
    groups.set(key, [cell(0, 0)]);
  }
  const fish = w.data.fishes[id], layout = w.bodyLayout(groups), scenery = new Map();
  const [a, b] = [id, 'friend'].sort(), key = a + '|' + b;
  w.data.life.bonds[key] = { a, b, seconds: LIFE.familiar - 1, at, lastNear: at, run: 1 };
  for (const seconds of [LIFE.familiar - 1, LIFE.familiar]) {
    w.data.life.bonds[key].seconds = seconds;
    const expected = idleMotion(w, fish, at, lifeContext(w, at, scenery, groups));
    const working = lifeContext(w, at, scenery, groups, layout), get = working.neighbors.get;
    let searches = 0;
    working.neighbors.get = function (id) { searches++; return get.call(this, id); };
    assert.deepEqual(idleMotion(w, fish, at, working), expected);
    assert.equal(searches, seconds >= LIFE.familiar ? 1 : 0);
  }
});
test('独游和结群只找最近可见的鱼，保留跨接缝等距与遮挡的取舍', () => {
  const at = Math.floor(t / 180000) * 180000 + 30000;
  for (const trait of ['quiet', 'social']) {
    const w = world(), groups = new Map();
    const id = Array.from({ length: 30 }, (_, i) => 'fish-' + i).find(id => personality(id) === trait);
    for (const [key, x] of [[id, 1], ['a-west', 994], ['b-east', 8], ['c-east', 10]]) {
      w.data.fishes[key] = { id: key, x, y: 20, facing: 1, lastFed: at, created: at - LIFE.wanderPeriod };
      groups.set(key, [cell(0, 0)]);
    }
    const layout = w.bodyLayout(groups), fish = w.data.fishes[id];
    const wall = new Map([['999,20', { scene: { id: 'wall', x: 999, y: 20 }, cell: cell(0, 0) }]]);
    for (const scenery of [new Map(), wall]) {
      const full = lifeContext(w, at, scenery, groups);
      const expected = idleMotion(w, fish, at, full);
      const toward = scenery.size ? 1 : -1;
      assert.deepEqual(expected, trait === 'social' ? { dx: toward, dy: 0 } : { dx: -toward, dy: -0 });
      const working = lifeContext(w, at, scenery, groups, layout);
      working.neighbors.get = () => assert.fail('只需要最近可见的一条鱼，无需对整个近邻列表排序');
      assert.deepEqual(idleMotion(w, fish, at, working), expected);
    }
  }
});
test('自然步移动和重建鱼群分区后，已打开的观察仍保留原来的鱼位与邻居', () => {
  const w = world(), groups = new Map();
  for (const [id, x] of [['center', 1], ['near', 999], ['far', 90]]) {
    w.data.fishes[id] = { id, x, y: 20, facing: 1 };
    groups.set(id, [cell(0, 0)]);
  }
  const layout = w.bodyLayout(groups), scenery = new Map();
  lifeContext(w, t, scenery, groups, layout);
  const observed = lifeContext(w, t, scenery, groups);
  w.data.fishes.near.x = 98;
  w.data.fishes.far.x = 2;
  const working = lifeContext(w, t + 500, scenery, groups, layout);
  for (const [ctx, id] of [[working, 'far'], [observed, 'near']]) {
    for (let i = 0; i < 5; i++) assert.equal(ctx.crowdedNeighbor(ctx.points.get('center')).id, id);
    assert.deepEqual(ctx.neighbors.get('center').map(p => p.id), [id]);
  }
  assert.equal(observed.points.get('near').x, 999);
});
test('旧存档的分数坐标保留距离边界上的单向视线', () => {
  const w = world(), a = fish(w, 7, 20), b = crypto.randomUUID();
  assert(w.apply({ id: b, actor: 'bob', t, kind: 'fish', x: 20, y: 9, cells: [cell(0, 0), cell(0, 1)], cost: 2 }).ok);
  const saved = w.serialize();
  saved.fishes[a].x = 7.4999999999999;
  saved.fishes[b].y = 9.499999999999998;
  const restored = restoreCheckpoint({ world: saved, lastOnlineAt: t }, t).world;
  assert.deepEqual(context(restored, t).neighbors.get(a).map(p => p.id), [b]);
  scene(restored, 17, 13);
  const blocked = context(restored, t);
  assert.deepEqual(blocked.neighbors.get(a), []);
  assert.deepEqual(blocked.neighbors.get(b).map(p => p.id), [a]);
});
test('三条附近鱼会短暂同游，一分钟内自动散开，双鱼不组成鱼群', () => {
  const w = world(), ids = [fish(w, 20), fish(w, 25, 20, 'bob'), fish(w, 30, 20, 'carol')], at = Math.ceil(t / 60000) * 60000 + 1000;
  const group = context(w, at); assert.equal(group.school.size, 3);
  const motions = ids.map(id => idleMotion(w, w.data.fishes[id], at, group)); assert(motions.every(m => m.dx === motions[0].dx && m.dy === motions[0].dy));
  assert.equal(context(w, at + 20000).school.size, 0); delete w.data.fishes[ids[2]]; assert.equal(context(w, at).school.size, 0);
});

test('熟鱼同游先留出鱼体间距，大鱼和环形边界也会主动分开', () => {
  for (const [x, otherX, width] of [[20, 22, 2], [998, 0, 2], [20, 30, 10]]) {
    const w = world(), ids = ['00000000-0000-4000-8000-000000000001', '00000000-0000-4000-8000-000000000002'];
    for (const [i, pos] of [x, otherX].entries()) assert(w.apply({ id: ids[i], actor: ids[i], t, kind: 'fish', x: pos, y: 20, gender: 'female', cells: Array.from({ length: width }, (_, j) => cell(j, 0, 'Q')), cost: width }).ok);
    track(w, 45);
    const at = Math.ceil((t + 45000) / 180000) * 180000 + 20000, group = context(w, at);
    const a = idleMotion(w, w.data.fishes[ids[0]], at, group), b = idleMotion(w, w.data.fishes[ids[1]], at, group);
    assert.equal(a.dx, -1); assert.equal(b.dx, 1); assert.equal(a.dy, 0); assert.equal(b.dy, 0);
  }
});

test('48条扎堆熟鱼持续游动并散开，完整模拟无重叠且快照顺序不影响结果', () => {
  const w = new World(t, 'crowded-regression', { populate: false }), ids = [];
  for (let row = 0; row < 6; row++) for (let col = 0; col < 8; col++) {
    const id = `00000000-0000-4000-8000-${String(row * 8 + col).padStart(12, '0')}`; ids.push(id);
    assert(w.apply({ id, actor: id, t, kind: 'fish', x: 20 + col * 2, y: 20 + row, gender: 'female', cells: [cell(0, 0, 'Q'), cell(1, 0, 'Q')], cost: 2 }).ok);
  }
  track(w, 45); assert(Object.values(w.data.life.bonds).every(b => b.seconds >= LIFE.familiar));
  w.data.tick = t + 45000;
  const replica = new World(t, 'replica', { populate: false }); replica.data = w.serialize();
  replica.data.fishes = Object.fromEntries(Object.entries(replica.data.fishes).reverse()); replica.data.chars = Object.fromEntries(Object.entries(replica.data.chars).reverse());
  for (let i = 1; i <= 240; i++) {
    const now = t + 45000 + i * CONFIG.step; w.step(now); replica.step(now);
    for (const owners of w.fishOccupants().values()) assert.equal(owners.size, 1);
    if (i === 60) for (const id of ids) assert(w.fishStatus(id, now).movement > 0, `${id} should escape the initial crowd`);
  }
  assert.equal(Object.keys(w.data.fishes).length, ids.length);
  for (const id of ids) { assert(w.fishStatus(id, w.data.tick).movement > 5, `${id} should keep swimming`); assert.deepEqual(w.data.fishes[id], replica.data.fishes[id]); }
});

test('熟鱼被邻鱼与造景夹住时选择空闲方向绕行', () => {
  const w = world(), a = '00000000-0000-4000-8000-000000000001';
  assert(w.apply({ id: a, actor: 'alice', t, kind: 'fish', x: 20, y: 20, gender: 'female', cells: [cell(0, 0, 'Q'), cell(0, 1, 'Q')], cost: 2 }).ok);
  fish(w, 21, 20, 'bob', '00000000-0000-4000-8000-000000000002', 'Q'); scene(w, 19, 20); track(w, 45); w.data.tick = t + 45000;
  w.step(t + 45000 + CONFIG.step);
  assert.notEqual(w.data.fishes[a].y, 20);
  for (const owners of w.fishOccupants().values()) assert.equal(owners.size, 1);
  for (const c of w.fishCells(a)) assert(!w.sceneryMap().has(`${(w.data.fishes[a].x + w.data.fishes[a].facing * c.x + 1000) % 1000},${w.data.fishes[a].y + c.y}`));
});
test('造景附近停留45秒形成常去之处，搬走或删除造景仍遵循现有操作', () => {
  const w = world(), id = fish(w), spot = scene(w, 24, 20); track(w, 45);
  assert(fishLifeText(w.data, id).haunt); assert.equal(w.data.life.places[id].scene, spot);
  assert(w.apply({ id: crypto.randomUUID(), actor: 'maker', kind: 'sceneMove', scene: spot, x: 80, y: 20, cost: 0, t: t + 46000 }).ok);
  assert(w.apply({ id: crypto.randomUUID(), actor: 'maker', kind: 'sceneDelete', scene: spot, cost: 0, t: t + 47000 }).ok);
  track(w, 1, t + 47000); assert(!fishLifeText(w.data, id).haunt); assert(!w.data.life.places[id]); assert.equal(w.wallet('maker'), 18);
});
test('水流、光带和浮游天气在同一世界同一时刻一致，55秒后恢复平静', () => {
  const w = world(); for (const type of ['current', 'light', 'plankton']) { const at = weatherTime(w, type); assert.deepEqual(weatherAt(w.data, at), weatherAt(clone(w.data), at)); assert.equal(weatherAt(w.data, at + LIFE.weatherDuration).type, 'calm'); }
});
test('免费浮游食物最多10颗，出生位置与来源固定，重复和旧快照不复活', () => {
  const w = world(), at = weatherTime(w, 'plankton'); w.data.tick = at; spawnPlankton(w, at); const ids = Object.keys(w.data.chars); assert.equal(ids.length, 10);
  assert(ids.every(id => validPlankton(w.data.chars[id], w.data.roots))); assert.equal(w.wallet('alice'), 20); const saved = w.serialize();
  w.step(at + LIFE.planktonLife); assert(ids.every(id => w.data.chars[id].kind === 'burn')); w.merge(saved); spawnPlankton(w, at + 1000); assert(ids.every(id => w.data.chars[id].kind === 'burn'));
  assert.equal(Object.keys(w.data.scenes).length, 0);
});
test('离线不会补造历史浮游食物，出生避开鱼与造景', () => {
  const w = world(), at = weatherTime(w, 'plankton'), weather = weatherAt(w.data, at), initial = planktonSource(w.data, weather.seed, weather.slot, 0);
  fish(w, initial.x, initial.y, 'alice'); spawnPlankton(w, at); assert(!w.data.chars[initial.id]);
  const quiet = world(), time = weatherTime(quiet, 'plankton'); quiet.step(time + LIFE.weatherDuration); assert.equal(Object.values(quiet.data.chars).filter(c => c.plankton).length, 0);
});
test('已确认的浮游天气一次生成全部鱼食，位置与逐条验来源一致', () => {
  const w = world(), at = weatherTime(w, 'plankton'), weather = weatherAt(w.data, at);
  const expected = Array.from({ length: 10 }, (_, i) => [i, planktonSource(w.data, weather.seed, weather.slot, i)]);
  const sea = {
    data: { chars: {}, get roots() { assert.fail('已确认来源无需逐条重新读世界根表'); } },
    waterAt: () => true
  };
  assert.deepEqual([...openPlanktonCells(sea, weather, new Set(), new Map())], expected);
  assert.equal(planktonSource({ roots: {} }, weather.seed, weather.slot, 0), null);
  assert.equal(planktonSource(w.data, undefined, weather.slot, 0), null);
  assert.equal(planktonSource(w.data, weather.seed, weather.slot, 10), null);
});
test('海底来源已不在存档根表时，不登记或生成无法同步的浮游食物', () => {
  const w = world(), at = weatherTime(w, 'plankton');
  const { seed } = weatherAt(w.data, at);
  delete w.data.roots[seed];
  spawnPlankton(w, at);
  assert.deepEqual(Object.keys(w.data.chars), []);
  assert.deepEqual(w.data.life.bloomThrough, {});
});
test('每种性格都优先吃可见食物，完整环境模拟不穿鱼和地形，消费不改变', () => {
  for (const trait of ['quiet', 'social', 'deep', 'curious']) {
    const w = world(); let id; do { id = crypto.randomUUID(); } while (personality(id) !== trait);
    fish(w, 20, 20, 'alice', id); scene(w, 22, 21);
    const meal = crypto.randomUUID(); assert(w.apply({ id: meal, actor: 'feed', t, kind: 'food', cost: 1, x: 21, y: 0, ch: '食', color: '#ffffff' }).ok); w.data.chars[meal].y = 19;
    w.step(t + 500); assert.equal(w.data.chars[meal].entity, id); assert.equal(w.wallet('alice'), 18); assert.equal(w.wallet('feed'), 19);
    for (let step = 2; step < 160; step++) w.step(t + step * 500);
    for (const owners of w.fishOccupants().values()) assert.equal(owners.size, 1);
    for (const c of w.fishCells(id)) { const f = w.data.fishes[id], x = f.x + f.facing * c.x, y = f.y + c.y; assert(w.waterAt(x, y)); assert(!w.sceneryMap().has(`${(x % 1000 + 1000) % 1000},${y}`)); }
  }
});
test('浮游食物被吃后正常增长，脱落重新计时并可沉积与付费复制', () => {
  const w = world(), at = weatherTime(w, 'plankton'); w.data.tick = at; spawnPlankton(w, at);
  const c = Object.values(w.data.chars)[0], id = fish(w, (c.x + 998) % 1000, c.y, 'alice'); w.step(at + 500); assert.equal(c.entity, id); assert(!freshPlankton(c)); assert(validPlankton(c, w.data.roots));
  const f = w.data.fishes[id]; c.kind = 'food'; c.entity = ''; c.x = f.x; c.y = w.floorAt(c.x) - 1; c.born = at + 1000; c.path.push({ id: 'shed-test', reason: 'shed', t: c.born, target: '', x: c.x, y: c.y });
  f.x = (f.x + 300) % 1000; f.y = 20; w.step(c.born + CONFIG.foodLife); assert.equal(c.kind, 'scene'); assert(validPlankton(c, w.data.roots));
  const scaled = crypto.randomUUID(); assert(w.apply({ id: scaled, actor: 'maker', kind: 'sceneScale', scene: c.entity, factor: 2, cost: 3, t: w.data.tick }).ok === false); // Cannot enlarge through the fixed seabed.
  assert.equal(w.wallet('maker'), 20);
  // The random sea can put the swimmer at the old fixed destination. Choose
  // open water for the move and its subsequent 2×2 expansion.
  const blocked = new Set([...w.fishMap().keys(), ...w.sceneryMap().keys()]);
  for (const row of Object.values(w.data.chars)) if (row.kind === 'seaweed') blocked.add(`${row.x},${row.y}`);
  const x = Array.from({ length: CONFIG.width - 1 }, (_, i) => i).find(i =>
    [i, i + 1].every(col => [20, 21].every(y => w.waterAt(col, y) && !blocked.has(`${col},${y}`))));
  assert.notEqual(x, undefined);
  assert(w.apply({ id: crypto.randomUUID(), actor: 'maker', kind: 'sceneMove', scene: c.entity, x, y: 20, cost: 0, t: w.data.tick }).ok);
  const grow = crypto.randomUUID(); assert(w.apply({ id: grow, actor: 'maker', kind: 'sceneScale', scene: c.entity, factor: 2, cost: 3, t: w.data.tick }).ok);
  assert.equal(w.wallet('maker'), 17); assert(validPlankton(c, w.data.roots));
  assert(Object.values(w.data.chars).filter(c => c.id.startsWith(grow)).every(c => !c.plankton && c.payer === 'maker'));
  assert(w.apply({ id: crypto.randomUUID(), actor: 'maker', kind: 'sceneEdit', scene: c.entity, cell: c.id, ch: '景', color: '#aabbcc', cost: 0, t: w.data.tick }).ok);
  assert(validPlankton(c, w.data.roots));
});
test('鱼生消息去重，选择一条值得看的回来消息，其他作者消息不混入', () => {
  const w = world(), a = fish(w), b = fish(w, 50, 20, 'bob'); recordStory(w, 'meal', a, t + 1000); recordStory(w, 'meal', a, t + 1000); recordStory(w, 'birth', b, t + 2000);
  const stories = storiesFor(w.data, fishCatalog(w.data), 'alice'); assert.equal(stories.filter(r => r.kind === 'meal').length, 1); assert(!stories.some(r => r.fish === b));
  assert.equal(returnStory(stories, t).kind, 'meal'); assert.equal(returnStory(stories, t + 2000), undefined);
  assert.equal(storyText(stories[0], () => '<脚本>'), '「<脚本>」第一次吃到了鱼食');
});
test('旧版检查点安全迁移，关系与故事随备份、合流和协调者接替保留', () => {
  const w = world(), a = fish(w), b = fish(w, 25, 20, 'bob'); track(w, 45); const saved = w.serialize(); saved.tick = t + 45000;
  const restored = restoreCheckpoint({ world: saved, lastOnlineAt: saved.tick }, saved.tick + 1000).world;
  assert.equal(restored.data.life.bonds[pairKey(a, b)].seconds, 45); restored.merge(saved); assert.equal(restored.data.life.bonds[pairKey(a, b)].seconds, 45);
  const legacy = clone(saved); delete legacy.life; const migrated = restoreCheckpoint({ world: legacy, lastOnlineAt: saved.tick }, saved.tick + 1000).world; assert(validateLife(migrated.data.life, source(migrated)));
  const expired = restoreCheckpoint({ world: saved, lastOnlineAt: saved.tick }, saved.tick + CONFIG.offlineLife).world; assert.equal(Object.keys(expired.data.life.bonds).length, 0);
});
test('分区关系与故事合流顺序无关，累计相处取最大值，历史片段有上限', () => {
  const w = world(), a = fish(w), b = fish(w, 25, 20, 'bob'); track(w, 45); const left = clone(w.data.life), right = clone(left), key = pairKey(a, b); right.bonds[key].at += 1000; right.bonds[key].seconds += 1;
  assert.deepEqual(mergeLife(left, right, w.data), mergeLife(right, left, w.data)); assert.equal(mergeLife(left, right, w.data).bonds[key].seconds, 46);
  for (let i = 0; i < 600; i++) recordStory(w, 'reunion', a, t + i * 600000, { other: b }); assert.equal(Object.keys(w.data.life.stories).length, LIFE.storyLimit);
});
test('无效时间、关系、来源和浮游凭据被拒绝，合法自然记录可以验证', () => {
  const w = world(), a = fish(w), b = fish(w, 25, 20, 'bob'); track(w, 45); assert(validateLife(w.data.life, source(w)));
  for (const mutate of [l => l.at = Infinity, l => l.bonds[pairKey(a, b)].seconds = -1, l => l.bonds[pairKey(a, b)].run = 999, l => l.stories[Object.keys(l.stories)[0]].fish = 'forged', l => l.bloomThrough.nope = 1]) { const bad = clone(w.data.life); mutate(bad); assert(!validateLife(bad, source(w))); const snapshot = w.serialize(); snapshot.life = bad; assert.throws(() => w.merge(snapshot), /鱼生记录/); }
  const at = weatherTime(w, 'plankton'); spawnPlankton(w, at); const c = Object.values(w.data.chars).find(c => c.plankton); assert(validPlankton(c, w.data.roots)); c.color = '#ffffff'; assert(!validPlankton(c, w.data.roots));
});

test('密集鱼群混有自然出生鱼时，关系上限和同一秒的熟鱼故事保留原有顺序', () => {
  const start = Date.UTC(2025, 5, 15, 12, 17);
  const actual = new World(start, 'mixed-school', { populate: false });
  const ids = Array.from({ length: 105 }, (_, i) => i % 19 === 0 ? 'born:breed:older:' + i
    : '00000000-0000-4000-8000-' + String(i).padStart(12, '0')).reverse();
  for (const [i, id] of ids.entries()) {
    actual.data.fishes[id] = { id, x: 997 + i % 5, y: 20 + i % 3, facing: 1 };
    actual.data.chars[id] = { id, entity: id, kind: 'fish', x: 0, y: 0, path: [] };
  }
  for (let i = 0; i < ids.length; i++) for (let j = i + 1; j < ids.length; j++) {
    if ((i + j) % 7) continue;
    const [a, b] = [ids[i], ids[j]].sort(), key = a + '|' + b;
    actual.data.life.bonds[key] = { a, b, seconds: 44, at: start, lastNear: start, run: 9 };
    if ((i + j) % 3 === 0) recordStory(actual, 'friend', a, start - i, { other: b });
  }
  for (let i = 0; i < LIFE.storyLimit; i++) recordStory(actual, 'meal', 'older-' + i, start - i);
  const expected = new World(start, 'mixed-school', { populate: false });
  expected.data = actual.serialize();
  const now = start + 1000, c = context(actual, now), bonds = expected.data.life.bonds, seen = new Set();
  for (const [id, others] of c.neighbors) for (const q of others) {
    const [a, b] = [id, q.id].sort(), key = a + '|' + b;
    if (seen.has(key)) continue;
    seen.add(key);
    const old = bonds[key];
    if (old) recordStory(expected, 'friend', a, now, { other: b });
    bonds[key] = { a, b, seconds: (old?.seconds || 0) + 1, at: now, lastNear: now, run: old ? old.run + 1 : 0 };
  }
  const keys = Object.keys(bonds).sort((a, b) => a.localeCompare(b)).slice(0, LIFE.bondLimit);
  updateLife(actual, now, c);
  assert.deepEqual(Object.keys(actual.data.life.bonds), keys);
  assert.deepEqual(actual.data.life.bonds, Object.fromEntries(keys.map(key => [key, bonds[key]])));
  assert.deepEqual(Object.keys(actual.data.life.stories), Object.keys(expected.data.life.stories));
  assert.deepEqual(actual.data.life.stories, expected.data.life.stories);
});

test('时钟回退时，暂时分开的旧伙伴仍优先于新建立的关系', () => {
  const w = world(), now = t - 1000;
  const ids = Array.from({ length: 94 }, (_, i) => 'fish-' + String(i).padStart(3, '0'));
  for (const [i, id] of ids.entries()) {
    w.data.fishes[id] = { id, x: i === ids.length - 1 ? 200 : 10, y: 20, facing: 1 };
    w.data.chars[id] = { id, entity: id, kind: 'fish', x: 0, y: 0, path: [] };
  }
  const [a, b] = ids.slice(-2), old = { a, b, seconds: 8, at: t, lastNear: t, run: 7 };
  w.data.life.bonds[pairKey(a, b)] = old;
  const c = context(w, now), active = new Set();
  for (const [id, others] of c.neighbors) for (const q of others) active.add(pairKey(id, q.id));
  assert(active.size > LIFE.bondLimit);
  const expected = [pairKey(a, b), ...[...active].sort((a, b) => a.localeCompare(b)).slice(0, LIFE.bondLimit - 1)];
  updateLife(w, now, c);
  assert.deepEqual(Object.keys(w.data.life.bonds), expected);
  assert.deepEqual(w.data.life.bonds[pairKey(a, b)], old);
});

test('旧鱼名按语言规则排序并列时，保留已有伙伴的相对位置', () => {
  const w = world(), now = t + 1000, ids = ['a', '\u00e9', 'e\u0301'];
  for (const id of ids) {
    w.data.fishes[id] = { id, x: 10, y: 20, facing: 1 };
    w.data.chars[id] = { id, entity: id, kind: 'fish', x: 0, y: 0, path: [] };
  }
  const [a, fresh, b] = ids, oldKey = pairKey(a, b), freshKey = pairKey(a, fresh);
  assert.equal(oldKey.localeCompare(freshKey), 0);
  w.data.life.bonds[oldKey] = { a, b, seconds: 8, at: t, lastNear: t, run: 7 };
  updateLife(w, now, context(w, now));
  assert.deepEqual(Object.keys(w.data.life.bonds), [oldKey, freshKey, pairKey(fresh, b)]);
  assert.equal(w.data.life.bonds[oldKey].seconds, 9);
});

test('伙伴合流保留上限外的较新旧记录、同时间戳的并列顺序和原始字段胜者', () => {
  const left = newLife(t), right = newLife(t);
  for (let i = 0; i < LIFE.bondLimit; i++) {
    const a = 'a', b = 'fish-' + String(i).padStart(4, '0'), key = pairKey(a, b);
    right.bonds[key] = { a, b, seconds: 3, at: t, lastNear: t, run: 2 };
    if (i % 3) left.bonds[key] = { ...right.bonds[key], seconds: i % 7 };
  }
  function check() {
    const union = {};
    for (const key of new Set([...Object.keys(left.bonds), ...Object.keys(right.bonds)])) {
      const x = left.bonds[key], y = right.bonds[key];
      const fresh = !x ? y : !y ? x : x.at !== y.at ? x.at > y.at ? x : y : JSON.stringify(x) < JSON.stringify(y) ? x : y;
      union[key] = { ...fresh, seconds: Math.max(x?.seconds || 0, y?.seconds || 0) };
    }
    const expected = Object.fromEntries(Object.entries(union).sort(([a, x], [b, y]) => y.at - x.at || a.localeCompare(b)).slice(0, LIFE.bondLimit));
    assert.equal(JSON.stringify(mergeLife(left, right, { tick: t }).bonds), JSON.stringify(expected));
  }
  left.bonds['a|x'] = { a: 'a', b: 'x', seconds: 80, at: t - 1, lastNear: t - 1, run: 1 };
  check();
  left.bonds['a|x'].at = t + 1;
  const key = 'a|fish-0001';
  left.bonds[key] = { extra: { n: 2 }, ...left.bonds[key], seconds: 11 };
  right.bonds[key] = { ...right.bonds[key], extra: { n: 1 } };
  for (const b of ['\u00e9', 'e\u0301']) left.bonds[pairKey('a', b)] = { a: 'a', b, seconds: 0, at: t, lastNear: t, run: 0 };
  check();
});

test('关系验证核对整条键和真实创建凭据，旧字典的索引名可以与凭据标识不同', () => {
  const life = newLife(t), a = 'a|part', b = 'born:b', row = { a, b, seconds: 3, at: t, lastNear: t, run: 2 };
  const key = pairKey(a, b);
  life.bonds[key] = row;
  const legacy = { roots: {}, ops: { older: { kind: 'fish', id: a } }, breeding: { other: { status: 'born', baby: { id: b } } } };
  assert(validateLife(life, legacy));
  const indexed = { roots: {}, ops: { [a]: legacy.ops.older }, breeding: { b: legacy.breeding.other } };
  assert(validateLife(life, indexed));
  for (const bad of [key + 'x', key.replace('part|', 'part-'), key.replace('part', 'past'), key.replace('born', 'barn')]) {
    assert(!validateLife({ ...life, bonds: { [bad]: row } }, indexed));
  }
  assert(!validateLife(life, { ...indexed, ops: { [a]: { kind: 'fish', id: 'x' } } }));
});
test('饥饿游动换相按原鱼标识逐字计算，兼容改名标识和回退时间', () => {
  const fish = { id: '海🐟:甲', created: 100000, lastFed: -200000000 };
  for (const id of ['海🐟:甲', 'id:2', '海🐟:甲']) {
    fish.id = id;
    for (const at of [0, 99999, 100000, 111999, 112000, 232000, 123321, 123321]) {
      const phase = Math.floor((at - fish.created) / 12000);
      const value = hash(`${id}:${phase}`);
      assert.deepEqual(idleMotion({}, fish, at), { dx: value % 3 - 1, dy: Math.floor(value / 3) % 3 - 1 });
    }
  }
});
