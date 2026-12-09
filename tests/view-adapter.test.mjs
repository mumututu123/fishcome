import test from 'node:test';
import { addFixture } from './capacity-fish.mjs';
import assert from 'node:assert/strict';
import { World, CONFIG, MONUMENT as engineMonument, EYES as engineEyes } from '../www/engine.js';
import { weatherAt, lightDepth, pairKey } from '../www/life.js';
import { activeLegend, legendSchedule, legendGeometry } from '../www/legends.js';
import { activeEvent, eventSchedule, eventPosition } from '../www/random-events.js';
import { eventGlyphs } from '../www/random-event-visuals.js';
import { echoCells, friendSignals, hasFriendSecret } from '../www/easter-eggs.js';
import { predatorCells } from '../www/population.js';
import { bubbleState, bubbleGlyph, BUBBLE_COLOR } from '../www/bubbles.js';
import { CHAT_FLOOR } from '../www/chat.js';
import * as adapter from '../www/render/view-adapter.js';

function populatedWorld() {
  const seed = '00000000-0000-4000-8000-000000000001';
  const world = new World(0, seed, { populate: false });
  const data = world.data, now = 586445000;
  const a = crypto.randomUUID(), b = crypto.randomUUID(), scene = crypto.randomUUID();
  const cells = [{ x: 0, y: 0, ch: 'o', color: '#88aacc' }, { x: 1, y: 0, ch: '木', color: '#88aacc' }];
  for (const [id, kind, x, y] of [[a, 'fish', 998, 20], [b, 'fish', 5, 20], [scene, 'scene', 20, 50]]) {
    addFixture(world, { id, actor: kind, nick: kind, t: 0, kind, x, y, cells, cost: 2 });
  }
  data.tick = now;
  data.scenes[CHAT_FLOOR] = { x: 0, y: 0 };
  data.chars.echo = { id: 'echo', entity: CHAT_FLOOR, kind: 'scene', chat: 'past', x: 1, y: 20, ch: '木' };
  data.chars.food = { id: 'food', kind: 'food', ch: '食', x: 12, y: 24, born: now - 500 };
  data.chars.weed = { id: 'weed', kind: 'seaweed', ch: '草', x: 22, y: 60, created: now - 3600000 };
  const story = { id: 'greeting0', kind: 'reunion', fish: a, other: b, at: now - 1000 };
  for (let i = 1; !hasFriendSecret(story); i++) story.id = `greeting${i}`;
  data.life.stories[story.id] = story;
  data.life.bonds[pairKey(a, b)] = { seconds: 45, lastNear: now };
  const legend = legendSchedule(data.roots, seed, 977), event = eventSchedule(data.roots, seed, 1629);
  assert.equal(legend.kind, 'ship'); assert.equal(event.kind, 'bottle');
  data.legends.events[legend.id] = { seed, slot: legend.slot, at: legend.started, arms: {}, drops: [], minute: 0 };
  data.life.events[event.id] = { id: event.id, seed, slot: event.slot, kind: event.kind, at: event.started, x: 20, y: 5, fishes: [], plants: [] };
  data.population.predators.p = { id: 'p', x: 32, y: 33, facing: -1 };
  data.population.eruption = { x: 40, at: now, particles: {} };
  data.population.illnesses[a] = { at: now - 1000 };
  data.population.illnesses[b] = { at: now - 2000, curedAt: now - 1000 };
  data.rocks.r = { id: 'r', x: 63, y: 77 };
  data.bubbles.b = { id: 'b', born: now - 2000, depth: 60, x: 22 };
  return { world, data, now, a, b, scene };
}

test('shared constants preserve the original six eyes, depth and terrain-adjusted monument', () => {
  const { world } = populatedWorld();
  assert.equal(adapter.EYES, engineEyes);
  assert.deepEqual([...adapter.EYES], ['0', 'O', 'o', '。', '.', '口']);
  assert.equal(adapter.WORLD_WIDTH, CONFIG.width);
  assert.equal(adapter.WORLD_DEPTH, CONFIG.depth);
  assert.equal(adapter.WORLD_DEPTH, 101);
  assert.equal(adapter.MONUMENT, engineMonument);
  assert.equal(adapter.MONUMENT.x, 610);
  assert(Object.isFrozen(adapter.MONUMENT) && Object.isFrozen(adapter.MONUMENT.rows));
  assert.deepEqual(adapter.monumentForDepths(world.data.terrain.depths), world.monument);
});

