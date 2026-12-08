import test from 'node:test';
import assert from 'node:assert/strict';
import { ViewportCells } from '../www/viewport.js';
import { FishSprites, fishRuns } from '../www/fish-sprites.js';
import { makeFishWorld } from './capacity-fish.mjs';
import { simulationApplied, subscribeSimulationChanges, worldEdited } from '../www/simulation-changes.js';
import { expandSimulationPatch } from '../www/simulation-delta.js';
import { applyResult } from '../www/simulation-client.js';

test('相同鱼形可共用图像，穿插在其他鱼之后的字符保留叠放顺序', t => {
  const glyph = (entity, x, ch) => ({ entity, kind: 'fish', x, y: 0, ch, color: '#89abcd' });
  const a = glyph('甲', 0, '鱼'), b = glyph('甲', 1, '口');
  const c = glyph('乙', 3, '鱼'), d = glyph('乙', 4, '口'), e = glyph('甲', 2, '尾');
  const runs = fishRuns([a, { kind: 'scene' }, b, c, d, e]);
  assert.deepEqual(runs.map(run => run.cells), [[a, b], [c, d], [e]]);
  const paints = [], renderer = { frameTime: 1, glyph(ctx, ch, color, x, y) { paints.push([ch, x, y]); } };
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'document');
  Object.defineProperty(globalThis, 'document', { configurable: true, value: { createElement() { return { getContext() { return {}; } }; } } });
  t.after(() => { if (previous) Object.defineProperty(globalThis, 'document', previous); else delete globalThis.document; });
  const sprites = new FishSprites();
  const right = sprites.get(renderer, runs[0], 18, 1);
  assert.equal(sprites.get(renderer, runs[1], 18, 1), right);
  const left = sprites.get(renderer, runs[1], 18, -1);
  assert.notEqual(left, right);
  assert.deepEqual(paints, [['鱼', 6, 6], ['口', 24, 6], ['鱼', 24, 6], ['口', 6, 6]]);

  const lookup = t.mock.method(sprites.images, 'get');
  renderer.frameTime++;
  assert.equal(sprites.get(renderer, runs[1], 18, 1), right);
  assert.equal(sprites.get(renderer, runs[1], 18, -1), left);
  assert.equal(lookup.mock.callCount(), 0, '转向时直接读取同一鱼身已使用过的两面位图');
});

test('高分屏鱼眼和相邻鱼元在设备像素上合成，再按同一相位贴回画布', t => {
  const transforms = [], paints = [];
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'document');
  Object.defineProperty(globalThis, 'document', { configurable: true, value: {
    createElement() { return { getContext() { return { setTransform: (...args) => transforms.push(args) }; } }; }
  } });
  t.after(() => { if (previous) Object.defineProperty(globalThis, 'document', previous); else delete globalThis.document; });
  const renderer = { dpr: 1.5, frameTime: 1, glyph(ctx, ch, color, x, y, size, alpha, glow) { paints.push([ch, x, y, glow]); } };
  const run = { cells: [{ x: 0, y: 0, ch: 'o' }, { x: 1, y: 0, ch: '鱼' }] };
  const sprites = new FishSprites();
  const stamp = sprites.get(renderer, run, 18, 1, 49, 51);
  assert.deepEqual(transforms, [[1.5, 0, 0, 1.5, .5, .5]]);
  assert.deepEqual(paints, [['o', 6, 6, true], ['鱼', 24, 6, false]]);
  assert.deepEqual([stamp.image.width, stamp.image.height], [73, 46]);
  assert.equal((49 + stamp.left) * 1.5, 64);
  assert.equal((51 + stamp.top) * 1.5, 67);
  assert.equal(sprites.get(renderer, run, 18, 1, 51, 53), stamp);
  assert.equal(sprites.get(renderer, run, 18, 1, 51 + 2e-9, 53 - 2e-9), stamp);
  assert.equal(sprites.get(renderer, run, 18, 1, -1, -1), stamp);
  assert.equal((-1 + stamp.left) * 1.5, -11);
  assert.notEqual(sprites.get(renderer, run, 18, 1, 50, 52), stamp);
  assert.equal(sprites.get(renderer, run, 18, 1, 49.2, 51), undefined);
  const oddWindow = sprites.get(renderer, run, 18, 1, 49.5, 50.5);
  assert(oddWindow, '高分屏的奇数窗口尺寸也可复用鱼身位图');
  assert.deepEqual(transforms.at(-1), [1.5, 0, 0, 1.5, .25, .75]);
  assert.deepEqual([(49.5 + oddWindow.left) * 1.5, (50.5 + oddWindow.top) * 1.5], [65, 66]);
  assert.equal(sprites.get(renderer, run, 18, 1, -.5, -1.5), oddWindow);
});

test('缩放跨过整像素时，发光字使用当前尺寸的位图', async t => {
  const { Renderer } = await import('../www/renderer.js');
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'document');
  Object.defineProperty(globalThis, 'document', { configurable: true, value: {
    createElement() { return { getContext() { return { fillText() {} }; } }; }
  } });
  t.after(() => { if (previous) Object.defineProperty(globalThis, 'document', previous); else delete globalThis.document; });
  const widths = [], renderer = Object.create(Renderer.prototype);
  const ctx = { drawImage: image => widths.push(image.width) };
  for (const size of [18.004, 18, 18.004]) renderer.glyph(ctx, 'o', '#abcdef', 0, 0, size, 1, true);
  assert.deepEqual(widths, [31, 30, 31]);
});

test('重复绘制同字号的鱼元直接复用字形，位图淘汰后按原样重建', async t => {
  const { Renderer } = await import('../www/renderer.js');
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'document');
  Object.defineProperty(globalThis, 'document', { configurable: true, value: {
    createElement() { return { getContext() { return { fillText() {} }; }, close() { this.closed = true; } }; }
  } });
  t.after(() => { if (previous) Object.defineProperty(globalThis, 'document', previous); else delete globalThis.document; });
  const renderer = Object.create(Renderer.prototype), images = [], alphaWrites = [];
  let alpha = 1;
  const ctx = {
    get globalAlpha() { return alpha; },
    set globalAlpha(value) { alpha = value; alphaWrites.push(value); },
    drawImage(image) { assert(!image.closed); images.push(image); }
  };
  const format = t.mock.method(Number.prototype, 'toFixed', Number.prototype.toFixed);
  function draw(x) {
    renderer.glyph(ctx, '鱼', '#abcdef', x, 0, 18);
    renderer.glyph(ctx, '鱼', '#abcdef', x, 0, 18, .75, true);
    renderer.glyph(ctx, '鱼', '#aabbcc', x, 0, 18);
  }
  draw(0);
  assert.deepEqual(alphaWrites, [.75, 1], '已有全不透明画布时，实色鱼元无需改写透明度');
  const initialFormats = format.mock.callCount();
  for (let x = 1; x < 4; x++) draw(x);
  assert.equal(format.mock.callCount(), initialFormats, '同字号颜色和发光不变时无需再格式化字形键');
  assert.deepEqual(images.slice(3, 6), images.slice(0, 3));
  assert.deepEqual(images.slice(0, 3).map(image => image.width), [20, 30, 20]);
  assert.notEqual(images[0], images[2]);
  const first = images[0];
  for (let i = 0; i < 4096; i++) renderer.glyph(ctx, '鱼', '#' + i.toString(16).padStart(6, '0'), 0, 0, 18);
  assert.equal(first.closed, true);
  renderer.glyph(ctx, '鱼', '#abcdef', 0, 0, 18);
  assert.notEqual(images.at(-1), first);
  assert.equal(images.at(-1).width, first.width);

  const legacyColor = ['#112233'];
  renderer.glyph(ctx, '鱼', legacyColor, 0, 0, 18);
  const legacyImage = images.at(-1);
  legacyColor[0] = '#445566';
  renderer.glyph(ctx, '鱼', legacyColor, 0, 0, 18);
  assert.notEqual(images.at(-1), legacyImage, '旧档的颜色值变化后使用新的位图');
  alpha = .5;
  renderer.glyph(ctx, '鱼', '#abcdef', 0, 0, 18);
  assert.deepEqual(alphaWrites.slice(-2), [1, 1], '画布仍是半透明时，实色鱼元先恢复不透明');
});

