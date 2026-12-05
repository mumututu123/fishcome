import assert from 'node:assert/strict';
import test from 'node:test';
import { Renderer } from '../www/renderer.js';
import { SeaFrames } from '../www/frame-rate.js';

test('默认海景和跟随镜头显示刚结算的鱼位，指定帧率能看到中间鱼位', () => {
  const fish = { id: 'a', x: 11, y: 12, facing: 1 };
  const world = { data: { fishes: { a: fish } } };
  const painter = Object.assign(Object.create(Renderer.prototype), { cachedWorld: world, frameRate: null });
  const directions = [];
  directions[5] = ['a'];
  painter.presentSwims(world, directions, 470);
  assert.deepEqual(painter.fishPose(world, 'a', 470), fish);
  painter.frameRate = 30;
  assert.equal(painter.fishPose(world, 'a', 720).x, 10.5);
});

test('补发同一步的重叠鱼修复后立即显示修正坐标，其余鱼继续原来的游动', () => {
  const world = { data: { fishes: {
    moved: { id: 'moved', x: 11, y: 12, facing: 1 },
    swimming: { id: 'swimming', x: 21, y: 12, facing: 1 }
  } } };
  const painter = Object.assign(Object.create(Renderer.prototype), { cachedWorld: world, frameRate: 30 });
  const directions = [];
  directions[5] = ['moved', 'swimming'];
  painter.presentSwims(world, directions, 470);
  assert.equal(painter.fishPose(world, 'moved', 720).x, 10.5);
  const repaired = world.data.fishes.moved = { ...world.data.fishes.moved, x: 8, y: 10 };
  painter.worldChanged(world, { values: {}, tables: { fishes: { set: [['moved', repaired]], remove: [] } } });
  assert.deepEqual(painter.fishPose(world, 'moved', 720), repaired);
  assert.equal(painter.fishPose(world, 'swimming', 720).x, 20.5);
});

test('静止时仅结算唤醒默认海景，低帧率下镜头变化仍合并到最近一次刷新', () => {
  let pending = null;
  const drawn = [];
  const raf = callback => { assert.equal(pending, null); pending = callback; return 1; };
  const display = time => { const fn = pending; pending = null; fn?.(time); };
  const frames = new SeaFrames(now => drawn.push(now), { request: raf });
  for (let step = 0; step < 20; step++) {
    frames.committed();
    frames.committed();
    display(step * 500);
    assert.equal(pending, null);
  }
  assert.equal(drawn.length, 20);
  frames.setRate(1);
  display(9900);
  frames.committed();
  display(10000);
  assert.equal(drawn.at(-1), 9900);
  frames.refresh();
  frames.refresh();
  display(10016);
  assert.equal(drawn.at(-1), 10016);
  frames.setRate(null);
  display(10032);
  assert.equal(pending, null);
});

test('指定30帧在不同刷新率下累计准确，长暂停后只绘制当前帧', () => {
  for (const hz of [60, 144, 160]) {
    const draws = [];
    let next;
    const frames = new SeaFrames(time => draws.push(time), { request: fn => { next = fn; return 1; } });
    frames.setRate(30);
    for (let i = 0; i < hz * 10; i++) next(i * 1000 / hz);
    assert.equal(draws.length, 300);
    next(20000);
    next(20001);
    assert.equal(draws.length, 301);
  }
});

test('伙伴时钟和本机不一致时，切回跳过积压步，伙伴暂停或缓慢推进时仍展示最新鱼位', () => {
  let next, tick = 10000;
  const drawn = [];
  const frames = new SeaFrames((now, snap) => drawn.push({ tick, snap }), {
    readTick: () => tick,
    request: callback => { next = callback; return 1; }
  });
  const display = time => { const callback = next; next = undefined; callback?.(time); };
  frames.setTab(false, { available: tick, target: tick + 60000, at: performance.timeOrigin, step: 500 });
  display(0);
  for (let i = 1; i <= 8; i++) {
    tick += 500;
    frames.committed();
    display(i * 40);
  }
  assert.deepEqual(drawn, [{ tick: 10000, snap: true }]);
  display(540);
  display(1040);
  assert.equal(drawn.at(-1).tick, 14000, '伙伴暂停发送后仍应显示最后一步');
  for (let i = 1; i <= 3; i++) {
    tick += 500;
    frames.committed();
    display(1040 + i * 500);
    assert.equal(drawn.at(-1).tick, tick, '慢速伙伴的画面不能一直等预计的世界时间');
  }
  tick += 500;
  frames.committed();
  display(2550);
  assert.notEqual(drawn.at(-1).tick, tick);
  frames.refresh();
  display(2560);
  assert.equal(drawn.at(-1).tick, tick, '补算时操作镜头也应立即显示最新可用画面');
});

test('切回时绘制线程先接上页面已有的鱼位，已同步的低帧率画布保持个人节奏', () => {
  let next, tick = 1000;
  const draws = [];
  const frames = new SeaFrames(() => draws.push(tick), {
    readTick: () => tick,
    request: callback => { next = callback; return 1; }
  });
  const resume = { available: 3000, target: 3100, at: performance.timeOrigin, step: 500 };
  frames.setTab(false, resume);
  next(0);
  tick = 1500;
  next(520);
  assert.deepEqual(draws, [], '页面已有较新的确认结果，绘制线程不能先画旧位置');
  tick = 3000;
  next(540);
  assert.deepEqual(draws, [3000]);
  frames.setTab(false, resume);
  frames.setRate(1);
  next(600);
  tick += 500;
  frames.committed();
  next(1100);
  assert.deepEqual(draws, [3000, 3000], '后台保持同步时，切回一帧后应继续遵守每秒一帧');
});