test('two-argument snapshot faithfully derives every visual layer from a real World', () => {
  const { world, data, now, a, scene } = populatedWorld();
  const before = structuredClone(data);
  const snapshot = adapter.extractViewSnapshot(data, { now, width: 320, height: 240 });
  assert.deepEqual(structuredClone(snapshot), snapshot);
  const weather = weatherAt(data, now), legend = activeLegend(data, now), event = activeEvent(data, now);
  assert.equal(weather.type, 'light');
  assert.deepEqual(snapshot.weather, { ...weather, depth: lightDepth(weather) });
  assert.deepEqual(snapshot.legend, { ...legend, cells: legendGeometry(data, legend, now, world.sceneryMap()) });
  assert.deepEqual(snapshot.event, { ...event, glyphs: eventGlyphs(data, event, now), position: eventPosition(event, now) });
  assert(echoCells(data).has('echo'));
  assert.deepEqual(snapshot.echoIds, echoCells(data));
  assert(friendSignals(data, now).length);
  assert.deepEqual(snapshot.friendSignals, friendSignals(data, now));
  assert.deepEqual(snapshot.predators, predatorCells(data.population.predators.p).map(c => ({ ...c, glow: c.ch === '鲨' })));
  assert.equal(snapshot.eruption, data.population.eruption);
  assert.deepEqual(snapshot.rocks, [data.rocks.r]);
  assert.deepEqual(snapshot.bubbles, [{ ...bubbleState(data.bubbles.b, now), ch: bubbleGlyph(data.bubbles.b), color: BUBBLE_COLOR }]);
  assert.deepEqual(snapshot.sickFishIds, new Set([a]));
  assert.deepEqual(snapshot.monument, world.monument);
  assert.equal(snapshot.terrainDepths, data.terrain.depths);
  assert(snapshot.fishes.some(f => f.id === a && f.cells.length === 2));
  assert(snapshot.sceneCells.some(c => c.entity === scene && c.x >= 20));
  assert.equal(snapshot.foodCells[0].id, 'food');
  assert.equal(snapshot.seaweedCells[0].id, 'weed');
  assert.deepEqual(data, before);
});

test('snapshot excludes live validator controls and unused cell owner indexes', () => {
  const { data, now } = populatedWorld();
  const controls = { validateTarget: () => true, getNow: () => now };
  const cache = new adapter.ViewSnapshotCache();
  for (const snapshot of [
    adapter.extractViewSnapshot(data, { now, ...controls }),
    adapter.extractViewSnapshot(data, { now }, { cache, revision: 1, ...controls }),
  ]) {
    assert.deepEqual(structuredClone(snapshot), snapshot);
    for (const key of ['validateTarget', 'getNow', 'fishCellOwner', 'sceneCellOwner']) assert(!Object.hasOwn(snapshot, key), key);
  }
});

test('legend clipping matches World.sceneryMap and does not block arms at a monument', () => {
  const { world, data } = populatedWorld();
  const seed = data.terrain.seed;
  let legend;
  for (let slot = 1; !legend; slot++) {
    const schedule = legendSchedule(data.roots, seed, slot);
    if (schedule?.kind === 'cthulhu') legend = schedule;
  }
  const now = legend.started + 60000;
  data.legends.events = { [legend.id]: { seed, slot: legend.slot, at: legend.started, arms: {}, drops: [] } };
  const live = activeLegend(data, now), original = legendGeometry(data, live, now, new Set());
  const arm = original.find(c => c.role === 'arm');
  assert(arm, 'fixture must show an arm');
  const check = () => {
    const expected = legendGeometry(data, live, now, world.sceneryMap());
    assert(expected.length < original.length);
    assert.deepEqual(adapter.extractViewSnapshot(data, { now }).legend.cells, expected);
  };
  data.rocks.block = { x: arm.x, y: arm.y };
  check(); delete data.rocks.block;
  data.scenes.block = { x: arm.x, y: arm.y };
  data.chars.block = { id: 'block', entity: 'block', kind: 'scene', x: 0, y: 0 };
  check(); delete data.chars.block; delete data.scenes.block;
  data.population.predators.block = { id: 'block', x: arm.x, y: arm.y, facing: 1 };
  check(); delete data.population.predators.block;
  const expected = legendGeometry(data, live, now, world.sceneryMap());
  const visibleArm = expected.find(c => c.role === 'arm');
  assert(visibleArm);
  const monument = { x: visibleArm.x, y: visibleArm.y, rows: ['X'] };
  assert.deepEqual(adapter.extractViewSnapshot(data, { now, monument }).legend.cells, expected);
});

