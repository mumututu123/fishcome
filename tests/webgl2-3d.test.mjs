import test from 'node:test';
import assert from 'node:assert/strict';
import { normalizeViewSnapshot, extractViewSnapshot, ViewSnapshotCache } from '../www/render/view-adapter.js';
import { GlyphAtlasRGBA } from '../www/render/glyph-atlas-rgba.js';
import { WebGL2Renderer } from '../www/render/webgl2-renderer.js';

const view = { width: 320, height: 160, dpr: 1, cell: 20, camera: { x: 10, y: 20 }, mode: '3d', reducedMotion: true, monument: null };
function fixture(failAt = Infinity, errorAt = Infinity) {
  let allocated = 0, error = 0, active = null;
  const live = new Set(), times = [], uploads = [], paints = [];
  const create = () => {
    if (++allocated === failAt) return null;
    const resource = {}; live.add(resource);
    if (allocated === errorAt) error = 1285;
    return resource;
  };
  const remove = resource => live.delete(resource);
  const ctx = { clearRect() {}, fillText(ch) { paints.push(ch); }, strokeText() {}, createLinearGradient: () => ({ addColorStop() {} }) };
  const gl = new Proxy({
    NO_ERROR: 0, createProgram: create, createShader: create, createBuffer: create, createVertexArray: create, createTexture: create,
    deleteProgram: remove, deleteShader: remove, deleteBuffer: remove, deleteVertexArray: remove, deleteTexture: remove,
    getShaderParameter: () => true, getProgramParameter: () => true,
    getParameter: () => null, getError: () => { const result = error; error = 0; return result; },
    getUniformLocation: (_, name) => name, uniform1f: (name, value) => { if (name === 'uTime') times.push(value); },
    useProgram: program => { active = program; },
    bufferData: (_, data, usage) => { if (usage === 35044) uploads.push(Array.from(data)); },
    STATIC_DRAW: 35044, isEnabled: () => false,
  }, { get: (target, key) => target[key] ?? (() => {}) });
  const createCanvas = () => ({ width: 0, height: 0, getContext: () => ctx });
  return { gl, live, times, uploads, paints, createCanvas, get allocated() { return allocated; }, setError: value => { error = value; }, canvas: { getContext: () => gl } };
}

test('3D snapshots preserve mode, motion preference, scalar inertia and terrain identity', () => {
  const data = { tick: 1, terrain: { seed: 'sea', createdAt: 2, depths: Array(1000).fill(90) },
    fishes: { f: { x: 10, y: 20, facing: 1, cx: .3, cy: .4 } },
    chars: [{ kind: 'fish', entity: 'f', id: 'a', x: 0, y: 0, ch: '鱼' }] };
  const snapshot = extractViewSnapshot(data, view, { revision: 7 });
  assert.deepEqual(structuredClone(snapshot), snapshot);
  assert.equal(snapshot.mode, '3d');
  assert.equal(snapshot.reducedMotion, true);
  assert.equal(snapshot.terrainSeed, 'sea');
  assert.equal(snapshot.terrainCreatedAt, 2);
  assert.equal(snapshot.fishes[0].cx, .3);
  assert.equal(snapshot.fishes[0].cy, .4);
  assert.equal(normalizeViewSnapshot().mode, '2d');
  assert.equal(normalizeViewSnapshot().reducedMotion, false);
});

test('atlas isolates all 3D raster styles and accepts complete graphemes', () => {
  const { gl, createCanvas, live, paints } = fixture();
  const atlas = new GlyphAtlasRGBA(gl, { createCanvas });
  atlas.beginFrame();
  const styles = ['plain', 'jellyInk', 'beadGlyph', 'extruded:monument', 'extruded:seaweed'];
  for (const ch of ['𠮷', 'e\u0301', '👩‍🚀']) {
    const entries = styles.map(style => atlas.acquire(ch, '#ab1234', 24, false, undefined, style));
    assert.equal(new Set(entries).size, styles.length);
    assert.equal(atlas.acquire(ch, '#ab1234', 24), entries[0]);
    assert(paints.includes(ch));
  }
  assert(atlas.pages.length <= 8);
  atlas.dispose(); atlas.dispose();
  assert.equal(live.size, 0);
});