test('浏览器的近似一倍像素比仍以一倍绘制，真实的非整数缩放保持原样', async () => {
  const { Renderer } = await import('../www/renderer.js');
  const transforms = [], canvas = { getContext: () => ({ setTransform: (...args) => transforms.push(args) }) };
  const dimensions = { width: 1280, height: 800, dpr: 1.0000000298023224 };
  const renderer = new Renderer(canvas, dimensions);
  assert.equal(renderer.dpr, 1);
  assert.deepEqual([canvas.width, canvas.height], [1280, 800]);
  assert.deepEqual(transforms[0], [1, 0, 0, 1, 0, 0]);
  renderer.resize({ ...dimensions, dpr: 1.25 });
  assert.equal(renderer.dpr, 1.25);
  assert.deepEqual([canvas.width, canvas.height], [1600, 1000]);
  assert.deepEqual(transforms[1], [1.25, 0, 0, 1.25, 0, 0]);
});

test('高分屏上整设备像素的鱼元批量绘制，坐标和点选保持一致', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const now = Date.UTC(2026, 11, 7, 7, 17, 22);
  const world = new World(now, 'test', { populate: false, ambient: false });
  world.data.fishes.f = { id: 'f', x: 10, y: 10, facing: 1 };
  world.data.chars.a = { id: 'a', kind: 'fish', entity: 'f', x: 0, y: 0, ch: 'o' };
  world.data.chars.b = { id: 'b', kind: 'fish', entity: 'f', x: 1, y: 0, ch: '鱼' };
  const stamps = [], glyphs = [], image = { width: 72, height: 45 };
  const renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 100, height: 100, scale: 1, cell: 18, dpr: 1.5, camera: { x: 10, y: 10 },
    ctx: { drawImage: (...args) => stamps.push(args) },
    fishSprites: { get: () => ({ image, left: -6, top: -6 }) },
    glyph(_ctx, char, color, x, y) { if (char === 'o' || char === '鱼') glyphs.push([x, y]); },
    background() {}, weather() {}, eventHit() { return null; }
  });
  renderer.draw(world, 100);
  assert.deepEqual(stamps, [[image, 44, 44, 48, 30]]);
  assert.deepEqual(glyphs, []);
  assert.deepEqual([...renderer.paintedCoordinates], [50, 50, 68, 50]);
  assert.deepEqual(renderer.hit(69, 51), { kind: 'fish', id: 'f' });

  renderer.dpr = 1.25;
  renderer.draw(world, 101);
  assert.equal(stamps.length, 1);
  assert.deepEqual(glyphs, [[50, 50], [68, 50]]);
});

test('鱼身保持原叠放顺序，只有改变的连续鱼元需要重组', () => {
  const cell = (id, entity) => ({ id, entity, kind: 'fish' });
  const a = cell('a', '甲'), b = cell('b', '甲'), c = cell('c', '乙'), d = cell('d', '乙'), e = cell('e', '甲');
  const previous = fishRuns([a, b, c, d, e]);
  assert.equal(fishRuns([a, { kind: 'scene' }, b, c, d, e], previous), previous);

  const moved = fishRuns([a, c, d, e, b], previous);
  assert.deepEqual(moved.map(run => run.cells), [[a], [c, d], [e, b]]);
  assert.equal(moved[1], previous[1]);
  const shifted = fishRuns([c, d, e], previous);
  assert.equal(shifted[0], previous[1]);
  assert.equal(shifted[1], previous[2]);
  const changed = { ...b, ch: '尾' };
  const edited = fishRuns([a, changed, c, d, e], previous);
  assert.notEqual(edited[0], previous[0]);
  assert.equal(edited[0].cells[1], changed);
  assert.deepEqual(previous.map(run => run.cells), [[a, b], [c, d], [e]]);
});

test('观察一条鱼时其各段在普通鱼之后绘制且保持鱼元次序', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const world = new World(Date.now(), 'test', { populate: false, ambient: false });
  world.data.fishes.a = { id: 'a', x: 20, y: 10, facing: 1 };
  world.data.fishes.b = { id: 'b', x: 22, y: 10, facing: 1 };
  const part = (id, entity, x) => ({ id, kind: 'fish', entity, ch: id, x, y: 0 });
  world.data.chars.first = part('甲', 'a', 0);
  world.data.chars.second = part('乙', 'b', 0);
  world.data.chars.third = part('丙', 'a', 1);
  const order = [], renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 180, height: 100, scale: 1, cell: 18, dpr: 1, camera: { x: 20, y: 10 },
    ctx: { fillRect() {}, strokeRect() {} }, background() {}, weather() {},
    glyph(_ctx, ch, _color, _x, _y, _size, _alpha, _glow, kind) { if (kind === 'fish') order.push(ch); }
  });
  renderer.draw(world, 100);
  assert.deepEqual(order.splice(0), ['甲', '乙', '丙']);
  renderer.observedFish = 'a';
  renderer.draw(world, 101);
  assert.deepEqual(order, ['乙', '甲', '丙']);
});