test('every layer and clock honors state overrides; extras take precedence', () => {
  const { data, now } = populatedWorld();
  const state = {
    tick: now + 100, now, stepMs: 200, terrainDepths: new Uint8Array(1000).fill(90), monument: { x: 3, y: 6, rows: ['m'] },
    weather: { type: 'calm' }, legend: { id: 'legend', cells: [] }, event: { id: 'event', glyphs: [], position: { x: 4, y: 5 } },
    eruption: { x: 15 }, predators: [], rocks: [], bubbles: [], sceneCells: [], fishes: [], foodCells: [], seaweedCells: [],
    echoIds: new Set(['echo-override']), sickFishIds: new Set(['sick-override']), friendSignals: [],
  };
  const snapshot = adapter.extractViewSnapshot(data, state);
  for (const [key, value] of Object.entries(state)) assert.equal(snapshot[key], value, key);
  const extras = { ...state, tick: now + 200, now: now + 300, weather: { type: 'current' }, legend: { id: 'new' }, event: { id: 'new' }, fishes: [], echoIds: new Set() };
  const preferred = adapter.extractViewSnapshot(data, state, extras);
  for (const [key, value] of Object.entries(extras)) assert.equal(preferred[key], value, key);
});

test('snapshot cache reuses char-derived structures only within a revision and respects invalidate()', () => {
  const { data, now, a } = populatedWorld();
  const cache = new adapter.ViewSnapshotCache();
  const first = cache.extract(data, { now }, { revision: 1 });
  const second = cache.extract(data, { now: now + 100 }, { revision: 1 });
  for (const key of ['fishes', 'sceneCells', 'foodCells', 'rocks', 'echoIds', 'fishGlyphPalette']) assert.equal(second[key], first[key], key);
  assert.deepEqual(second, adapter.extractViewSnapshot(data, { now: now + 100 }));
  const run = first.fishes.find(f => f.id === a);
  assert.deepEqual(run.glyphIndices.map(index => first.fishGlyphPalette[index]), run.cells.map(cell => ({
    ch: cell.ch, color: cell.color, glow: adapter.EYES.has(cell.ch),
  })));
  const interpolated = cache.extract(data, { now }, { revision: 1, swims: new Map([[a, 5]]), swimProgress: .5 });
  assert.equal(interpolated.fishes.find(f => f.id === a).cells, run.cells);
  assert.equal(interpolated.fishes.find(f => f.id === a).x, run.x - .5);
  data.chars.food2 = { id: 'food2', kind: 'food', x: 1, y: 2 };
  const third = adapter.extractViewSnapshot(data, { now }, { cache, revision: 2 });
  assert.notEqual(third.foodCells, first.foodCells);
  assert(third.foodCells.some(c => c.id === 'food2'));
  const other = structuredClone(data);
  assert.notEqual(cache.extract(other, { now }, { revision: 2 }).fishes, third.fishes);
  cache.invalidate();
  assert.notEqual(cache.extract(data, { now }, { revision: 2 }).fishes, third.fishes);
});

test('cached extraction scans the character table only when the explicit revision or invalidation changes', () => {
  const { data, now, a, b } = populatedWorld();
  let scans = 0;
  data.chars = new Proxy(data.chars, { ownKeys(target) { scans++; return Reflect.ownKeys(target); } });
  const cache = new adapter.ViewSnapshotCache();
  const before = cache.extract(data, { now, revision: 1 });
  assert.equal(scans, 1);
  for (let i = 1; i < 10; i++) cache.extract(data, { now: now + i, revision: 1 });
  assert.equal(scans, 1);
  const cell = before.fishes.find(fish => fish.id === a).cells[0];
  assert(before.fishes.some(run => run.id === a && run.cells.some(c => c.id === cell.id)));
  cell.entity = b;
  const after = cache.extract(data, { now, revision: 2 });
  assert.equal(scans, 2);
  assert(after.fishes.some(run => run.id === b && run.cells.some(c => c.id === cell.id)));
  cache.invalidate();
  cache.extract(data, { now, revision: 2 });
  assert.equal(scans, 3);
});

