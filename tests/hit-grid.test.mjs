import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { dirname, resolve, basename } from 'node:path';
import { HitGrid } from '../www/render/hit-grid.js';
import { adaptWorldToViewSnapshot, normalizeViewSnapshot, swimPose, cellPosition, createLiveTargetValidator, ViewSnapshotCache } from '../www/render/view-adapter.js';
import { WebGL2Renderer } from '../www/render/webgl2-renderer.js';

test('all pure rendering modules and their recursive dependencies exclude simulation modules', () => {
  const visited = new Set();
  function visit(path) {
    if (visited.has(path)) return;
    visited.add(path);
    assert(!['engine.js', 'simulation-rows.js'].includes(basename(path)), path);
    const source = readFileSync(path, 'utf8');
    for (const [, specifier] of source.matchAll(/(?:\b(?:import|export)\s+(?:[^;]*?\s+from\s*)?|\bimport\s*\(\s*)['"]([^'"]+)['"]/g)) {
      if (specifier.startsWith('.')) visit(resolve(dirname(path), specifier));
    }
  }
  for (const file of ['webgl2-3d-scene.js', 'jelly-shader.js', 'webgl2-3d-entities.js']) visit(resolve('www/render', file));
  // The composition root intentionally links the legacy CPU painter; its direct imports are guarded in render-host.test.mjs.
  for (const file of readdirSync('www/render', { recursive: true }).filter(name => name.endsWith('.js') && name !== 'index.js')) visit(resolve('www/render', file));
  for (const file of ['world-constants.js', 'ambient-view.js']) visit(resolve('www', file));
});

const allow = () => true;

function frame(grid, at = 5, monument = null) {
  grid.beginFrame({ revision: at, at, paintedLeft: 999, paintedTop: 10, paintedSize: 10, width: 100, height: 100, monument });
}

test('monument, overlapping fish, wrapped scene and event are hit in original priority order', () => {
  const grid = new HitGrid();
  frame(grid, 5, { x: 0, y: 10, w: 1, h: 1 });
  grid.addEventTarget('event', 'bottle', 0, 0, 30, 20);
  grid.addSceneCell(999, 10, 'scene-cell', 'scene');
  grid.addSceneCell(0, 10, 'seam-cell', 'seam');
  grid.addFishCell(0, 0, 20, 'bottom-cell', 'bottom', 3);
  grid.addFishCell(0, 0, 20, 'top-cell', 'top', 8);
  grid.endFrame();
  assert.deepEqual(grid.hit(15, 5, { validate: allow }), { kind: 'monument' });
  assert.deepEqual(grid.hit(5, 5, { validate: allow }), { kind: 'fish', id: 'top' });
  assert.deepEqual(grid.hit(5, 5, { validate: target => target.id !== 'top' }), { kind: 'fish', id: 'bottom' });
  assert.deepEqual(grid.hit(5, 5, { validate: target => target.kind !== 'fish' }), { kind: 'scene', id: 'scene', cell: 'scene-cell' });
  assert.deepEqual(grid.hit(5, 5, { validate: target => target.kind === 'event' }), { kind: 'event', id: 'bottle' });
  assert.equal(grid.hit(40, 5, { validate: allow }), null);
  frame(grid, 6);
  grid.addSceneCell(0, 10, 'seam-cell', 'seam');
  grid.endFrame();
  assert.deepEqual(grid.hit(15, 5, { validate: allow }), { kind: 'scene', id: 'seam', cell: 'seam-cell' });
  grid.dispose();
});

test('presented-frame timestamps select the correct interpolated position at 240fps and static position at 2fps', () => {
  const grid = new HitGrid({ maxFrames: 4 });
  for (let i = 0; i < 5; i++) {
    frame(grid, 100 + i * 1000 / 240);
    grid.addFishCell(i * 10, 0, 10, 'cell', 'fish', 1);
    grid.endFrame();
  }
  assert.equal(grid.hit(5, 5, { at: 100, validate: allow }), null);
  assert.deepEqual(grid.hit(15, 5, { at: 106, validate: allow }), { kind: 'fish', id: 'fish' });
  assert.equal(grid.hit(45, 5, { at: 106, validate: allow }), null);
  assert.deepEqual(grid.hit(45, 5, { validate: allow }), { kind: 'fish', id: 'fish' });
  frame(grid, 600);
  grid.addFishCell(70, 0, 10, 'cell', 'fish', 1);
  grid.endFrame();
  assert.deepEqual(grid.hit(45, 5, { at: 599, validate: allow }), { kind: 'fish', id: 'fish' });
  assert.deepEqual(grid.hit(75, 5, { at: 600, validate: allow }), { kind: 'fish', id: 'fish' });
  grid.dispose();
  assert.equal(grid.hit(75, 5, { validate: allow }), null);
});

test('validation sees the painted cell and owner, rejecting removed and re-owned entities', () => {
  const grid = new HitGrid();
  frame(grid);
  grid.addFishCell(0, 0, 10, 'survivor', 'living', 1);
  grid.addFishCell(0, 0, 10, 'transferred', 'old', 2);
  grid.addFishCell(0, 0, 10, 'deleted', 'gone', 3);
  grid.endFrame();
  const owners = { survivor: 'living', transferred: 'new' }, checked = [];
  assert.deepEqual(grid.hit(1, 1, { validate: target => {
    checked.push(target);
    return owners[target.cell] === target.owner;
  } }), { kind: 'fish', id: 'living' });
  assert.deepEqual(checked, [
    { kind: 'fish', id: 'gone', cell: 'deleted', owner: 'gone' },
    { kind: 'fish', id: 'old', cell: 'transferred', owner: 'old' },
    { kind: 'fish', id: 'living', cell: 'survivor', owner: 'living' },
  ]);
});

test('adapter converts plain world cells and interpolated poses without engine methods or mutation', () => {
  const world = { tick: 1000, terrain: { depths: new Uint8Array(1000).fill(90) },
    fishes: { f: { x: 0, y: 20, facing: -1 } }, scenes: { s: { x: 999, y: 20 } },
    chars: { a: { id: 'a', entity: 'f', kind: 'fish', x: 1, y: 0, ch: '鱼', color: '#fff' },
      b: { id: 'b', entity: 's', kind: 'scene', x: 1, y: 0, ch: 'e\u0301' },
      c: { id: 'c', kind: 'food', x: 5, y: 5 }, d: { id: 'd', kind: 'seaweed', x: 8, y: 8 } } };
  const before = structuredClone(world);
  const snapshot = adaptWorldToViewSnapshot(world, { camera: { x: 999, y: 20 }, width: 100, height: 100, dpr: 1.5 },
    { now: 1100, swims: new Map([['f', 5]]), swimProgress: .5, echoIds: new Set(['b']), eventGlyphs: [{ ch: '信', x: 1, y: 2 }] });
  assert.equal(snapshot.worldWidth, 1000);
  assert.equal(snapshot.terrainDepths.length, 1000);
  assert.equal(snapshot.fishes[0].x, -.5);
  assert.equal(snapshot.fishes[0].cells[0].id, 'a');
  assert.deepEqual(cellPosition(snapshot.fishes[0], snapshot.fishes[0].cells[0]), { x: -1.5, y: 20 });
  assert.equal(snapshot.sceneCells[0].x, 1000);
  assert.equal(snapshot.foodCells[0].id, 'c');
  assert.equal(snapshot.seaweedCells[0].id, 'd');
  assert(snapshot.echoIds.has('b'));
  assert.equal(snapshot.event.glyphs[0].ch, '信');
  assert.deepEqual(world, before);
  assert.deepEqual(swimPose({}, { x: 0, y: 20, facing: -1 }, 5, .5), { x: -.5, y: 20, facing: -1 });
  assert.equal(normalizeViewSnapshot(snapshot).fishes, snapshot.fishes);
});

test('renderer fails explicitly when the dedicated canvas cannot provide WebGL2', () => {
  assert.throws(() => new WebGL2Renderer({ getContext: () => null }), /WebGL2/i);
});

test('a dedicated renderer releases current and non-current GPU programs and other owned objects', () => {
  const live = new Map();
  let activeProgram;
  const allocate = type => { const object = {}; live.set(object, type); return object; };
  const remove = object => live.delete(object);
  const gl = new Proxy({
    createProgram: () => allocate('program'), createShader: () => allocate('shader'),
    createBuffer: () => allocate('buffer'), createVertexArray: () => allocate('vao'),
    getShaderParameter: () => true, getProgramParameter: () => true,
    useProgram: program => { activeProgram = program; },
    deleteProgram: program => { if (activeProgram !== program) remove(program); },
    deleteShader: remove, deleteBuffer: remove, deleteVertexArray: remove,
  }, { get: (target, key) => target[key] ?? (() => {}) });
  const renderer = new WebGL2Renderer({ getContext: () => gl });
  assert.equal([...live.values()].filter(type => type === 'program').length, 2);
  renderer.dispose();
  renderer.dispose();
  assert.deepEqual([...live.values()], []);
});

test('adapter accepts the simulation patch direction buckets and computes fish bounds', () => {
  const data = { fishes: { f: { x: 0, y: 20, facing: 1 } }, chars: [
    { kind: 'fish', entity: 'f', id: 'a', x: -1, y: -2 },
    { kind: 'fish', entity: 'f', id: 'b', x: 3, y: 4 },
  ] };
  const swims = Array(9); swims[5] = ['f'];
  const view = adaptWorldToViewSnapshot(data, {}, { swims, swimProgress: .5 });
  assert.equal(view.fishes[0].x, -.5);
  assert.deepEqual(view.fishes[0].bounds, { minX: -1, maxX: 3, minY: -2, maxY: 4 });
});

test('ecosystem tiles are half-open and event priority does not depend on registration order', () => {
  const grid = new HitGrid();
  frame(grid);
  grid.addEventTarget('event', 'bottle', 0, 0, 30, 20);
  grid.addEventTarget('legend', 'legend', 0, 0, 30, 20);
  grid.addEventTarget('ecosystem', 'rock', 0, 0, 10, 10);
  grid.addEventTarget('ecosystem', 'volcano', 0, 0, 10, 10);
  grid.addEventTarget('ecosystem', 'predator', 0, 0, 10, 10);
  grid.endFrame();
  assert.deepEqual(grid.hit(5, 5, { validate: allow }), { kind: 'ecosystem', id: 'predator' });
  assert.deepEqual(grid.hit(10, 5, { validate: allow }), { kind: 'legend', id: 'legend' });
  assert.deepEqual(grid.hit(5, 5, { validate: t => t.id !== 'predator' }), { kind: 'ecosystem', id: 'volcano' });
});

test('historical frames retain their painted monument bounds when the producer reuses its object', () => {
  const grid = new HitGrid();
  const monument = { x: 999, y: 10, w: 1, h: 1 };
  frame(grid, 5, monument);
  grid.endFrame();
  monument.x = 0;
  frame(grid, 6, monument);
  grid.endFrame();
  assert.deepEqual(grid.hit(5, 5, { at: 5, validate: allow }), { kind: 'monument' });
  assert.equal(grid.hit(5, 5, { validate: allow }), null);
  assert.deepEqual(grid.hit(15, 5, { validate: allow }), { kind: 'monument' });
});

test('normalizing two snapshots does not share mutable default ID sets', () => {
  const first = normalizeViewSnapshot(), second = normalizeViewSnapshot();
  first.echoIds.add('echo');
  first.sickFishIds.add('sick');
  assert(!second.echoIds.has('echo'));
  assert(!second.sickFishIds.has('sick'));
});

test('HitGrid requires a validation function even when there are no frames', () => {
  const grid = new HitGrid();
  for (const options of [undefined, null, {}, { validate: true }, { validate: null }]) {
    assert.throws(() => grid.hit(1, 1, options), {
      name: 'TypeError', message: 'HitGrid.hit requires a validate function',
    });
  }
  frame(grid);
  grid.addFishCell(0, 0, 10, 'a', 'f', 1);
  grid.endFrame();
  assert.throws(() => grid.hit(1, 1), TypeError);
});

// Record the data actually submitted to WebGL, rather than intercepting the
// renderer's layer methods. Glyphs are identified by their raster upload and
// texture/UV at draw time, so this also detects incorrect page bindings.
function webglFixture({ pageSize = 256, maxPages = 8, failAt } = {}) {
  const live = new Map(), draws = [], uniformUnits = new Map();
  const textures = new Map(), shaders = new Map(), programs = new Map();
  let active, unit = 0, data, painted;
  const allocate = kind => {
    if (failAt === kind) return null;
    const resource = {};
    live.set(resource, kind);
    return resource;
  };
  const remove = object => live.delete(object);
  const gl = new Proxy({
    TEXTURE0: 100, TEXTURE_2D: 101,
    createProgram: () => allocate('program'), createShader: () => allocate('shader'),
    createBuffer: () => allocate('buffer'), createVertexArray: () => allocate('vao'),
    createTexture: () => allocate('texture'),
    deleteProgram: remove, deleteShader: remove, deleteBuffer: remove, deleteVertexArray: remove, deleteTexture: remove,
    shaderSource: (shader, source) => shaders.set(shader, source),
    attachShader: (program, shader) => programs.set(program, (programs.get(program) ?? '') + shaders.get(shader)),
    getShaderParameter: () => true, getProgramParameter: () => true,
    getUniformLocation: (program, name) => ({ program, name }),
    uniform1i: (location, value) => uniformUnits.set(location.name, value),
    useProgram: program => { active = program; },
    activeTexture: value => { unit = value - 100; },
    bindTexture: (_, texture) => { textures.set(unit, texture); },
    texSubImage2D: (_, level, x, y) => {
      const texture = textures.get(unit);
      texture.uploads ??= new Map();
      texture.uploads.set(x + ',' + y, painted);
    },
    getParameter: () => false,
    vertexAttribPointer: () => { if (failAt === 'attribute') throw new Error('attribute setup failed'); },
    bufferData: (_, array, usage, offset, length) => { data = Array.from(array.subarray(offset, offset + length)); },
    drawArraysInstanced: (mode, first, vertices, count) => {
      const kind = programs.get(active).includes('sampler2D') ? 'glyph' : 'rect';
      const stride = data.length / count;
      const instances = Array.from({ length: count }, (_, i) => {
        const fields = data.slice(i * stride, (i + 1) * stride);
        if (kind === 'rect') return { kind, x: fields[0], y: fields[1], width: fields[2], height: fields[3],
          color: fields.slice(4, 7).map(value => Math.round(value * 255)), alpha: fields[7] };
        const page = fields[9] ?? 0;
        const key = Math.floor(fields[4] * pageSize + 1e-5) + ',' + Math.floor(fields[5] * pageSize + 1e-5);
        return { kind, ch: textures.get(page)?.uploads?.get(key), page,
          centerX: fields[0] + fields[2] / 2, centerY: fields[1] + fields[3] / 2 };
      });
      draws.push({ kind, instances, textures: new Map(textures) });
    },
  }, { get: (target, key) => target[key] ?? (() => {}) });
  const canvas = { width: 0, height: 0, getContext: () => gl };
  const raster = { width: 0, height: 0, getContext: () => ({
    clearRect() {}, fillText(ch) { painted = ch; },
  }) };
  return { canvas, gl, live, draws, uniformUnits,
    createRenderer: () => new WebGL2Renderer(canvas, { atlas: { pageSize, maxPages, createCanvas: () => raster } }) };
}

function view(overrides = {}) {
  return { width: 240, height: 200, dpr: 1.5, camera: { x: 10, y: 20 }, cell: 10, scale: 1,
    terrainDepths: new Uint8Array(1000).fill(90), monument: null, ...overrides };
}

const fishRun = (id, cell, ch, x = 10, y = 20, facing = 1, cx = 0, cy = 0) => ({
  id, x, y, facing, cells: [{ id: cell, x: cx, y: cy, ch, color: '#fff' }],
});
const sceneCell = (id, entity, x, y, ch) => ({ id, entity, x, y, ch, color: '#fff' });

test('settled fish reuse the drawn vertices and painted targets until pose, camera or topology changes', () => {
  const { createRenderer, draws } = webglFixture({ pageSize: 32, maxPages: 1 });
  const r = createRenderer(), cache = new ViewSnapshotCache();
  const world = { fishes: { f: { x: 10, y: 20, facing: 1 } },
    chars: { a: { kind: 'fish', entity: 'f', id: 'a', x: 0, y: 0, ch: 'A', color: '#fff' } } };
  let revision = 1;
  function draw(at, changes) {
    draws.length = 0;
    r.draw(cache.extract(world, view({ weather: null, legend: null, event: null, friendSignals: [], ...changes }), { revision }), at);
    return draws.flatMap(draw => draw.instances).filter(item => item.kind === 'glyph')
      .map(item => [item.ch, item.centerX, item.centerY]);
  }
  const hit = (x, y, at) => r.hit(x, y, { at, validate: allow });
  try {
    const first = draw(1);
    const fish = { kind: 'fish', id: 'f' };
    for (const [at, camera, x, y] of [[7, { x: 14, y: 20 }, 85, 105], [14, { x: 10, y: 24 }, 125, 65]]) {
      // Warm the original view through a full history rotation before each independent pan.
      for (let t = at - 5; t <= at; t++) assert.deepEqual(draw(t), first);
      const grid = r.hitGrid, latest = grid.frames[(grid.next + grid.maxFrames - 1) % grid.maxFrames];
      assert(latest.fishSource, 'The frame immediately before the pan must reuse painted fish');
      assert.equal(latest.count, 1);
      assert.equal(latest.owners[0], 'f');
      assert.equal(latest.cells[0], 'a');
      assert.deepEqual([...latest.coordinates.slice(0, 3)], [120, 100, 10]);
      const moved = draw(at + .5, { camera });
      assert.deepEqual(moved.map(([ch]) => ch), ['A']);
      assert(Math.hypot(moved[0][1] - x, moved[0][2] - y) < .0001,
        `Expected the painted fish at (${x}, ${y}), got ${moved[0].slice(1)}`);
      assert.deepEqual(hit(x, y, at + .5), fish);
      assert.equal(hit(125, 105, at + .5), null);
      assert.deepEqual(hit(125, 105, at), fish);
      assert.equal(hit(x, y, at), null);
    }
    world.fishes.f.x += 4;
    cache.refreshPoses(world);
    assert.notDeepEqual(draw(15), first);
    assert.equal(hit(121, 101, 15), null);
    assert.deepEqual(hit(161, 101, 15), fish);
    assert.deepEqual(hit(121, 101, 14), fish);
    draw(16, { camera: { x: 14, y: 20 } });
    assert.deepEqual(hit(121, 101, 16), fish);
    assert.deepEqual(hit(161, 101, 15), fish);
    world.chars.a.ch = 'B';
    revision++;
    assert(draw(17).some(([ch]) => ch === 'B'));
    draw(18);
    assert(draw(19, { sickFishIds: new Set(['f']) }).some(([ch]) => ch === '郁'));
    draw(20);
    draw(21);
    // Both glyphs need the only slot. The old UV must be submitted before
    // food replaces it, and the next frame must recapture the fish.
    assert.deepEqual(draw(22, { consumables: [{ x: 14, y: 20, ch: 'F', color: '#aaa' }] }).map(([ch]) => ch), ['B', 'F']);
    assert.deepEqual(draw(23).map(([ch]) => ch), ['B']);
    assert.deepEqual(hit(161, 101, 22), fish);
  } finally { r.dispose(); }
});

test('renderer requires a live validator for hand-built snapshots', () => {
  const renderer = webglFixture().createRenderer();
  renderer.draw(view({ fishes: [fishRun('living', 'cell', 'L')] }), 100);
  assert.throws(() => renderer.hit(121, 101), { name: 'TypeError', message: 'WebGL2Renderer.hit requires a live validate function' });
  assert.throws(() => renderer.hit(121, 101, { validate: true }), { name: 'TypeError', message: 'WebGL2Renderer.hit requires a live validate function' });
  assert.deepEqual(renderer.hit(121, 101, { validate: allow }), { kind: 'fish', id: 'living' });
  renderer.setTargetValidator(target => target.id !== 'living');
  assert.equal(renderer.hit(121, 101, { validate: allow }), null);
  renderer.setTargetValidator(allow);
  assert.deepEqual(renderer.hit(121, 101), { kind: 'fish', id: 'living' });
  assert.equal(renderer.hit(121, 101, { validate: () => false }), null);
  for (const invalid of [true, false, 0, '', {}, 'validate']) {
    assert.throws(() => renderer.setTargetValidator(invalid), TypeError);
    assert.throws(() => renderer.hit(121, 101, { validate: invalid }), TypeError);
  }
  assert.deepEqual(renderer.hit(121, 101, { validate: null }), { kind: 'fish', id: 'living' });
  for (const clear of [null, undefined]) {
    renderer.setTargetValidator(allow);
    renderer.setTargetValidator(clear);
    assert.throws(() => renderer.hit(121, 101), TypeError);
    assert.deepEqual(renderer.hit(121, 101, { validate: allow }), { kind: 'fish', id: 'living' });
  }
  renderer.dispose();
});

test('renderer rejects dead, transferred and deleted entities between draws at 2fps, falling through to live targets', () => {
  const renderer = webglFixture().createRenderer();
  const world = { tick: 100, fishes: {}, scenes: { scene: { x: 10, y: 20 } }, chars: {}, rocks: { rock: { x: 10, y: 20 } } };
  for (const id of ['living', 'old', 'deleted']) {
    world.fishes[id] = { x: 10, y: 20, facing: 1 };
    world.chars[id] = { id, kind: 'fish', entity: id, x: 0, y: 0, ch: 'L', color: '#fff' };
  }
  world.chars.sc = { id: 'sc', kind: 'scene', entity: 'scene', x: 0, y: 0, ch: 'S', color: '#fff' };
  renderer.setTargetValidator(createLiveTargetValidator(world, () => 100));
  renderer.draw(adaptWorldToViewSnapshot(world, view()), 100);
  assert.deepEqual(renderer.hit(121, 101), { kind: 'fish', id: 'deleted' });
  delete world.fishes.deleted;
  assert.deepEqual(renderer.hit(121, 101, { at: 200 }), { kind: 'fish', id: 'old' });
  world.fishes.new = { x: 200, y: 20, facing: 1 };
  world.chars.old.entity = 'new';
  assert.deepEqual(renderer.hit(121, 101, { at: 300 }), { kind: 'fish', id: 'living' });
  assert.deepEqual(renderer.hit(121, 101, { at: 300, validate: target => target.kind !== 'fish' }),
    { kind: 'scene', id: 'scene', cell: 'sc' });
  delete world.fishes.living;
  assert.deepEqual(renderer.hit(121, 101, { at: 400 }), { kind: 'scene', id: 'scene', cell: 'sc' });
  delete world.scenes.scene;
  assert.deepEqual(renderer.hit(121, 101, { at: 500 }), { kind: 'ecosystem', id: 'rock' });
  delete world.rocks.rock;
  assert.equal(renderer.hit(121, 101, { at: 599 }), null);
  assert.equal(renderer.stats().frames, 1);
  renderer.dispose();
});

test('renderer ignores snapshot validators and combines independent bound and caller validation', () => {
  const renderer = webglFixture().createRenderer();
  const fishes = [fishRun('underneath', 'u', 'U'), fishRun('onTop', 't', 'T')];
  renderer.draw(view({ fishes, validateTarget: allow }), 100);
  assert.throws(() => renderer.hit(121, 101), TypeError);
  renderer.setTargetValidator(target => target.id !== 'onTop');
  renderer.draw(view({ fishes }), 101);
  assert.deepEqual(renderer.hit(121, 101, { at: 100 }), { kind: 'fish', id: 'underneath' });
  assert.equal(renderer.hit(121, 101, { at: 100, validate: target => target.id !== 'underneath' }), null);
  renderer.dispose();
});

test('renderer applies the bound live validator to historical event, legend and ecosystem targets', () => {
  const renderer = webglFixture().createRenderer();
  const position = { x: 10, y: 20 };
  const occasion = { kind: 'bottle', id: 'bottle1', position };
  const legend = { id: 'legend1', kind: 'ship', cells: [{ ...position, ch: '?' }] };
  const predators = [{ ...position, ch: '?' }];
  const eruption = { x: 10, at: -100000, particles: [{ ...position, born: 0 }] };
  const live = new Set(['predator', 'volcano', 'rock', 'legend1', 'bottle1']);
  renderer.setTargetValidator(target => live.has(target.id));
  renderer.draw(view({ rocks: [position], predators, eruption, legend, event: occasion }), 100);
  for (const [kind, id] of [['ecosystem','predator'], ['ecosystem','volcano'], ['ecosystem','rock'], ['legend','legend1'], ['event','bottle1']]) {
    assert.deepEqual(renderer.hit(121, 101), { kind, id });
    live.delete(id);
  }
  assert.equal(renderer.hit(121, 101), null);
  renderer.dispose();
});

test('submitted glyphs and colored rectangles retain painter order across scene, fish, food and preview layers', () => {
  const { createRenderer, draws } = webglFixture();
  const renderer = createRenderer();
  renderer.draw(view({
    tick: 400000, now: 400000,
    rocks: [{ x: 9, y: 19 }],
    predators: [{ x: 8, y: 19, ch: '鲨' }],
    legend: { kind: 'ship', cells: [{ x: 7, y: 19, ch: '幽' }, { x: 7, y: 19, ch: '光', role: 'beam' }] },
    sceneCells: [sceneCell('scene-cell', 'scene', 10, 20, 'S'), sceneCell('scene-cell2', 'scene', 11, 20, 'T')], selected: 'scene',
    fishes: [fishRun('normal', 'n', 'N'), { ...fishRun('observed', 'o', 'O'),
      cells: [...fishRun('observed', 'o', 'O').cells, { id: 'o2', x: 1, y: 0, ch: 'Q', color: '#fff' }] }], observedFish: 'observed',
    consumables: [
      { kind: 'seaweed', x: 9, y: 20, ch: 'V', color: '#fff' },
      { kind: 'food', x: 10, y: 20, born: 0, ch: 'F', color: '#fff' },
      { kind: 'seaweed', x: 11, y: 20, ch: 'W', color: '#fff' },
      { kind: 'food', x: 12, y: 20, born: 400000, ch: 'J', color: '#fff' },
    ],
    sickFishIds: new Set(['normal']),
    bubbles: [{ x: 10, y: 20, size: 1, ch: 'B' }],
    friendSignals: [{ fish: 'normal', ch: 'G' }],
    event: { kind: 'bottle', glyphs: [{ x: 10, y: 20, ch: 'E' }] },
    monument: { x: 10, y: 20, rows: ['M'] },
    preview: { x: 10, y: 20, cells: [{ x: 0, y: 0, ch: 'P', color: '#fff' }, { x: 1, y: 0, ch: 'R', color: '#fff' }] },
  }));
  const submitted = draws.flatMap(draw => draw.instances);
  const { width, height } = view();
  const water = submitted.slice(0, submitted.findIndex(item => item.kind === 'glyph'))
    .filter(item => item.x === 0 && item.width === width && item.alpha === 1);
  assert(water.every(item => item.height < height), 'Underwater bands should not redraw a full-screen base');
  for (let y = 0; y < height; y++) {
    assert(water.some(item => item.y <= y && y < item.y + item.height), `Background row ${y} missing before entities`);
  }
  const rectLabels = new Map([['183,247,222', 'sceneBorder'],
    ['154,238,224', 'observed'], ['132,162,179', 'expiredBorder'], ['159,236,217', 'previewFill']]);
  const order = submitted.flatMap(item => {
    if (item.kind === 'glyph') return [item.ch];
    const label = rectLabels.get(item.color.join(','));
    if (!label) return [];
    if (label === 'observed') return [item.alpha < .2 ? 'observedFill' : 'observedBorder'];
    return [label];
  });
  assert.deepEqual(order, ['岩', '鲨', '幽', 'S', ...Array(4).fill('sceneBorder'),
    'T', ...Array(4).fill('sceneBorder'), 'N', 'observedFill', 'O', ...Array(4).fill('observedBorder'),
    'observedFill', 'Q', ...Array(4).fill('observedBorder'), 'V', 'F', ...Array(4).fill('expiredBorder'),
    'W', 'J', '郁', '光', 'B', 'G', 'E', 'M', 'previewFill', 'P', 'previewFill', 'R']);
  draws.length = 0;
  renderer.draw(view({ legend: { kind: 'ship', cells: [{ x: 10, y: 20, ch: '幽' }] },
    event: { kind: 'whale', glyphs: [{ x: 10, y: 20, ch: '鲸' }] },
    sceneCells: [sceneCell('scene-cell', 'scene', 10, 20, 'S')] }));
  assert.deepEqual(draws.flatMap(draw => draw.instances).filter(item => item.kind === 'glyph').map(item => item.ch),
    ['幽', '鲸', 'S']);
  renderer.dispose();
});

test('alternating glyphs on all eight atlas pages submits a single glyph draw with all sampler units bound', () => {
  const { createRenderer, draws, uniformUnits } = webglFixture({ pageSize: 64 });
  const renderer = createRenderer();
  renderer.atlas.beginFrame();
  const chars = Array.from({ length: 32 }, (_, i) => String.fromCodePoint(0x4e00 + i));
  const pages = new Set(chars.map(ch => renderer.atlas.acquire(ch, '#fff', 15).page));
  assert.equal(pages.size, 8);
  const sceneCells = [];
  for (let row = 0; row < 4; row++) for (let col = 0; col < 8; col++) {
    sceneCells.push(sceneCell('cell' + row + ':' + col, 'scene', 6 + col, 18 + row, chars[col * 4 + row]));
  }
  renderer.draw(view({ sceneCells }));
  const batches = draws.filter(draw => draw.kind === 'glyph');
  assert.equal(batches.length, 1);
  assert.deepEqual(batches[0].instances.map(instance => instance.ch), sceneCells.map(c => c.ch));
  assert.deepEqual([...new Set(batches[0].instances.map(instance => instance.page))], [0, 1, 2, 3, 4, 5, 6, 7]);
  for (let i = 0; i < 8; i++) {
    assert.equal(uniformUnits.get('uAtlas' + i), i);
    assert(batches[0].textures.get(i));
  }
  renderer.dispose();
});

test('cached fish glyph styles remain correct when a submission releases and reuses an atlas slot', () => {
  const { createRenderer, draws } = webglFixture({ pageSize: 32, maxPages: 1 });
  const renderer = createRenderer();
  const data = { tick: 1, fishes: { f: { id: 'f', x: 10, y: 20, facing: 1 } }, chars: {} };
  ['A', 'B', 'A'].forEach((ch, x) => { data.chars[x] = { id: String(x), kind: 'fish', entity: 'f', ch, color: '#fff', x, y: 0 }; });
  const snapshot = adaptWorldToViewSnapshot(data, view());
  renderer.draw(snapshot);
  assert.deepEqual(draws.flatMap(draw => draw.instances).filter(item => item.kind === 'glyph').map(item => item.ch), ['A', 'B', 'A']);
  assert.equal(renderer.stats().atlas.flushes, 2);
  renderer.dispose();
});

test('event clipping rounds both axes at the water boundary', () => {
  const { createRenderer, draws } = webglFixture();
  const renderer = createRenderer();
  const depths = new Uint8Array(1000).fill(90);
  depths[10] = 20;
  renderer.draw(view({ terrainDepths: depths, event: { kind: 'whale', glyphs: [
    { x: 10.2, y: 19.4, ch: 'W' }, { x: 10.2, y: 19.7, ch: 'D' },
    { x: 10.6, y: 19.7, ch: 'A' }, { x: 10, y: NaN, ch: 'X' },
  ] } }));
  const painted = draws.flatMap(draw => draw.instances).filter(item => item.kind === 'glyph').map(item => item.ch);
  assert(painted.includes('W'));
  assert(painted.includes('A'));
  assert(!painted.includes('D'));
  assert(!painted.includes('X'));
  renderer.dispose();
});

test('friend signal centers across all disjoint fish runs including mirrored body extremes', () => {
  const { createRenderer, draws } = webglFixture();
  const renderer = createRenderer();
  renderer.draw(view({ fishes: [
    fishRun('friend', 'first', 'A', 10, 20, -1, -2, 1),
    fishRun('other', 'separator', 'C'),
    fishRun('friend', 'second', 'B', 10, 20, -1, 6, -4),
  ], friendSignals: [{ fish: 'friend', ch: 'G' }] }));
  const signal = draws.flatMap(draw => draw.instances).find(item => item.kind === 'glyph' && item.ch === 'G');
  assert(signal);
  assert(Math.abs(signal.centerX - 105) < 1e-4, 'incorrect signal X: ' + signal.centerX);
  assert(Math.abs(signal.centerY - 51) < 1e-4, 'incorrect signal Y: ' + signal.centerY);
  renderer.dispose();
});

test('bounded fish bodies paint and hit exactly like individually clipped cells, including partial views and seams', () => {
  const { createRenderer, draws } = webglFixture();
  const renderer = createRenderer();
  const fishes = [fishRun('seam', 'a', 'A', 0, 20, -1, -1, 0),
    fishRun('edge', 'b', 'B', 10, 20, 1, 1, 0), fishRun('center', 'c', 'C', 999, 20, 1, 0, 0)];
  const state = view({ camera: { x: 999, y: 20 }, fishes });
  renderer.setTargetValidator(allow);
  renderer.draw(state);
  const painted = draws.flatMap(draw => draw.instances).filter(instance => instance.kind === 'glyph');
  const expected = [renderer.hit(121, 101), renderer.hit(141, 101)];
  draws.length = 0;
  renderer.draw({ ...state, fishes: fishes.map(f => ({ ...f, bounds: {
    minX: f.cells[0].x, maxX: f.cells[0].x, minY: f.cells[0].y, maxY: f.cells[0].y,
  } })) });
  assert.deepEqual(draws.flatMap(draw => draw.instances).filter(instance => instance.kind === 'glyph'), painted);
  assert.deepEqual([renderer.hit(121, 101), renderer.hit(141, 101)], expected);
  renderer.dispose();
});

for (const failAt of ['program', 'shader', 'buffer', 'vao', 'attribute']) {
  test('renderer cleans partial GPU initialization on ' + failAt + ' failure', () => {
    const { createRenderer, live } = webglFixture({ failAt });
    assert.throws(createRenderer, Error);
    assert.deepEqual([...live.values()], []);
  });
}

test('invalid resize and draw inputs leave canvas and last painted frame intact; disposed renderer is inert', () => {
  const { createRenderer, canvas } = webglFixture();
  const renderer = createRenderer();
  renderer.setTargetValidator(allow);
  renderer.draw(view({ fishes: [fishRun('living', 'cell', 'A')] }), 100);
  const size = [canvas.width, canvas.height];
  // Guard against an unbounded background loop in the pre-fix implementation.
  renderer.background = () => assert.fail('invalid input reached painting');
  const invalid = [0, -1, NaN, Infinity, -Infinity];
  for (const key of ['width', 'height', 'dpr']) for (const value of invalid) {
    renderer.resize({ width: 240, height: 200, dpr: 1.5, [key]: value });
    assert.deepEqual([canvas.width, canvas.height], size);
  }
  for (const key of ['width', 'height', 'dpr', 'cell', 'scale']) for (const value of invalid) {
    renderer.draw(view({ [key]: value }), 101);
    assert.deepEqual([canvas.width, canvas.height], size);
  }
  for (const key of ['x', 'y']) for (const value of [NaN, Infinity, -Infinity]) {
    renderer.draw(view({ camera: { x: 10, y: 20, [key]: value } }), 101);
  }
  for (const bad of [{ width: 1e9 }, { scale: 1e-12 }, { worldDepth: 4097 }, { dpr: 1000 }, { width: 100000, dpr: .001, cell: 100 }]) {
    renderer.draw(view(bad), 101);
    assert.deepEqual([canvas.width, canvas.height], size);
  }
  assert.deepEqual(renderer.hit(121, 101), { kind: 'fish', id: 'living' });
  renderer.dispose();
  renderer.resize({ width: 100, height: 100, dpr: 1 });
  renderer.draw(view(), 102);
  assert.deepEqual([canvas.width, canvas.height], size);
});

test('custom monument dimensions follow its Unicode rows, not default monument dimensions', () => {
  const grid = new HitGrid();
  grid.beginFrame({ at: 1, paintedLeft: 10, paintedTop: 20, paintedSize: 10, width: 50, height: 50,
    monument: { x: 10, y: 20, rows: ['𠮷'] } });
  grid.endFrame();
  assert.deepEqual(grid.hit(0, 0, { validate: allow }), { kind: 'monument' });
  assert.equal(grid.hit(10, 0, { validate: allow }), null);
  assert.equal(grid.hit(0, 10, { validate: allow }), null);
});

test('resize and draw reject physical dimensions above the actual WebGL limit', () => {
  const { gl, canvas, createRenderer } = webglFixture();
  gl.getParameter = () => 256;
  const renderer = createRenderer();
  renderer.draw(view({ width: 100, height: 100 }), 100);
  renderer.resize({ width: 200, height: 100, dpr: 1.5 });
  assert.equal(canvas.width, 150);
  renderer.background = () => assert.fail('oversized surface reached painting');
  renderer.draw(view({ width: 200, height: 100 }), 101);
  assert.equal(canvas.width, 150);
  renderer.dispose();
});

test('hand-built food and seaweed lists paint without consumables metadata', () => {
  const { createRenderer, draws } = webglFixture();
  const renderer = createRenderer();
  renderer.draw(view({ tick: 400000, foodCells: [{ x: 10, y: 20, ch: 'F', born: 0 }],
    seaweedCells: [{ x: 11, y: 20, ch: 'W' }] }));
  const paint = draws.flatMap(draw => draw.instances);
  const food = paint.findIndex(item => item.ch === 'F'), weed = paint.findIndex(item => item.ch === 'W');
  const border = paint.findIndex(item => item.kind === 'rect' && item.color.join(',') === '132,162,179');
  assert(food >= 0 && food < border && border < weed);
  renderer.dispose();
});