test('页面写入完整运动记录，视窗只处理改变占格的鱼，旧帧仍可读取', () => {
  const fishes = { a: { id: 'a', x: 5, y: 5, facing: 1 }, b: { id: 'b', x: 10, y: 5, facing: 1 } };
  const data = { fishes, scenes: {}, chars: {} };
  for (const id of Object.keys(fishes)) data.chars[id] = { id, kind: 'fish', entity: id, x: 0, y: 0 };
  const viewport = new ViewportCells(data), known = ['a', 'b'];
  function commit(tick, x) {
    const patch = expandSimulationPatch(data, { values: { tick }, tables: { fishes: {
      set: [0, 1], remove: [], motion: Float64Array.of(5, 5, 1, .5, 0, x, 5, 1, 0, .5)
    } } }, known, true);
    const frame = patch.tables.fishes.frame;
    frame.commit(fishes);
    viewport.update(patch.tables);
    assert.equal(frame.pairs, undefined);
    assert.equal(fishes.a.x, 5);
    assert.equal(fishes.b.x, x);
    return patch.tables.fishes;
  }
  const first = commit(500, 33);
  const observed = fishes.b;
  commit(1000, 65);
  observed.nick = '旧改动';
  assert.equal(observed.x, 33);
  assert.equal(structuredClone(fishes).b.x, 65);
  assert.equal(fishes.b.nick, undefined);
  assert.deepEqual(first.set.map(([id, f]) => [id, f.x, f.posAt]), [['a', 5, 500], ['b', 33, 500]]);
  assert.deepEqual(viewport.query(64, 66, 4, 6).map(cell => cell.id), ['b']);
  assert.equal(fishes.a.posAt, 1000);
});

test('合流换名册时的首帧继续直接筛选和绘制有效鱼位列', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const world = new World(0, 'test', { populate: false, ambient: false });
  world.data.fishes.f = { id: 'f', x: 40, y: 10, facing: 1 };
  const glyph = { id: 'a', kind: 'fish', entity: 'f', x: 1, y: 0, ch: '鱼' };
  world.data.chars.a = glyph;
  const patch = applyResult(world, { foodRevision: 0, patch: { values: { tick: 500 }, tables: {
    fishes: { set: [0], remove: [], motion: Float64Array.of(0, 10, -1, 0, 0) }
  } } }, ['f']);
  const { frame } = patch.tables.fishes;
  worldEdited(world, 'replica');

  const marks = [], renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 180, height: 100, scale: 1, cell: 18, dpr: 1, camera: { x: 0, y: 10 }, frameRate: null,
    ctx: { fillRect() {}, strokeRect() {} }, background() {}, weather() {},
    glyph(_ctx, ch, _color, x, y, _size, _alpha, _glow, kind) { if (kind === 'fish') marks.push([ch, x, y]); }
  });
  const index = renderer.cellIndex(world);
  index.advance(Infinity);
  assert.deepEqual(index.query(995, 1002, 8, 12, true), [glyph]);
  assert.equal(frame.records, undefined, '换名册期间的视窗筛选只读有效的鱼位列');
  renderer.draw(world, 500);
  assert.deepEqual(marks, [['鱼', 72, 50]]);
  assert.equal(frame.records, undefined, '首帧绘制未展开与像素无关的字段');

  Object.defineProperty(world.data.fishes, 'f', { value: { id: 'f', x: 1, y: 10, facing: 1 } });
  renderer.viewport.update({ fishes: { set: [['f', world.data.fishes.f]] } });
  marks.length = 0;
  renderer.draw(world, 501);
  assert.deepEqual(marks, [['鱼', 126, 50]], '同编号改位后只使用当前记录');
});

test('连续完整鱼位共用未变的字段，已读旧帧的编辑留在对应的记录里', () => {
  const fishes = { a: { id: 'a', x: 5, nick: '甲' }, b: { id: 'b', x: 10, nick: '乙' } };
  const data = { fishes }, known = ['a', 'b'];
  function commit(tick, x) {
    const { tables } = expandSimulationPatch(data, { values: { tick }, tables: { fishes: {
      set: [0, 1], remove: [], motion: Float64Array.of(x, 5, 1, 0, 0, 10, 5, -1, 0, 0)
    } } }, known, true);
    const { frame } = tables.fishes;
    frame.commit(fishes);
    return frame;
  }
  const first = commit(500, 6), second = commit(1000, 7);
  assert.equal(second.bases, first.bases);
  const edited = fishes.a;
  edited.nick = '新名字';
  const third = commit(1500, 8);
  assert.notEqual(third.bases, second.bases);
  assert.deepEqual([fishes.a.x, fishes.a.nick, edited.x, first.recordAt(0).nick], [8, '新名字', 7, '甲']);

  fishes.b = { id: 'b', x: 10, nick: '另一条鱼' };
  const fourth = commit(2000, 9);
  assert.notEqual(fourth.bases, third.bases);
  assert.equal(fishes.b.nick, '另一条鱼');
});

test('归档或合流移除再写入同编号时，下一步沿用新鱼和新行程', () => {
  const data = { fishes: { a: { x: 0, nick: '旧鱼' } }, travel: { a: { since: 50, days: { yesterday: 1 } } } };
  const world = { data }, known = ['a'];
  function move(tick, day, distance) {
    const { tables } = expandSimulationPatch(data, { values: { tick }, tables: {
      fishes: { set: [0], remove: [], motion: Float64Array.of(2, 3, 1, 0, 0) },
      travel: { set: [0], remove: [], day, distances: Float64Array.of(distance) }
    } }, known, true);
    tables.fishes.frame.commit(data.fishes);
    tables.travel.frame.commit(data.travel);
  }
  move(500, 'today', 3);
  const oldTravel = data.travel.a;
  move(1000, 'tomorrow', 1);
  oldTravel.days.yesterday = 8;
  assert.deepEqual(data.travel.a.days, { yesterday: 1, today: 3, tomorrow: 1 });

  delete data.travel.a;
  simulationApplied(world, { tables: { travel: { set: [], remove: ['a'] } } });
  data.travel.a = { since: 1000, days: { tomorrow: 2 } };
  move(1500, 'tomorrow', 4);
  assert.deepEqual(data.travel.a, { since: 1000, days: { tomorrow: 4 } });

  worldEdited(world, 'replica');
  delete data.fishes.a;
  data.fishes.a = { x: 12, nick: '新鱼' };
  move(2000, 'tomorrow', 6);
  assert.equal(data.fishes.a.nick, '新鱼');
});

test('跟随端连续合流时，五千条鱼的海域保留已绘制的鱼和点击位置', async () => {
  const { World, CONFIG } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const now = Date.UTC(2025, 5, 15, 12, 17);
  const body = Array.from({ length: 9 }, (_, i) => ({ x: i % 3, y: Math.floor(i / 3), ch: '鱼', color: '#8be7df' }));
  const world = makeFishWorld(World, 5000, CONFIG.width, { now, body, spacingX: 4, spacingY: 3, rows: 22 });
  const id = Object.keys(world.data.fishes)[4900], fish = world.data.fishes[id];
  const renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 200, height: 100, scale: 1, cell: 12, camera: { x: fish.x, y: fish.y }, ctx: {},
    glyph() {}, background() {}, weather() {}, eventHit() { return null; }
  });
  const index = renderer.cellIndex(world);
  index.advance(Infinity);
  renderer.draw(world);
  const stop = subscribeSimulationChanges((target, patch) => renderer.worldChanged(target, patch));
  try {
    for (let i = 1; i <= 4; i++) {
      const tick = now + i * 1000, x = fish.x + i % 2;
      world.merge({ protocol: 1, roots: world.data.roots, tick, chars: {}, scenes: {}, ops: {},
        fishes: { [id]: { ...fish, x, posAt: tick } } });
      renderer.draw(world);
      const pixel = renderer.screen(x, fish.y);
      assert.deepEqual(renderer.hit(pixel.x + 1, pixel.y + 1), { kind: 'fish', id });
      assert.equal(renderer.viewport, index);
      assert.equal(renderer.viewport.remaining, null);
    }
  } finally { stop(); }
});