test('3D scene builds deterministic terrain only when identity or depths change', async () => {
  const { WebGL2Scene3D } = await import('../www/render/webgl2-3d-scene.js');
  const { gl, live, times, uploads } = fixture();
  const scene = new WebGL2Scene3D(gl);
  const depths = Array(1000).fill(90);
  const v = normalizeViewSnapshot({ ...view, terrainDepths: depths });
  scene.drawBackdrop(v);
  assert.equal(scene.terrainBuildCount, 1);
  const original = uploads.slice();
  scene.drawBackdrop({ ...v, camera: { x: 999, y: 75 }, scale: .4, terrainDepths: [...depths] });
  assert.equal(scene.terrainBuildCount, 1);
  scene.drawWaterLight(v, 5000);
  assert(times.length && times.every(t => t === 0));
  depths[0]--;
  const changed = depths;
  scene.drawBackdrop({ ...v, terrainDepths: changed });
  assert.equal(scene.terrainBuildCount, 2);
  scene.drawBackdrop({ ...v, terrainSeed: 'new', terrainCreatedAt: 1 });
  assert.equal(scene.terrainBuildCount, 3);
  scene.dispose(); scene.dispose();
  assert.equal(live.size, 0);
  const second = fixture();
  const other = new WebGL2Scene3D(second.gl);
  other.drawBackdrop({ ...v, terrainDepths: Array(1000).fill(90) });
  assert.deepEqual(second.uploads, original);
  other.dispose();
});

test('3D initialization rejects null allocations and GL allocation errors without leaks', async () => {
  const { WebGL2Scene3D } = await import('../www/render/webgl2-3d-scene.js');
  const { WebGL2Entities3D } = await import('../www/render/webgl2-3d-entities.js');
  for (const Type of [WebGL2Scene3D, WebGL2Entities3D]) {
    const baseline = fixture();
    const instance = new Type(baseline.gl);
    const allocations = baseline.allocated;
    instance.dispose();
    assert.equal(baseline.live.size, 0);
    for (let index = 1; index <= allocations; index++) {
      for (const failure of [fixture(index), fixture(Infinity, index)]) {
      assert.throws(() => new Type(failure.gl), /WebGL/i);

        assert.equal(failure.live.size, 0);
      }
    }
  }
});

test('renderer retains 3D resources across toggles, caches multi-run topology and prunes fish motion', () => {
  const { canvas, createCanvas, live } = fixture();
  const r = new WebGL2Renderer(canvas, { atlas: { createCanvas } });
  const fishes = [
    { id: 'f', x: 10, y: 20, facing: 1, cells: [{ id: 'a', x: 0, y: 0, ch: '鱼', color: '#abcdef' }] },
    { id: 'f', x: 10, y: 20, facing: 1, cells: [{ id: 'b', x: 1, y: 0, ch: 'o', color: '#abcdef' }] },
  ];
  r.draw({ ...view, fishes }, 0);
  const scene = r.scene3d, entities = r.entities3d;
  assert.equal(scene.terrainBuildCount, 1);
  assert.deepEqual(r.hit(165, 85, { validate: () => true }), { kind: 'fish', id: 'f' });
  assert.equal(entities.fishShapes.get('f').maxX, 1);
  const count = entities.topologyBuildCount;
  r.draw({ ...view, fishes }, 5000);
  assert.equal(entities.topologyBuildCount, count);
  assert.equal(entities.fishSwim.get('f').activity, 0);
  const moved = fishes.map(f => ({ ...f, x: f.x + .5 }));
  r.draw({ ...view, reducedMotion: false, fishes }, 6000);
  r.draw({ ...view, reducedMotion: false, fishes: moved }, 6100);
  assert(entities.fishSwim.get('f').activity > 0);
  r.draw({ ...view, fishes: moved }, 6200);
  assert.equal(entities.fishSwim.get('f').activity, 0);
  r.setMode('2d'); r.draw({ ...view, mode: undefined });
  r.setMode('3d'); r.draw({ ...view, mode: undefined, fishes: [] });
  assert.equal(r.scene3d, scene);
  assert.equal(r.entities3d, entities);
  assert.equal(entities.fishSwim.size, 0);
  assert.equal(entities.fishPhases.size, 0);
  r.dispose(); r.dispose();
  assert.equal(live.size, 0);
});

