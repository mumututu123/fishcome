import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { World } from '../www/engine.js';
import { Scene3D } from '../www/scene-3d.js';
import { SeaRenderHost } from '../www/render/index.js';

function fixture(t, { webgl = true } = {}) {
  const canvases = [], siblings = [], resources = new Set();
  const allocate = () => { const resource = {}; resources.add(resource); return resource; };
  const free = resource => resources.delete(resource);
  const gl = new Proxy({ NO_ERROR: 0, getError: () => 0, getParameter: () => null,
    getShaderParameter: () => webgl !== 'initerror', getProgramParameter: () => true,
    createProgram: allocate, createShader: allocate, createBuffer: allocate, createVertexArray: allocate, createTexture: allocate,
    deleteProgram: free, deleteShader: free, deleteBuffer: free, deleteVertexArray: free, deleteTexture: free,
  }, { get: (target, key) => target[key] ?? (() => {}) });
  const ctx = new Proxy({ createImageData: (w, h) => ({ data: new Uint8ClampedArray(w * h * 4) }),
    createLinearGradient: () => ({ addColorStop() {} }), createRadialGradient: () => ({ addColorStop() {} })
  }, { get: (target, key) => target[key] ?? (() => {}) });
  class Canvas extends EventTarget {
    style = {}; contexts = new Set(); attributes = {};
    constructor() { super(); canvases.push(this); }
    getContext(kind) {
      this.contexts.add(kind);
      assert.equal(this.contexts.size, 1, 'a canvas must not mix context types');
      return kind === '2d' ? ctx : webgl ? gl : null;
    }
    setAttribute(key, value) { this.attributes[key] = value; }
    before(canvas) { siblings.splice(siblings.indexOf(this), 0, canvas); }
    remove() { const index = siblings.indexOf(this); if (index >= 0) siblings.splice(index, 1); }
    toDataURL() { return `data:image/webp;${this.width}x${this.height}`; }
    toBlob(callback) { callback(new Blob([this.toDataURL()])); }
  }
  const motion = new EventTarget(); motion.matches = false;
  const win = new EventTarget();
  const globals = { Path2D: class { moveTo() {} lineTo() {} closePath() {} }, window: win, document: { createElement: () => new Canvas() }, innerWidth: 640, innerHeight: 480,
    devicePixelRatio: 1, location: { search: '' }, matchMedia: () => motion,
    FileReader: class { async readAsDataURL(blob) { this.result = await blob.text(); this.onload(); } } };
  const old = Object.fromEntries(Object.keys(globals).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
  for (const [key, value] of Object.entries(globals)) Object.defineProperty(globalThis, key, { value, configurable: true, writable: true });
  t.after(() => { for (const [key, desc] of Object.entries(old)) if (desc) Object.defineProperty(globalThis, key, desc); else delete globalThis[key]; });
  const input = new Canvas(); input.id = 'sea'; siblings.push(input);
  const world = new World(Date.now(), 'host-test', { populate: false, ambient: false });
  world.data.fishes.f = { id: 'f', x: 380, y: 23, facing: 1 };
  world.data.chars.c = { id: 'c', kind: 'fish', entity: 'f', x: 0, y: 0, ch: 'o', color: '#abcdff' };
  return { input, siblings, canvases, resources, world };
}

test('WebGL owns an independent presentation canvas; both modes draw and live hit validation ignores deleted cells', async t => {
  const { input, siblings, world, resources } = fixture(t);
  const host = new SeaRenderHost(input); t.after(() => host.dispose());
  assert.equal(host.backend, 'webgl2'); assert.equal(host.mode, '2d');
  const surface = siblings[0];
  assert.deepEqual(siblings, [surface, input]); assert.notEqual(surface, input);
  assert.equal(surface.style.pointerEvents, 'none'); assert.equal(surface.attributes['aria-hidden'], 'true');
  assert.equal(input.style.opacity, '0'); assert.deepEqual([...input.contexts], []);
  host.draw(world, 100); assert.equal(host.lastFrame.backend, 'webgl2');
  assert.equal(host.hit(325, 245)?.id, 'f');
  await host.setMode('3d'); host.draw(world, 200);
  assert.equal(host.scene3d, true); assert.equal(host.lastFrame.mode, '3d');
  assert.equal(host.hit(325, 245)?.id, 'f');
  delete world.data.chars.c;
  assert.equal(host.hit(325, 245), null);
  await host.setMode('2d'); host.draw(world, 300);
  assert.equal(host.mode, '2d'); assert.deepEqual([...surface.contexts], ['webgl2']); assert.deepEqual([...input.contexts], []);
  host.dispose(); host.dispose(); assert.deepEqual(siblings, [input]); assert.equal(resources.size, 0);
  const lateLoss = new Event('webglcontextlost', { cancelable: true }); surface.dispatchEvent(lateLoss);
  assert.equal(lateLoss.defaultPrevented, false, 'disposal removes the context-loss listener');
});

for (const reason of ['unavailable', 'initerror', 'forced', 'query', 'contextlost', 'draw error']) {
  test(`${reason} activates CPU on the original input canvas and preserves view and mode`, async t => {
    const { input, siblings, world, resources } = fixture(t, { webgl: reason === 'initerror' ? 'initerror' : reason !== 'unavailable' });
    if (reason === 'query') location.search = '?renderer=cpu';
    const host = new SeaRenderHost(input, { forceCpu: reason === 'forced' }); t.after(() => host.dispose());
    host.camera = { x: 380, y: 23 }; host.zoom(1.5); host.selected = 'scene'; host.frameRate = 30;
    await host.setMode('3d');
    if (reason === 'contextlost' || reason === 'draw error') {
      host.draw(world, 100);
      if (reason === 'contextlost') {
        const event = new Event('webglcontextlost', { cancelable: true }); siblings[0].dispatchEvent(event); assert(event.defaultPrevented);
      } else { host.webgl.draw = () => { throw Error('draw failure'); }; host.draw(world, 200); }
      await host.setMode('3d');
    }
    assert.equal(host.backend, 'cpu'); assert.equal(host.mode, '3d'); assert(host.scene3d instanceof Scene3D);
    assert.deepEqual(siblings, [input]); assert.equal(input.style.opacity, ''); assert.deepEqual([...input.contexts], ['2d']);
    assert.equal(resources.size, 0); assert.equal(host.scale, 1.5); assert.equal(host.selected, 'scene'); assert.equal(host.frameRate, 30);
    host.draw(world, 300); assert.equal(host.lastFrame.mode, '3d'); assert.equal(host.hit(325, 245)?.id, 'f');
    await host.setMode('2d'); host.draw(world, 400); assert.equal(host.lastFrame.backend, 'cpu'); assert.equal(host.lastFrame.mode, '2d');
    assert.equal(host.hit(325, 245)?.id, 'f'); host.dispose(); host.dispose();
  });
}

test('a rejected WebGL frame does not report a new presentation', t => {
  const { input, world } = fixture(t);
  const host = new SeaRenderHost(input);
  try {
    host.draw(world, 100);
    const presented = host.lastFrame;
    host.width = 0;
    host.draw(world, 200);
    assert.equal(host.lastFrame, presented);
  } finally { host.dispose(); }
});

test('same-tick edits and merges refresh the snapshot and swims survive CPU fallback', async t => {
  const { input, world } = fixture(t);
  const host = new SeaRenderHost(input); host.frameRate = 30;
  try {
    host.draw(world, 100);
    const revision = host.revision;
    world.data.fishes.f.x++;
    const buckets = []; buckets[5] = ['f'];
    host.worldChanged(world, { values: { tick: world.data.tick }, swims: buckets }, 'step', 100);
    assert(host.revision > revision);
    host.draw(world, 350);
    assert.equal(host.fishPose(world, 'f', 350).x, 380.5);
    assert.equal(host.lastFrame.firstFishScreen.atFishPosition, false);
    const point = host.screen(380.5, 23);
    assert.equal(host.hit(point.x + 5, point.y + 5)?.id, 'f');
    host.fallbackToCpu('test'); host.draw(world, 350);
    assert.equal(host.lastFrame.firstFishScreen.x, point.x);
    await host.setMode('2d');
    assert.equal(host.hit(point.x + 5, point.y + 5)?.id, 'f');
  } finally { host.dispose(); }
});

test('merge and same-tick edits invalidate WebGL snapshots even before the next simulation tick', t => {
  const { input, world } = fixture(t);
  const host = new SeaRenderHost(input);
  try {
    host.draw(world, 100);
    const point = host.screen(380, 23);
    assert.equal(host.hit(point.x + 5, point.y + 5)?.id, 'f');
    world.data.fishes.f.x += 2;
    const revision = host.revision;
    host.applyMerge(world, host.currentIndex(world), { chars: new Set() });
    assert(host.revision > revision);
    host.draw(world, 200);
    assert.equal(host.hit(point.x + 5, point.y + 5), null);
    assert.equal(host.hit(point.x + 41, point.y + 5)?.id, 'f');
    world.data = { ...world.data, fishes: {} };
    assert.equal(host.hit(point.x + 41, point.y + 5), null);
  } finally { host.dispose(); }
});

test('panoramic snapshots use dedicated CPU 2D canvases in both backends', async t => {
  const { input, canvases, world } = fixture(t);
  const host = new SeaRenderHost(input); t.after(() => host.dispose());
  await host.setMode('3d');
  assert.equal(host.snapshot(world), 'data:image/webp;6000x606');
  assert.equal(await host.snapshotAsync(world), 'data:image/webp;6000x606');
  assert.deepEqual([...input.contexts], []);
  host.fallbackToCpu('test'); await host.setMode('3d');
  assert.equal(await host.snapshotAsync(world), 'data:image/webp;6000x606');
  assert.equal(canvases.filter(c => c.width === 6000 && c.height === 606 && c.contexts.has('2d')).length, 3);
  host.dispose();
});

test('render entry points never import the simulation engine directly', () => {
  for (const file of ['renderer.js', 'scene-3d.js', 'render/index.js']) {
    assert.doesNotMatch(readFileSync(new URL(`../www/${file}`, import.meta.url), 'utf8'), /(?:from\s*|import\s*\(?\s*)['"][^'"]*engine\.js['"]/);
  }
});

test('native pose maps refresh cached WebGL poses and survive CPU fallback without a topology reset', t => {
  const { input, world } = fixture(t);
  const host = new SeaRenderHost(input);
  try {
    host.frameRate = 30;
    host.draw(world, 100);
    const before = host.revision;
    const fish = world.data.fishes.f;
    fish.x += 3;
    fish.facing = -1;
    world.data.tick += 500;
    host.presentSwims(world, new Map([['f', 5]]), 100, new Set(['f']));
    host.draw(world, 350);
    assert.equal(host.revision, before, 'pose-only feed does not invalidate topology');
    assert.equal(host.fishPose(world, 'f', 350).x, 382.5);
    const old = host.screen(380, 23), next = host.screen(382.5, 23);
    assert.equal(host.hit(old.x + 5, old.y + 5), null);
    assert.equal(host.hit(next.x + 5, next.y + 5)?.id, 'f');
    host.fallbackToCpu('test'); host.draw(world, 350);
    assert.equal(host.hit(next.x + 5, next.y + 5)?.id, 'f');
  } finally { host.dispose(); }
});