test('鱼在同一分区游动或只有计时改变时，画面复用已经选出的鱼身', () => {
  const fish = { id: 'f', x: 30, y: 3, facing: 1 }, cell = { id: 'c', kind: 'fish', entity: 'f', x: 0, y: 0 };
  const data = { fishes: { f: fish }, chars: { c: cell }, scenes: {} }, index = new ViewportCells(data);
  const update = x => {
    data.fishes.f = { ...fish, x, posAt: 500 };
    index.update({ fishes: { set: [['f', data.fishes.f]], remove: [] } });
  };
  const result = index.query(31, 31, 3, 3);
  for (const x of [30, 31]) { update(x); assert.equal(index.query(31, 31, 3, 3), result); }
  update(32);
  assert.deepEqual(index.query(31, 31, 3, 3), []);
  assert.deepEqual(index.query(32, 32, 3, 3), [cell]);
});

test('视窗直接跳过鱼位列中远处的鱼，保留接缝与编辑后的鱼位', () => {
  const ids = ['far', 'seam', 'old'];
  const fishes = Object.fromEntries(ids.map(id => [id, { id, x: 0, y: 9, facing: 1 }]));
  const chars = Object.fromEntries(ids.map((id, i) => [id, { id, kind: 'fish', entity: id, x: [0, -1, -45][i], y: 0 }]));
  const world = { data: { fishes, chars, scenes: {} } }, index = new ViewportCells(world.data);
  const query = () => index.query(995, 1005, 6, 14, true).map(cell => cell.id);
  query();
  const patch = applyResult(world, { foodRevision: 0, patch: { values: { tick: 500 }, tables: { fishes: {
    set: [0, 1, 2], remove: [], motion: Float64Array.of(256, 9, 1, 0, 0, 999, 9, -1, 0, 0, 90, 9, 2, 0, 0)
  } } } }, ids);
  const { frame } = patch.tables.fishes, readPose = frame.readPose.bind(frame), opened = [];
  frame.readPose = (row, coordinates) => { opened.push(row); return readPose(row, coordinates); };
  index.update(patch.tables);
  assert.deepEqual(query(), ['seam', 'old']);
  assert.deepEqual(opened, [1, 2], '视野以外的整数鱼位无需读取整条姿态行');

  fishes.far.x = 3;
  index.update({ fishes: { set: [['far', fishes.far]] } });
  assert.deepEqual(query(), ['far', 'seam', 'old'], '已编辑的鱼优先使用当前记录');
});

test('游动后仍按原顺序选到同一批鱼元时，视窗直接沿用上一轮结果', () => {
  const fish = { id: 'f', x: 20, y: 3, facing: 1 };
  const first = { id: 'a', kind: 'fish', entity: 'f', x: 0, y: 0 };
  const next = { ...first, id: 'b', x: 1 };
  const index = new ViewportCells({ fishes: { f: fish }, chars: { a: first, b: next }, scenes: {} });
  const visible = index.query(4, 30, 3, 3);
  const entry = index.cells.get(first.id), order = entry.order;
  let orderReads = 0;
  Object.defineProperty(entry, 'order', { get() { orderReads++; return order; } });
  fish.x++;
  index.update({ fishes: { set: [['f', fish]] } });
  assert.equal(index.query(4, 30, 3, 3), visible);
  assert.equal(orderReads, 0, '同一批鱼元顺序未变，不需要再排序');

  fish.x = 34;
  index.update({ fishes: { set: [['f', fish]] } });
  assert.deepEqual(index.query(4, 30, 3, 3), []);
  assert.deepEqual(visible, [first, next], '刷新视窗须保留旧帧已经取到的列表');
});

test('鱼在同一视野内游近或游远时，远方新增食物的这一步仍刷新聊天回声', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const { CHAT_FLOOR } = await import('../www/chat.js');
  const world = new World(Date.now(), 'test', { populate: false, ambient: false });
  const fish = world.data.fishes.f = { id: 'f', x: 23, y: 10, facing: 1 };
  world.data.chars.g = { id: 'g', kind: 'fish', entity: 'f', x: 0, y: 0, ch: '鱼' };
  world.data.scenes[CHAT_FLOOR] = { x: 20, y: 10 };
  world.data.chars.memory = { id: 'memory', kind: 'scene', entity: CHAT_FLOOR, x: 0, y: 0, ch: '鱼', chat: 'm' };
  const renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 100, height: 100, scale: 1, cell: 18, camera: { x: 20, y: 10 }, ctx: {},
    glyph() {}, background() {}, weather() {}
  });
  renderer.draw(world, 100);
  const visible = renderer.characters;
  assert.equal(renderer.echoes.has('memory'), false);

  for (const [x, at] of [[22, 101], [23, 102]]) {
    fish.x = x;
    const food = { id: `f${at}`, kind: 'food', x: 150, y: 3 };
    world.data.chars[food.id] = food;
    renderer.worldChanged(world, { values: {}, workerChanges: true, tables: {
      chars: { set: [[food.id, food]] }, fishes: { set: [['f', fish]] }
    } });
    renderer.draw(world, at);
    assert.equal(renderer.echoes.has('memory'), x === 22);
    assert.equal(renderer.characters, visible);
  }
});

test('聊天字所在的分区保持鱼靠近和离开时的回声刷新', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const { CHAT_FLOOR } = await import('../www/chat.js');
  const world = new World(Date.now(), 'test', { populate: false, ambient: false });
  const fish = (id, x) => ({ id, x, y: 10, facing: 1 });
  const a = world.data.fishes.a = fish('a', 103), b = world.data.fishes.b = fish('b', 128);
  for (const id of ['a', 'b']) world.data.chars[id] = { id, kind: 'fish', entity: id, x: 0, y: 0, ch: '鱼' };
  world.data.scenes[CHAT_FLOOR] = { x: 100, y: 10 };
  world.data.chars.memory = { id: 'memory', kind: 'scene', entity: CHAT_FLOOR, x: 0, y: 0, ch: '鱼', chat: 'm' };
  const renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 180, height: 100, scale: 1, cell: 18, camera: { x: 100, y: 10 }, ctx: {},
    glyph() {}, background() {}, weather() {}
  });
  renderer.draw(world, 100);
  assert.equal(renderer.echoes.has('memory'), false);
  for (const [x, edge, now] of [[102, 127, 101], [103, 128, 102]]) {
    a.x = x; b.x = edge;
    renderer.worldChanged(world, { tables: { fishes: { set: [['a', a], ['b', b]] } } });
    renderer.draw(world, now);
    assert.equal(renderer.echoes.has('memory'), x === 102);
  }
});