test('same-tick World.apply mutations rebuild without revisions; explicit revisions opt into reuse', () => {
  const { world, data, now } = populatedWorld();
  const cache = new adapter.ViewSnapshotCache(), view = { now };
  const first = cache.extract(data, view);
  const fish = crypto.randomUUID(), scene = crypto.randomUUID();
  const cells = [{ x: 0, y: 0, ch: 'o', color: '#88aacc' }, { x: 1, y: 0, ch: 'x', color: '#88aacc' }];
  const add = (id, kind, x) => {
    const result = addFixture(world, { id, actor: id, nick: kind, t: now, kind, x, y: 10, cells, cost: 2 });
    assert.equal(result, id);
  };
  add(fish, 'fish', 100);
  add(scene, 'scene', 110);
  const food = crypto.randomUUID();
  const fed = addFixture(world, { id: food, actor: food, nick: 'food', kind: 'food', t: now, x: 150, y: 0, ch: 'x', color: '#88aacc', cost: 1 });
  assert.equal(fed, food);
  assert.equal(data.tick, now);
  const second = cache.extract(data, view);
  assert(!first.fishes.some(f => f.id === fish));
  assert(second.fishes.some(f => f.id === fish));
  assert(second.sceneCells.some(c => c.entity === scene));
  assert(second.foodCells.some(c => c.id === food));
  const cached = cache.extract(data, { ...view, revision: 1 });
  const another = crypto.randomUUID();
  add(another, 'fish', 120);
  assert.equal(data.tick, now);
  assert.equal(cache.extract(data, { ...view, revision: 1 }).fishes, cached.fishes);
  const refreshed = cache.extract(data, { ...view, revision: 2 });
  assert(refreshed.fishes.some(f => f.id === another));
  const nullRevision = cache.extract(data, { ...view, revision: 2 }, { revision: null });
  assert.notEqual(nullRevision.fishes, refreshed.fishes);
  assert.notEqual(cache.extract(data, { ...view, revision: null }).fishes, nullRevision.fishes);
});

test('explicit null disables all optional layers in state and extras, including normalization', () => {
  const { data, now } = populatedWorld();
  const disabled = { monument: null, legend: null, event: null, weather: null, eruption: null };
  for (const snapshot of [
    adapter.extractViewSnapshot(data, { now, ...disabled }),
    adapter.extractViewSnapshot(data, { now }, disabled),
    adapter.normalizeViewSnapshot(disabled),
  ]) for (const key of Object.keys(disabled)) assert.equal(snapshot[key], null, key);
});

test('consumables preserve character-table order while applying seaweed appearance', () => {
  const { data, now } = populatedWorld();
  data.chars.food2 = { id: 'food2', kind: 'food', x: 13, y: 25, born: now };
  data.chars.weed2 = { id: 'weed2', kind: 'seaweed', x: 24, y: 60, created: now, swayFromX: 23, swayAt: now };
  const snapshot = adapter.extractViewSnapshot(data, { now });
  assert.deepEqual(snapshot.consumables.map(c => [c.id, c.kind]), [
    ['food', 'food'], ['weed', 'seaweed'], ['food2', 'food'], ['weed2', 'seaweed'],
  ]);
  assert.equal(snapshot.consumables[3], snapshot.seaweedCells[1]);
  assert.equal(snapshot.consumables[3].x, 23);
});

test('live environmental target validation uses the current world and clock', () => {
  const { data, now } = populatedWorld();
  let clock = now;
  const snapshot = adapter.extractViewSnapshot(data, { now });
  const validate = adapter.createLiveTargetValidator(data, () => clock);
  const valid = (kind, id) => validate({ kind, id });
  const legend = snapshot.legend.id, event = snapshot.event.id;
  for (const id of ['predator', 'rock', 'volcano']) assert(valid('ecosystem', id));
  assert(valid('legend', legend)); assert(valid('event', event));
  delete data.population.predators.p; delete data.rocks.r;
  assert(!valid('ecosystem', 'predator')); assert(!valid('ecosystem', 'rock'));
  clock = now + 30000;
  assert(!valid('ecosystem', 'volcano'));
  data.population.eruption.particles.p = { x: 40, y: 20 };
  assert(valid('ecosystem', 'volcano'));
  clock = Math.max(snapshot.legend.ends, snapshot.event.started + snapshot.event.duration);
  assert(!valid('legend', legend)); assert(!valid('event', event));
  assert.equal(data.tick, now);
});

test('default live target validation reads wall clock at each click, even with a stalled tick', t => {
  const { data, now } = populatedWorld();
  const event = activeEvent(data, now), legend = activeLegend(data, now);
  const validate = adapter.createLiveTargetValidator(data);
  let clock = now;
  t.mock.method(Date, 'now', () => clock);
  const targets = [
    [{ kind: 'event', id: event.id }, event.started + event.duration],
    [{ kind: 'legend', id: legend.id }, legend.ends],
    [{ kind: 'ecosystem', id: 'volcano' }, now + 30000],
  ].sort((a, b) => a[1] - b[1]);
  for (const [target, expires] of targets) {
    clock = expires - 1;
    assert(validate(target), `active ${target.kind} should be clickable`);
    clock = expires;
    assert(!validate(target), `expired ${target.kind} should not be clickable`);
    assert.equal(data.tick, now);
  }
});
