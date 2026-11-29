import assert from 'node:assert/strict';
import test from 'node:test';
import { Renderer } from '../www/renderer.js';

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

test('静止时仅结算唤醒默认海景，低帧率下镜头变化仍合并到最近一次刷新', async () => {
  const { SeaFrames } = await import('../www/frame-rate.js');
  let pending = null;
  const drawn = [];
  const raf = callback => { assert.equal(pending, null); pending = callback; return 1; };
  const display = time => { const fn = pending; pending = null; fn?.(time); };
  const frames = new SeaFrames(now => drawn.push(now), raf);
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

test('指定30帧在不同刷新率下累计准确，长暂停后只绘制当前帧', async () => {
  const { SeaFrames } = await import('../www/frame-rate.js');
  for (const hz of [60, 144, 160]) {
    const draws = [];
    let next;
    const frames = new SeaFrames(time => draws.push(time), fn => { next = fn; return 1; });
    frames.setRate(30);
    for (let i = 0; i < hz * 10; i++) next(i * 1000 / hz);
    assert.equal(draws.length, 300);
    next(20000);
    next(20001);
    assert.equal(draws.length, 301);
  }
});