test('仅完全落在查询分区内的鱼体可以省去逐格查找', t => {
  const inside = { id: 'inside', x: 12, y: 10, facing: 1 };
  const outside = { id: 'outside', x: 31, y: 31, facing: 1 };
  const cell = (id, entity, x, y) => ({ id, kind: 'fish', entity, x, y });
  const a = cell('a', 'inside', 0, 0), b = cell('b', 'inside', 1, 1);
  const c = cell('c', 'outside', 2, -2), d = cell('d', 'outside', -2, 2);
  const index = new ViewportCells({ fishes: { inside, outside }, chars: { a, b, c, d }, scenes: {} });
  assert.deepEqual(index.query(4, 30, 3, 30), [a, b]);
  const sectors = index.queriedSectors, has = sectors.has.bind(sectors);
  const checked = t.mock.method(sectors, 'has', has);
  inside.x++;
  index.update({ fishes: { set: [['inside', inside]] } });
  assert.deepEqual(index.query(4, 30, 3, 30), [a, b]);
  assert.equal(checked.mock.callCount(), 2, '鱼体边框相交时仍须检查实际鱼元是否进入视窗');
});

test('平面海景按实际边界筛鱼，跨接缝的整条鱼和食物仍沿用绘制顺序', () => {
  const fish = (id, x) => ({ id, x, y: 10, facing: 1 });
  const part = (id, entity, x) => ({ id, kind: 'fish', entity, x, y: 0 });
  const a = part('a', 'near', 0), b = part('b', 'far', 0), c = part('c', 'near', 2);
  const food = { id: 'food', kind: 'food', x: 20, y: 10 };
  const data = { chars: { a, c, b, food }, fishes: { near: fish('near', 999), far: fish('far', 20) }, scenes: {} };
  const index = new ViewportCells(data);
  assert.deepEqual(index.query(994, 1003, 8, 12), [a, c, b, food]);
  assert.deepEqual(index.query(994, 1003, 8, 12, true), [a, c, food]);
  assert.deepEqual(index.query(994, 994, 8, 12, true), []);
  assert.deepEqual(index.query(999, 1000, 8, 12, true), [a, c, food]);
  assert.deepEqual(index.query(1019, 1020, 8, 12, true), [b, food]);
  assert.deepEqual(index.query(994, 1003, 8, 12), [a, c, b, food]);
});

test('平面裁剪保留被别的鱼隔开的绘制段', () => {
  const fish = (id, x) => ({ id, x, y: 10, facing: 1 });
  const part = (id, entity, x) => ({ id, kind: 'fish', entity, x, y: 0 });
  const a = part('a', 'near', 0), b = part('b', 'far', 0), c = part('c', 'near', 2);
  const index = new ViewportCells({ chars: { a, b, c }, fishes: { near: fish('near', 999), far: fish('far', 20) }, scenes: {} });
  assert.deepEqual(fishRuns(index.query(994, 1003, 8, 12, true)).map(run => run.cells), [[a], [b], [c]]);
});

test('旧档的文本朝向仍按实际鱼元判断是否进入视窗', () => {
  const fishes = { f: { id: 'f', x: 28, y: 3, facing: '1' } };
  const first = { id: 'a', kind: 'fish', entity: 'f', x: 5, y: 0 };
  const next = { ...first, id: 'b', x: 6 };
  const index = new ViewportCells({ fishes, chars: { a: first, b: next }, scenes: {} });
  assert.equal(index.query(4, 30, 3, 3).length, 0);
  assert.deepEqual(index.query(32, 63, 3, 3), [first, next]);
  assert.deepEqual(index.query(4, 65, 3, 3), [first, next]);
});

test('整条鱼留在同一分区时免逐格更新，鱼体增长与重新合流后仍在正确的分区', () => {
  const body = (id, x, y = 0) => ({ id, kind: 'fish', entity: 'f', x, y });
  const data = { fishes: { f: { x: 12, y: 10, facing: 1 } }, scenes: {},
    chars: { a: body('a', -1), b: body('b', 1) } };
  const index = new ViewportCells(data);
  let placements = 0;
  const place = index.place.bind(index);
  index.place = entry => { placements++; place(entry); };
  const move = (x, y, facing) => {
    data.fishes.f = { x, y, facing };
    index.update({ fishes: { set: [['f', data.fishes.f]], remove: [] } });
  };
  function check() {
    const rebuilt = new ViewportCells(data);
    for (const x of [0, 32, 64, 960, 992]) for (const y of [0, 32]) {
      assert.deepEqual(index.query(x, x, y, y), rebuilt.query(x, x, y, y));
    }
  }
  move(13, 11, -1);
  assert.equal(placements, 0);
  move(12, 10, 1);
  data.chars.c = body('c', 19, 21);
  index.update({ chars: { set: [['c', data.chars.c]], remove: [] } });
  move(13, 11, 1);
  check();
  delete data.chars.c;
  index.update({ chars: { set: [], remove: ['c'] } });
  move(12, 10, 1);
  data.chars.a.x = 19;
  index.reconcile();
  move(13, 10, 1);
  check();
  for (const x of [991.9999999999999, 992, 999.5, 0, 1, 998]) {
    move(x, 31.5, -1);
    check();
  }
});

test('鱼身横跨两个分区时，只在某个鱼元真的越界后重新定位', () => {
  const body = x => ({ kind: 'fish', entity: 'f', x, y: 0 });
  const data = { fishes: { f: { x: 30, y: 5, facing: 1 } }, scenes: {}, chars: { a: body(-3), b: body(4) } };
  const index = new ViewportCells(data);
  let placements = 0;
  const place = index.place.bind(index);
  index.place = entry => { placements++; place(entry); };
  for (const x of [31, 32, 33]) {
    data.fishes.f = { x, y: 5, facing: 1 };
    index.update({ fishes: { set: [['f', data.fishes.f]], remove: [] } });
    assert.deepEqual(index.query(0, 0, 5, 5), Object.values(data.chars));
  }
  assert.equal(placements, 0);
  data.fishes.f.x = 35;
  index.update({ fishes: { set: [['f', data.fishes.f]], remove: [] } });
  assert.deepEqual(index.query(0, 0, 5, 5), []);
  assert.deepEqual(index.query(32, 32, 5, 5), Object.values(data.chars));
});

