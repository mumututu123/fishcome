import assert from 'node:assert/strict';
import test from 'node:test';
import { Renderer } from '../www/renderer.js';
import { SeaFrames } from '../www/frame-rate.js';

test('默认海景和跟随镜头显示刚结算的鱼位，指定帧率能看到中间鱼位', () => {
  const fish = { id: 'a', x: 11, y: 12, facing: 1 };
  const world = { data: { fishes: { a: fish } } };
  const painter = Object.assign(Object.create(Renderer.prototype), { cachedWorld: world, frameRate: null });
  const directions = [];
  let pathReads = 0;
  Object.defineProperty(directions, 5, { get: () => { pathReads++; return ['a']; } });
  painter.presentSwims(world, directions, 470);
  assert.deepEqual(painter.fishPose(world, 'a', 470), fish);
  assert.equal(pathReads, 0, '默认帧率直接显示已结算鱼位');
  painter.frameRate = 30;
  assert.equal(painter.fishPose(world, 'a', 720).x, 10.5);
  assert.equal(pathReads, 1);
});

test('补发同一步的重叠鱼修复后立即显示修正坐标，其余鱼继续原来的游动', () => {
  const world = { data: { fishes: {
    moved: { id: 'moved', x: 11, y: 12, facing: 1 },
    swimming: { id: 'swimming', x: 21, y: 12, facing: 1 }
  } } };
  const painter = Object.assign(Object.create(Renderer.prototype), { cachedWorld: world, frameRate: null });
  const directions = [];
  directions[5] = ['moved', 'swimming'];
  painter.presentSwims(world, directions, 470);
  assert.equal(painter.fishPose(world, 'moved', 720).x, 11);
  const repaired = world.data.fishes.moved = { ...world.data.fishes.moved, x: 8, y: 10 };
  painter.worldChanged(world, { values: {}, tables: { fishes: { set: [['moved', repaired]], remove: [] } } });
  painter.frameRate = 30;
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

test('新结算刚错过30帧档的一次绘制时，可以提前使用下一帧且不增加帧数', () => {
  let next, tick = 0;
  const drawn = [];
  const frames = new SeaFrames(now => drawn.push({ tick, now }), {
    step: 500,
    readTick: () => tick,
    request: callback => { next = callback; return 1; }
  });
  frames.setRate(30);
  for (let frame = 0; frame < 1600; frame++) {
    const now = frame * 6.25;
    if (frame % 80 === 17) {
      tick += 500;
      frames.committed();
      frames.committed();
      next(now);
      assert.deepEqual(drawn.at(-1), { tick, now }, '新鱼位应在接下来的浏览器刷新机会就开始呈现');
    } else next(now);
  }
  assert.equal(drawn.length, 300, '提前绘制应使用同一个个人帧率时点');
  const longestGap = Math.max(...drawn.slice(1).map((frame, i) => frame.now - drawn[i].now));
  assert(longestGap <= 1000 / 30 + 20, '提前的新鱼位不能让后续画面明显停住');
});

test('提前呈现鱼位后即使错过一次屏幕刷新，仍保持30帧档的间隔', () => {
  let next, tick = 0;
  const draws = [];
  const frames = new SeaFrames(now => draws.push(now), {
    step: 500,
    readTick: () => tick,
    request: callback => { next = callback; return 1; }
  });
  frames.setRate(30);
  for (let now = 0; now < 800; now += 8) {
    if (now !== 552) next(now);
    if (now === 504) {
      tick = 500;
      frames.committed();
      frames.presentCommitted(now);
      assert.equal(draws.at(-1), now);
    }
  }
  const gaps = draws.slice(1).map((now, index) => now - draws[index]);
  assert.equal(draws.length, 24);
  assert(Math.max(...gaps) <= 1000 / 30 + 20);
});

test('连续快到的多个结算步不会透支之后的个人帧率时点', () => {
  let next, tick = 0;
  const drawn = [];
  const frames = new SeaFrames(now => drawn.push(now), {
    step: 500,
    readTick: () => tick,
    request: callback => { next = callback; return 1; }
  });
  frames.setRate(30);
  for (let frame = 0; frame < 320; frame++) {
    if (frame > 0 && frame < 80) {
      tick += 500;
      frames.committed();
    }
    next(frame * 6.25);
  }
  assert.equal(drawn.length, 60);
  assert(drawn.filter(now => now < 500).length <= 16);
  assert(drawn.filter(now => now >= 500).length >= 44);
});

test('较慢的个人帧率继续按自己的时点读取最新结算', () => {
  let next, tick = 0;
  const drawn = [];
  const frames = new SeaFrames(now => drawn.push({ tick, now }), {
    step: 500,
    readTick: () => tick,
    request: callback => { next = callback; return 1; }
  });
  frames.setRate(1);
  next(0);
  tick = 500;
  frames.committed();
  next(510);
  tick = 1000;
  frames.committed();
  next(1010);
  assert.deepEqual(drawn, [{ tick: 0, now: 0 }, { tick: 1000, now: 1010 }]);
});

test('画布已经到个人帧率时点时，等新画面备齐即可画出该帧', () => {
  let next, ready = true;
  const drawn = [];
  const frames = new SeaFrames(now => drawn.push(now), {
    canDraw: () => ready,
    request: callback => { next = callback; return 1; }
  });
  frames.setRate(1);
  next(0);
  ready = false;
  frames.refresh(false);
  next(1000);
  assert.deepEqual(drawn, [0], '保留完整的上一帧');
  ready = true;
  next(1005);
  assert.deepEqual(drawn, [0, 1005], '就绪后继续使用已到期的绘制机会');
  next(2000);
  assert.deepEqual(drawn, [0, 1005, 2000], '余下帧率仍按原定时点');
});

test('被动刷新有新画面的海景仍按每秒一帧，操作镜头可立即呈现', () => {
  let next, tick = 0;
  const drawn = [];
  const frames = new SeaFrames(now => drawn.push({ tick, now }), {
    step: 500,
    readTick: () => tick,
    request: callback => { next = callback; return 1; }
  });
  frames.setRate(1);
  next(0);
  tick = 500;
  frames.refresh(false);
  next(520);
  assert.deepEqual(drawn, [{ tick: 0, now: 0 }]);
  tick = 1000;
  next(1000);
  assert.deepEqual(drawn.at(-1), { tick: 1000, now: 1000 });
  frames.refresh();
  next(1050);
  assert.deepEqual(drawn.at(-1), { tick: 1000, now: 1050 });
});

test('确认的鱼位可在同一绘制任务中提交，原本排队的刷新不重复绘制', () => {
  for (const rate of [null, 30]) {
    let pending, tick = 0;
    const drawn = [];
    const frames = new SeaFrames(now => drawn.push({ tick, now }), {
      step: 500,
      readTick: () => tick,
      request: callback => { assert.equal(pending, undefined); pending = callback; return 1; }
    });
    const refresh = now => { const callback = pending; pending = undefined; callback?.(now); };
    frames.setRate(rate);
    frames.refresh();
    refresh(0);
    tick = 500;
    frames.committed();
    tick = 1000;
    frames.committed();
    frames.presentCommitted(20);
    assert.deepEqual(drawn.at(-1), { tick: 1000, now: 20 });
    refresh(25);
    frames.committed();
    frames.presentCommitted(26);
    assert.equal(drawn.length, 2);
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

test('切回页面等待伙伴补算时，接受的新鱼位仍按个人帧率显示', () => {
  let next, tick = 1000;
  const drawn = [];
  const frames = new SeaFrames(now => drawn.push({ tick, now }), {
    readTick: () => tick,
    step: 500,
    request: callback => { next = callback; return 1; }
  });
  frames.setTab(false, { available: tick, target: tick + 60000, at: performance.timeOrigin, step: 500 });
  frames.setRate(1);
  next(0);
  tick = 1500;
  frames.committed();
  next(100);
  next(600);
  assert.deepEqual(drawn, [{ tick: 1000, now: 0 }]);
  next(1000);
  assert.deepEqual(drawn.at(-1), { tick: 1500, now: 1000 });
});
