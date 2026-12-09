import assert from 'node:assert/strict';
import test from 'node:test';
import { Renderer } from '../www/renderer.js';
import { SeaFrames } from '../www/frame-rate.js';
import { ViewSnapshotCache } from '../www/render/view-adapter.js';
import { hash } from '../www/world-hash.js';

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

test('确定性测试鱼 ID 在连续 16 个游动周期内永不进入静止或趋光停顿', () => {
  const id = '00000000-0000-4000-8000-000000000266';
  assert.match(id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
  const traits = ['quiet', 'social', 'deep', 'curious'];
  assert.equal(traits[hash('habit:' + id) % 4], 'curious');
  for (let phase = 0; phase < 16; phase++) {
    const r = hash(id + ':' + phase) % 9;
    const dx = (r % 3) - 1, dy = Math.floor(r / 3) - 1;
    assert(dx !== 0 || dy !== 0, `phase ${phase} must not be stationary`);
    if (phase % 3 === 0) assert.notEqual(dx, 0, `phase ${phase} must keep horizontal motion under light weather`);
  }
});

test('ViewSnapshotCache 静止鱼不产生虚假插值，游动鱼在中点产生精确中间坐标', () => {
  const cache = new ViewSnapshotCache();
  const data = {
    tick: 1000,
    terrainDepths: Array(1000).fill(90),
    fishes: {
      still: { id: 'still', x: 100, y: 20, facing: 1 },
      mover: { id: 'mover', x: 200, y: 20, facing: 1 },
    },
    chars: {
      c1: { id: 'c1', kind: 'fish', entity: 'still', x: 0, y: 0, ch: 'o', color: '#ffffff' },
      c2: { id: 'c2', kind: 'fish', entity: 'mover', x: 0, y: 0, ch: '>', color: '#79b8ff' },
    },
    scenes: {}, rocks: {}, bubbles: {}, population: { predators: {}, illnesses: {} },
  };
  const swims = new Map([['mover', 5]]); // dx=+1, dy=0
  const mid = cache.extract(data, { revision: 1, swims, swimProgress: 0.5, now: 1000 });
  const stillMid = mid.fishes.find(f => f.id === 'still');
  const moverMid = mid.fishes.find(f => f.id === 'mover');
  assert.deepEqual([stillMid.x, stillMid.y], [100, 20], '静止鱼不能被错误插值');
  assert.deepEqual([moverMid.x, moverMid.y], [199.5, 20], '向右游动的鱼在中点应位于 x-0.5');
  const end = cache.extract(data, { revision: 1, swims, swimProgress: 1, now: 1500 });
  const moverEnd = end.fishes.find(f => f.id === 'mover');
  assert.deepEqual([moverEnd.x, moverEnd.y], [200, 20], '步末必须落回确认坐标');
});