test('画面筛选保留跨海界的完整鱼体和旧存档的小数鱼元', () => {
  const body = (id, entity, x) => ({ id, entity, kind: 'fish', x, y: 0 });
  const data = { fishes: { f: { x: 999, y: 5, facing: 1 }, old: { x: 31.5, y: 8, facing: 1 } }, scenes: {},
    chars: { a: body('a', 'f', -2), b: body('b', 'old', .5), c: body('c', 'f', 4), d: body('d', 'old', 1000 + 64.5) } };
  const index = new ViewportCells(data);
  const query = (left, right = left) => index.query(left, right, 0, 10).map(cell => cell.id);
  assert.deepEqual(query(999), ['a', 'c']);
  assert.deepEqual(query(1), ['a', 'c']);
  assert.deepEqual(query(996, 1005), ['a', 'c']);
  assert.deepEqual(query(32), ['b', 'd']);
  assert.deepEqual(query(96), ['b', 'd']);
  assert.deepEqual(query(64), []);
  data.fishes.f = { x: 1, y: 5, facing: -1 };
  index.update({ fishes: { set: [['f', data.fishes.f]], remove: [] } });
  assert.deepEqual(query(999), ['a', 'c']);
  assert.deepEqual(query(1), ['a', 'c']);
});

test('画面依次播放已结算的横移、下潜，海域接缝上点击跟随绘制位置', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const world = new World(Date.now(), 'test', { populate: false, ambient: false });
  const fish = world.data.fishes.f = { id: 'f', x: 0, y: 11, facing: 1 };
  world.data.chars.c = { id: 'c', kind: 'fish', entity: 'f', x: 0, y: 0, ch: '鱼' };
  const renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 100, height: 100, scale: 1, cell: 10, camera: { x: 999, y: 10 }, ctx: {},
    glyph() {}, background() {}, weather() {}, eventHit() { return null; }
  });
  renderer.cellIndex(world);
  const swims = []; swims[8] = ['f'];
  renderer.worldChanged(world, { values: { tick: world.data.tick }, tables: {}, swims });
  const start = renderer.swimStart;
  renderer.draw(world, start + 125);
  assert.deepEqual(Array.from(renderer.paintedCoordinates.slice(0, 2)), [55, 50]);
  assert.deepEqual(renderer.hit(56, 52), { kind: 'fish', id: 'f' });
  assert.equal(renderer.hit(65, 62), null);
  renderer.worldChanged(world, null);
  renderer.presentSwims(world, swims, start);
  renderer.draw(world, start + 375);
  assert.deepEqual(Array.from(renderer.paintedCoordinates.slice(0, 2)), [60, 55]);
  assert.equal(renderer.fishPose(world, 'f', start + 501), fish);
  assert.deepEqual([fish.x, fish.y], [0, 11]);
  renderer.worldChanged(world, null);
  assert.equal(renderer.fishPose(world, 'f', start + 125), fish);
});

test('已确认的游动按鱼序号取方向，文字编号和后来的改位仍按原规则', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const world = new World(500, 'observed-swims', { populate: false, ambient: false });
  world.data.fishes.f = { id: 'f', x: 10, y: 10, facing: 1 };
  world.data.fishes.g = { id: 'g', x: 13, y: 13, facing: 1 };
  world.data.fishes.n = { id: 'n', x: 17, y: 16, facing: 1 };
  const renderer = Object.assign(Object.create(Renderer.prototype), { frameRate: 30, cell: 10, scale: 1, dpr: 1.5 });
  renderer.cellIndex(world);
  const swims = [];
  swims[0] = [0];
  swims[5] = [1];
  swims[8] = ['f', 'n'];
  const roster = ['g', 'f'];
  let scans = 0;
  roster.forEach = visit => { scans++; Array.prototype.forEach.call(roster, visit); };
  const patch = applyResult(world, { foodRevision: 0, patch: { values: { tick: 1000 }, swims, tables: {
    fishes: { set: [0, 1], remove: [], motion: Float64Array.of(13, 13, 1, 0, 0, 10, 10, 1, 0, 0) }
  } } }, roster);
  Object.defineProperty(patch, 'swims', { get() { assert.fail('绘制线程无需把所有序号展开成鱼名'); } });
  renderer.worldChanged(world, patch, 'worker', 100);
  worldEdited(world, 'archive');
  renderer.worldChanged(world, null, 'archive');
  const first = renderer.fishPose(world, 'f', 100);
  assert((first.x - 9) * renderer.cell * renderer.dpr >= .5, '提交后的第一帧应已离开旧坐标');
  const pose = id => { const { x, y } = renderer.fishPose(world, id, 225); return [x, y]; };
  assert.deepEqual(pose('f'), [9.5, 9]);
  assert.deepEqual(pose('g'), [13.5, 14]);
  assert.deepEqual(pose('n'), [16.5, 15]);
  applyResult(world, { foodRevision: 0, patch: patch.workerChanges }, roster);
  renderer.worldChanged(world, patch, 'worker', 100);
  assert.deepEqual(pose('n'), [16.5, 15]);
  assert.equal(scans, 1, '名册未换时，新鱼无需每步重查名册');
  world.data.fishes.f = { id: 'f', x: 11, y: 10, facing: 1 };
  renderer.worldChanged(world, { tables: { fishes: { set: [['f', world.data.fishes.f]], remove: [] } }, values: {} });
  assert.deepEqual(pose('f'), [11, 10]);
  assert.deepEqual(pose('g'), [13.5, 14]);
});

test('画面只按鱼体查询一次健康状态，病鱼仍只画一个图标', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const world = new World(Date.now(), 'health-render', { populate: false, ambient: false });
  for (const [id, x] of [['a', 10], ['b', 13]]) {
    world.data.fishes[id] = { id, x, y: 11, facing: 1 };
    for (let x = 0; x < 3; x++) {
      const glyph = `${id}:${x}`;
      world.data.chars[glyph] = { id: glyph, kind: 'fish', entity: id, x, y: 0, ch: '鱼' };
    }
  }
  const reads = [], painted = [];
  world.data.population = { illnesses: new Proxy({ b: {} }, {
    get(illnesses, id) { reads.push(id); return illnesses[id]; }
  }) };
  const renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 100, height: 100, scale: 1, cell: 10, camera: { x: 12, y: 10 }, ctx: {},
    glyph(_ctx, ch) { painted.push(ch); }, background() {}, weather() {}
  });
  renderer.draw(world);
  assert.deepEqual(reads, ['a', 'b']);
  assert.equal(painted.filter(ch => ch === '郁').length, 1);
});

test('工作线程换海后的点击仍可命中点击时所见画面里的鱼', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const old = new World(0, 'draw-before', { populate: false, ambient: false });
  old.data.fishes.f = { id: 'f' };
  const cell = old.data.chars.c = { id: 'c', kind: 'fish', entity: 'f' };
  const filled = { world: old, paintedLeft: 100, paintedTop: 10, paintedSize: 10,
    paintedFish: [cell], paintedFishOwners: ['f'], paintedCoordinates: [0, 0] };
  const renderer = Object.assign(Object.create(Renderer.prototype), {
    world: new World(500, 'draw-after', { populate: false, ambient: false }),
    eventHit: () => null
  });
  assert.deepEqual(renderer.hit(2, 2, filled), { kind: 'fish', id: 'f' });
});