test('topology revisions invalidate reused arrays and motion survives offscreen before pruning', () => {
  const { canvas, createCanvas } = fixture();
  const r = new WebGL2Renderer(canvas, { atlas: { createCanvas } });
  try {
    const fishes = [{ id: 'far', x: 300, y: 20, facing: 1,
      cells: [{ id: 'a', x: 0, y: 0, ch: '鱼', color: '#ffffff' }] }];
    r.draw({ ...view, reducedMotion: false, fishes, revision: 1 }, 0);
    assert(r.entities3d.fishSwim.has('far'));
    fishes[0].x += .5;
    fishes[0].cells.push({ id: 'b', x: 1, y: 0, ch: 'o', color: '#ffff00' });
    r.draw({ ...view, reducedMotion: false, fishes, revision: 2 }, 100);
    assert.equal(r.entities3d.topologyBuildCount, 2);
    assert.equal(r.entities3d.fishLinks.get('far').length, 1);
    assert(r.entities3d.fishSwim.get('far').activity > 0);
  } finally { r.dispose(); }
});
test('cached interpolation shares static GPU topology even when revision is producer-only', () => {
  const { canvas, createCanvas } = fixture();
  const r = new WebGL2Renderer(canvas, { atlas: { createCanvas } });
  const cache = new ViewSnapshotCache();
  const data = { tick: 1, fishes: { f: { x: 10, y: 20, facing: 1 } },
    chars: [{ kind: 'fish', entity: 'f', id: 'a', x: 0, y: 0, ch: '鱼' }] };
  try {
    for (const swimProgress of [.2, .4, .7]) {
      r.draw(cache.extract(data, view, { revision: 1, swims: new Map([['f', 5]]), swimProgress }));
    }
    assert.equal(r.entities3d.topologyBuildCount, 1);
    data.chars.push({ kind: 'fish', entity: 'f', id: 'b', x: 1, y: 0, ch: 'o' });
    r.draw(cache.extract(data, view, { revision: 2 }));
    assert.equal(r.entities3d.topologyBuildCount, 2);
    assert.equal(r.entities3d.fishLinks.get('f').length, 1);
  } finally { r.dispose(); }
});
test('failed cold terrain uploads roll back only new resources and leave retryable scene state', async () => {
  const { WebGL2Scene3D } = await import('../www/render/webgl2-3d-scene.js');
  const f = fixture(), scene = new WebGL2Scene3D(f.gl), baseline = f.live.size;
  const bufferData = f.gl.bufferData;
  try {
    f.gl.bufferData = (...args) => { bufferData(...args); f.setError(1285); };
    assert.throws(() => scene.drawBackdrop(normalizeViewSnapshot(view)), /WebGL static buffer upload/);
    assert.equal(scene.terrainBuildCount, 0);
    assert.equal(f.live.size, baseline);
    f.gl.bufferData = bufferData;
    scene.drawBackdrop(normalizeViewSnapshot(view));
    assert.equal(scene.terrainBuildCount, 1);
  } finally { scene.dispose(); scene.dispose(); }
  assert.equal(f.live.size, 0);
});
test('atlas overflow in 3D invalidates inkCache so later preview glyphs never sample stale slots', () => {
  const f = fixture();
  const r = new WebGL2Renderer(f.canvas, { atlas: { createCanvas: f.createCanvas } });
  try {
    const fishes = Array.from({ length: 5006 }, (_, i) => ({
      id: String(i), x: i === 0 ? 11 : 300 + (i % 200), y: 20 + Math.floor(i / 200), facing: 1,
      cells: ['B', 'C'].map((ch, j) => ({ id: `${i}-${j}`, x: j, y: 0, ch, color: '#' + (0x123456 + i).toString(16) })),
    }));
    r.draw({
      width: 1920, height: 1080, cell: 20, dpr: 2, camera: { x: 10, y: 20 }, mode: '3d', reducedMotion: true, monument: null,
      sceneCells: [{ id: 's', entity: 's', ch: 'A', color: '#ffffff', x: 10, y: 20 }],
      fishes,
      preview: { kind: 'beadPreview', x: 12, y: 20, ch: 'A', color: '#ffffff' },
    }, 0);
    assert.ok(r.atlas.stats().flushes >= 1, 'Expected 8-page atlas overflow flush');
    const cached = [...r.entities3d.inkCache.values()].find(e => e.key.startsWith('A\0'));
    assert.ok(cached, 'Expected preview glyph A to be re-cached after flush');
    const page = r.atlas.pages[cached.page];
    const col = Math.floor(cached.u0 * r.atlas.pageSize / cached.slotSize);
    const row = Math.floor(cached.v0 * r.atlas.pageSize / cached.slotSize);
    const actual = page.slots[row * page.columns + col];
    assert.equal(actual, cached, `Stale UV sampled slot ${actual?.key} instead of ${cached.key}`);
  } finally { r.dispose(); }
});