test('海底异象按已有造景索引查遮挡，同一步移动造景也会生效', async t => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const { LEGENDS, legendSchedule } = await import('../www/legends.js');
  const at = Date.UTC(2026, 11, 7, 3, 40, 21), seed = '00000000-0000-4000-8000-000000000001';
  const world = new World(at - 60000, seed, { populate: false });
  const legend = legendSchedule(world.data.roots, seed, Math.floor(at / LEGENDS.period));
  assert.equal(legend.kind, 'cthulhu');
  world.data.scenes.wall = { id: 'wall', x: 10, y: 20 };
  world.data.chars.wall = { id: 'wall', kind: 'scene', entity: 'wall', x: 0, y: 0 };
  world.data.rocks.rock = { id: 'rock', x: 30, y: 40, at };
  const renderer = Object.create(Renderer.prototype);
  renderer.cellIndex(world).advance(Infinity);
  t.mock.method(world, 'charValues', () => assert.fail('画面查遮挡不应扫描全海鱼元'));

  renderer.drawLegend(world, legend, at, 10, () => false, false);
  assert(renderer.legendScenery.has('10,20'));
  assert(renderer.legendScenery.has('30,40'));
  const moved = world.data.scenes.wall = { ...world.data.scenes.wall, x: 12 };
  renderer.worldChanged(world, { tables: { scenes: { set: [['wall', moved]], remove: [] } } });
  renderer.drawLegend(world, legend, at, 10, () => false, false);
  assert(renderer.legendScenery.has('12,20'));
  assert(!renderer.legendScenery.has('10,20'));
});

test('海景只提交与视窗相交的水色和海底，保留边缘部分可见的色带', async () => {
  const { Renderer } = await import('../www/renderer.js');
  const bands = [], bottom = [];
  const ctx = {
    fillRect(_x, y, _w, height) {
      if (this.fillStyle.startsWith('rgb(')) bands.push([y, height]);
      if (this.fillStyle === '#102d36') bottom.push([y, height]);
    },
    beginPath() {}, moveTo() {}, lineTo() {}, stroke() {}
  };
  const renderer = Object.create(Renderer.prototype);
  renderer.background(ctx, 120, 100, { x: 12, y: 50 }, 10, { floorAt: () => 80 });
  assert.deepEqual(bands, [[-30, 31], [0, 31], [30, 31], [60, 31], [90, 31]]);
  assert.deepEqual(bottom, []);
});

test('镜头跨海域接缝保留完整鱼体、点击顺序和移动后的占格', () => {
  const fish = { x: 999, y: 16, facing: 1 };
  const data = { fishes: { f: fish }, scenes: { s: { x: 0, y: 16 } }, chars: {
    a: { id: 'a', kind: 'fish', entity: 'f', x: 0, y: 0 },
    b: { id: 'b', kind: 'scene', entity: 's', x: 0, y: 0 },
    c: { id: 'c', kind: 'fish', entity: 'f', x: 1, y: 0 },
    d: { id: 'd', kind: 'food', x: 400, y: 16 }
  } };
  const index = new ViewportCells(data);
  const ids = (left, right) => index.query(left, right, 16, 16).map(cell => cell.id);
  const visitCounts = new Map(), readSector = index.sectors.get.bind(index.sectors);
  index.sectors.get = sector => {
    visitCounts.set(sector, (visitCounts.get(sector) ?? 0) + 1);
    return readSector(sector);
  };
  assert.deepEqual(ids(10, 1009), ['a', 'b', 'c', 'd']);
  assert.equal(Math.max(...visitCounts.values()), 1, '跨海界的两个遍历区间应合并重叠分区');
  delete index.sectors.get;
  assert.deepEqual(ids(997, 1002), ['a', 'b', 'c']);
  assert.deepEqual(ids(-1, 1), ['a', 'b', 'c']);
  fish.x = 490;
  index.update({ fishes: { set: [['f', fish]], remove: [] } });
  assert.deepEqual(ids(997, 1002), ['b']);
  assert.deepEqual(ids(490, 490), ['a', 'c']);
  const regrown = data.chars.a = { id: 'a', kind: 'seaweed', x: 0, y: 15 };
  delete data.chars.b;
  index.update({ chars: { set: [['a', regrown]], remove: ['b'] } });
  assert.deepEqual(ids(0, 0), ['a']);
  assert.deepEqual(index.fishCells('f').map(cell => cell.id), ['c']);
  delete data.fishes.f;
  index.update({ fishes: { set: [], remove: ['f'] } });
  assert.deepEqual(ids(490, 490), []);
});

test('合流索引按最终字符表同步原地变化、热行增删和绘制顺序', () => {
  const data = { fishes: { f: { x: 32, y: 10, facing: 1 } }, scenes: { s: { x: 45, y: 10 } }, chars: {
    2: { id: '2', kind: 'food', x: 30, y: 10 },
    a: { id: 'a', kind: 'fish', entity: 'f', x: 0, y: 0 },
    b: { id: 'b', kind: 'fish', entity: 'f', x: 1, y: 0 },
    gone: { id: 'gone', kind: 'scene', entity: 's', x: 0, y: 0 }
  } };
  const index = new ViewportCells(data), ids = (left, right) => index.query(left, right, 10, 10).map(cell => cell.id);
  assert.deepEqual(ids(30, 30), ['2']);
  assert.deepEqual(ids(32, 32), ['a', 'b', 'gone']);
  data.chars[2].x = 32;
  Object.assign(data.chars.a, { kind: 'food', entity: '', x: 35, y: 10 });
  data.fishes.f.x = 64;
  delete data.chars.gone;
  data.chars[1] = { id: '1', kind: 'scene', entity: 's', x: 0, y: 0 };
  index.reconcile();
  assert.deepEqual(ids(30, 30), []);
  assert.deepEqual(ids(32, 32), ['1', '2', 'a']);
  assert.deepEqual(ids(64, 64), ['b']);
  assert.deepEqual(index.fishCells('f').map(cell => cell.id), ['b']);
});

test('合流后绘制前仍可选中上一帧的鱼，水面候选只来自当前完整索引', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const world = new World(Date.now(), 'test', { populate: false, ambient: false });
  world.data.fishes.f = { id: 'f', x: 10, y: 0, facing: 1 };
  world.data.chars.c = { id: 'c', kind: 'fish', entity: 'f', x: 0, y: 0, ch: '鱼' };
  const renderer = Object.assign(Object.create(Renderer.prototype), {
    width: 100, height: 100, scale: 1, cell: 10, camera: { x: 10, y: 0 }, ctx: {},
    glyph() {}, background() {}, weather() {}, eventHit() { return null; }
  });
  renderer.cellIndex(world);
  assert.equal(world.surfaceCandidates(10), undefined);
  renderer.draw(world);
  assert(world.surfaceCandidates(10).includes(world.data.chars.c));
  assert.equal(world.surfaceBlocked(10), true);
  assert.equal(world.surfaceBlocked(11), false);
  renderer.worldChanged(world, null);
  assert.equal(world.surfaceCandidates(10), undefined);
  world.data.fishes.f.x = 20;
  renderer.worldChanged(world, { values: {}, tables: {} });
  assert.equal(world.surfaceCandidates(10), undefined);
  renderer.camera.x = 20;
  assert.equal(world.surfaceBlocked(10), false);
  assert.equal(world.surfaceBlocked(20), true);
  assert.deepEqual(renderer.hit(50, 50), { kind: 'fish', id: 'f' });
  renderer.draw(world);
  assert.deepEqual(renderer.hit(50, 50), { kind: 'fish', id: 'f' });
  world.data.fishes.g = { id: 'g', x: 21, y: 0, facing: 1 };
  world.data.chars.c.entity = 'g';
  renderer.worldChanged(world, null);
  assert.equal(renderer.hit(50, 50), null);
  renderer.draw(world);
  assert.deepEqual(renderer.hit(61, 50), { kind: 'fish', id: 'g' });
  delete world.data.chars.c;
  assert.equal(renderer.hit(61, 50), null);
  const next = new World(Date.now(), 'other', { populate: false, ambient: false });
  renderer.draw(next);
  assert.equal(world.surfaceCandidates?.(10), undefined);
  assert.equal(renderer.hit(50, 50), null);
});

test('追随端提交合流后，鱼体换主人、食物沉积和跨接缝镜头的索引与整表重建一致', async () => {
  const { World } = await import('../www/engine.js');
  const { Renderer } = await import('../www/renderer.js');
  const now = Date.now(), world = new World(now, 'test', { populate: false, ambient: false });
  const runtime = Object.assign(Object.create(Renderer.prototype), {
    width: 120, height: 100, scale: 1, cell: 10, camera: { x: 998, y: 10 }, ctx: {},
    glyph() {}, background() {}, weather() {}, eventHit() { return null; }
  });
  const fish = (id, x) => ({ id, x, y: 10, facing: 1, created: now, hungerAt: now + 86400000, posAt: now });
  const cell = (id, entity, x) => ({ id, kind: 'fish', entity, x, y: 0, ch: '鱼', path: [], moveAt: now });
  world.data.fishes.f = fish('f', 999);
  world.data.fishes.g = fish('g', 200);
  Object.assign(world.data.chars, { a: cell('a', 'f', 0), b: cell('b', 'f', 1), c: cell('c', 'f', 2),
    d: cell('d', 'g', 0), e: cell('e', 'g', 1), food: { id: 'food', kind: 'food', entity: '', x: 997, y: 10, ch: '食', path: [], moveAt: now } });
  runtime.draw(world);
  const index = runtime.currentIndex(world), tick = now + 500;
  const move = (id, x) => ({ ...world.data.fishes[id], x, posAt: tick });
  const incoming = { protocol: 1, tick, roots: world.data.roots, ops: {}, fishes: { f: move('f', 1), g: move('g', 999) },
    scenes: { s: { id: 's', x: 100, y: 38, posAt: tick } },
    chars: { b: { ...world.data.chars.b, entity: 'g', x: 2, moveAt: tick },
      food: { ...world.data.chars.food, kind: 'scene', entity: 's', x: 0, y: 0, moveAt: tick },
      plant: { id: 'plant', kind: 'seaweed', entity: '', x: 220, y: 45, ch: '草', path: [], moveAt: tick } } };
  runtime.worldChanged(world, null);
  const changed = world.merge(incoming, {}, 'replica', true);
  runtime.applyMerge(world, index, changed);
  const reference = new ViewportCells(world.data);
  const rows = items => items.map(item => [item.id, item.kind, item.entity, item.x, item.y]);
  for (const [left, right, top, bottom] of [[-1, 2, 0, 31], [996, 1002, 0, 31], [91, 125, 32, 57], [210, 240, 32, 57]]) {
    assert.deepEqual(rows(index.query(left, right, top, bottom)), rows(reference.query(left, right, top, bottom)));
  }
  assert.deepEqual(rows(index.fishCells('g')).map(row => row[0]).sort(), ['b', 'd', 'e']);
  runtime.camera.x = 999;
  runtime.draw(world);
  assert.deepEqual(runtime.hit(71, 51), { kind: 'fish', id: 'g' });

  const before = index.query(997, 1002, 0, 31);
  const nextTick = tick + 500;
  const next = { ...incoming, tick: nextTick, chars: {}, scenes: {},
    fishes: Object.fromEntries(Object.entries(world.data.fishes).map(([id, fish]) => [id, { ...fish, posAt: nextTick, cx: 0.25 }])) };
  // The clocks and fractional swim counters changed, but none of these bodies
  // left its anchor. Hit-testing and drawing still use the latest fish rows.
  const steady = world.merge(next, {}, 'replica', true);
  runtime.applyMerge(world, index, steady);
  assert.equal(index.query(997, 1002, 0, 31), before);
  const cross = { ...next, tick: nextTick + 500, fishes: { g: { ...next.fishes.g, x: 35, posAt: nextTick + 500 } } };
  runtime.applyMerge(world, index, world.merge(cross, {}, 'replica', true));
  assert(index.query(35, 35, 0, 31).some(cell => cell.entity === 'g'));
  const rebuilt = new ViewportCells(world.data);
  for (const x of [0, 33, 997]) assert.deepEqual(rows(index.query(x, x + 5, 0, 31)), rows(rebuilt.query(x, x + 5, 0, 31)));
  runtime.camera.x = 35;
  runtime.draw(world);
  assert.deepEqual(runtime.hit(71, 51), { kind: 'fish', id: 'g' });
});

test('旧存档合流新增整数键时，画面沿用实际字符顺序', async () => {
  const { World } = await import('../www/engine.js');
  const now = Date.now(), world = new World(now, 'test', { populate: false, ambient: false });
  const food = id => ({ id, kind: 'food', entity: '', x: 20, y: 5, path: [] });
  world.data.chars[2] = food('2');
  const index = new ViewportCells(world.data);
  const incoming = { protocol: 1, tick: now + 500, roots: world.data.roots, ops: {}, fishes: {}, scenes: {}, chars: { 1: food('1') } };
  const changes = world.merge(incoming, {}, 'replica', true);
  if (changes.chars) index.reconcileMerge(changes); else index.reconcile();
  assert.deepEqual(index.query(20, 20, 5, 5).map(cell => cell.id), ['1', '2']);
});
