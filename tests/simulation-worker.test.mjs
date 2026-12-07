import assert from 'node:assert/strict';
import test from 'node:test';
import { CONFIG, World, chooseClaim } from '../www/engine.js';
import { ARCHIVE_FIELDS, ArchiveStore, encodeArchive, prepareCompaction } from '../www/archive.js';
import { SimulationClient, startSimulationClock, subscribeSimulationChanges } from '../www/simulation-client.js';
import { WorkerSimulation, simulationBuffers } from '../www/simulation-worker.js';
import { expandSimulationPatch } from '../www/simulation-delta.js';
import { SimulationRows } from '../www/simulation-rows.js';
import { applyBondIntervals, compareBondIntervals } from '../www/bond-interval.js';
import { LIFE, indexSchoolBodies, lifeContext, planktonSource, prepareDenseNeighbors, updateLife, weatherAt } from '../www/life.js';
import { applyInputRows, setParticipantName, subscribeBeforeSimulationPatch, worldEdited, worldRevision } from '../www/simulation-changes.js';
import { CONTACT_TIME, updateContacts } from '../www/breeding.js';
import { orderedCheckpoint } from '../www/ordered-session.js';
import { FishStepProof } from '../www/fish-step-proof.js';
import { preparePlanktonSight } from '../www/swimming.js';
import { makeFishWorld } from './capacity-fish.mjs';

const start = Date.UTC(2025, 5, 15, 12, 17);
const root = '00000000-0000-4000-8000-000000000012';

test('连续观察用当前伙伴表辨认增减，沿用已经确认的次序', t => {
  const names = Array.from({ length: 300 }, (_, i) => 'a|' + String(i).padStart(4, '0'));
  const compare = t.mock.method(String.prototype, 'localeCompare');
  for (const [before, after] of [[[], names], [names, []], [names, names],
    [names.filter((_, i) => i % 3), names.filter((_, i) => i % 5)]]) {
    const active = Object.fromEntries(after.map(key => [key, {}]));
    const { removed, patch } = compareBondIntervals(before, after, start, active);
    assert.deepEqual(removed, before.filter(key => !after.includes(key)));
    assert.deepEqual(patch.keys, after.filter(key => !before.includes(key)));
    const selected = (rows, bits) => rows.filter((_, i) => bits[i >>> 3] & (1 << (i & 7)));
    assert.deepEqual(selected(before, patch.intervals.kept), after.filter(key => before.includes(key)));
    assert.deepEqual(selected(after, patch.intervals.added), patch.keys);
  }
  assert.equal(compare.mock.callCount(), 0, '对已经确认次序的伙伴无需再次比较名称');
});

test('同一步从权威鱼行核对位置、字段顺序、旧档扩展和跨页鱼序', async () => {
  const rows = Array.from({ length: 130 }, (_, i) => ({
    id: 'fish' + i, x: i, y: 20, facing: 1, cx: 0, cy: 0, posAt: start, lineage: { parents: ['甲'] }
  }));
  const refs = rows.map((_, i) => i), observer = new FishStepProof();
  const prove = (writer = observer) => writer.records(refs, i => 'f' + i, id => rows[Number(id.slice(1))]);
  let prior = await prove();
  const equalCold = async () => {
    const next = await prove();
    assert.deepEqual(next, await prove(new FishStepProof()));
    return next;
  };
  rows[129].x += 0.125;
  let next = await equalCold();
  assert.deepEqual(next.pages, prior.pages);
  assert.notEqual(next.positions, prior.positions);
  for (const edit of [
    () => { rows[129].lineage.parents[0] = '乙'; },
    () => { rows[129].extra = null; },
    () => { rows[129].extra = undefined; },
    () => { const { id } = rows[129]; delete rows[129].id; rows[129].id = id; },
    () => { rows[129].facing = '旧档值'; },
    () => { refs.reverse(); }
  ]) {
    prior = next;
    edit();
    next = await equalCold();
    assert.notDeepEqual(next.pages, prior.pages);
  }
});

test('鱼位校验从每条权威记录只读一次位置列，结果与普通记录完全相同', async () => {
  const fish = { id: 'fish', x: 12, y: 21, facing: -1, cx: .25, cy: -0, posAt: start };
  const observed = { ...fish }, reads = {};
  for (const field of ['x', 'y', 'facing', 'cx', 'cy', 'posAt']) {
    reads[field] = 0;
    Object.defineProperty(observed, field, { get() { reads[field]++; return fish[field]; } });
  }
  const digest = row => new FishStepProof().records([0], () => fish.id, () => row);
  const expected = await digest(fish);
  assert.equal(expected.positions, '9597eb64d6a3841d7fdfc07f1deb9c4907d1972d38a85f49eb47d2ebab8e396c');
  assert.deepEqual(await digest(observed), expected);
  assert(Object.values(reads).every(count => count === 1), JSON.stringify(reads));
});

test('后台输出游动轨迹时沿用移动行的序号，不再逐鱼查名册', () => {
  const reference = makeFishWorld(World, 36, CONFIG.width, { now: start, spacingX: 4 });
  reference.data.fishes = Object.fromEntries(Object.entries(reference.data.fishes).reverse());
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const lookup = worker.tracker.swimOrdinal;
  let lookups = 0, seen = 0;
  worker.tracker.swimOrdinal = id => { lookups++; return lookup(id); };
  for (let i = 1; i <= 4; i++) {
    const tick = reference.data.tick + CONFIG.step, paths = [];
    reference.step(tick, paths);
    const cut = worker.receive({ kind: 'step', base: tick - CONFIG.step, names: [], foods: [] });
    const sent = cut.patch.swims || [];
    seen += sent.reduce((count, ids) => count + ids.length, 0);
    assert.deepEqual(sent, paths.map(ids => ids.map(id => lookup(id) ?? id)));
  }
  assert(seen > 0);
  assert.equal(lookups, 0);
});

test('名册和鱼身不变时，只在已改鱼旁边切开原有批次', () => {
  const reference = makeFishWorld(World, 180, CONFIG.width, { now: start, spacingX: 4 });
  const worker = new WorkerSimulation(), roster = Object.keys(reference.data.fishes);
  worker.receive({ kind: 'open', values: reference.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const sea = worker.world, begin = sea.beginSwimBatch;
  worker.receive({ kind: 'step', base: start, names: [], foods: [] });
  reference.step(start + CONFIG.step);
  sea.data.fishes[roster[60]].cx += .875;
  reference.data.fishes[roster[60]].cx += .875;
  let checks = 0;
  sea.beginSwimBatch = () => {
    const frame = begin(), inputs = frame.inputs;
    assert(inputs.has(roster[60]));
    for (const index of [0, 61, 179]) inputs.add(roster[index]);
    inputs.has = id => { checks++; return Set.prototype.has.call(inputs, id); };
    return frame;
  };
  const base = reference.data.tick, paths = [];
  reference.step(base + CONFIG.step, paths);
  const cut = worker.receive({ kind: 'step', base, names: [], foods: [] });
  assert.deepEqual(cut.patch.swims?.map(ids => ids.map(ref => roster[ref] ?? ref)) || [], paths);
  assert.deepEqual(Object.values(sea.data.fishes), Object.values(reference.data.fishes));
  assert.equal(checks, 0, '固定游动次序无需用编辑名单逐条查鱼');
  assert.equal(sea.currentSwimColumns().grid.runs.list.length, 1, '重新写好的连续鱼行不必在之后的每一步重复分批');
  sea.beginSwimBatch = begin;
  const nextPaths = [];
  reference.step(reference.data.tick + CONFIG.step, nextPaths);
  const joined = worker.receive({ kind: 'step', base: sea.data.tick, names: [], foods: [] });
  assert.deepEqual(joined.patch.swims?.map(ids => ids.map(ref => roster[ref] ?? ref)) || [], nextPaths);
  assert.deepEqual(Object.values(sea.data.fishes), Object.values(reference.data.fishes));
});

test('顺序完整的鱼位直接使用固定行宽，稀疏编辑仍按各自的泳姿读取', () => {
  const first = { id: 'first', x: 20, y: 21, facing: 1, cx: 0, cy: 0, posAt: start };
  const second = { ...first, id: 'second', x: 30 };
  const third = { ...first, id: 'third', x: 40 };
  const data = { fishes: { first, second, third } }, tick = start + CONFIG.step;
  const roster = ['first', 'second', 'third'];
  const changes = { set: [0, 1, 2], remove: [], motion: Float64Array.of(21, 21, 1, 0, 0, 29, 21, -1, 0, 0, 40, 21, 1, 0, 0) };
  const { frame } = expandSimulationPatch(data, { values: { tick }, tables: { fishes: changes } }, roster, true).tables.fishes;
  frame.commit(data.fishes);
  assert.equal(frame.offsets, undefined, '连续位置列不必逐条保存偏移');
  assert.equal(frame.records, undefined);
  assert.deepEqual(frame.readPose(1, {}), { x: 29, y: 21, facing: -1 });
  assert.deepEqual(frame.readForCheckpoint(0), { ...first, x: 21, posAt: tick });
  assert.equal(frame.records, undefined);
  assert.deepEqual(data.fishes.second, { ...second, x: 29, facing: -1, posAt: tick });
  assert.equal(frame.records[1], data.fishes.second);

  const edited = { ...data.fishes.second, lastFed: tick }, nextTick = tick + CONFIG.step;
  const mixed = { set: [0, ['second', edited], 2], remove: [], motion: Float64Array.of(22, 21, 1, 0, 0, 39, 22, -1, 0, 0) };
  const next = expandSimulationPatch(data, { values: { tick: nextTick }, tables: { fishes: mixed } }, roster, true).tables.fishes.frame;
  next.commit(data.fishes);
  assert.equal(next.offsets.length, 3);
  assert.equal(data.fishes.second, edited);
  assert.deepEqual(next.readForCheckpoint(2), { ...third, x: 39, y: 22, facing: -1, posAt: nextTick });
  assert.deepEqual(frame.readForCheckpoint(2), { ...third, posAt: tick });
  const shuffled = { ...changes, set: [2, 1, 0] };
  const reordered = expandSimulationPatch(data, { values: { tick: nextTick }, tables: { fishes: shuffled } }, roster, true).tables.fishes.frame;
  reordered.commit(data.fishes);
  assert.equal(reordered.offsets.length, 3);
  assert.equal(data.fishes.third.x, 21);
  assert.equal(data.fishes.first.x, 40);
  assert.equal(data.fishes.second.lastFed, edited.lastFed);

  const slots = SimulationRows.current(data.fishes);
  slots.remove('second');
  slots.add(data.fishes, 'second', { ...edited, lastFed: nextTick });
  const restored = expandSimulationPatch(data, { values: { tick: nextTick + CONFIG.step }, tables: { fishes: changes } }, roster, true).tables.fishes.frame;
  restored.commit(data.fishes);
  assert.equal(restored.offsets.length, 3);
  assert.equal(data.fishes.second.lastFed, nextTick, '已经撤下的索引槽不会覆盖重新加入的记录');
});

test('半秒时钟对齐存档步，提前醒来只等剩余时间，迟醒也不累积偏移', t => {
  let now = 1320, base = 1000, wake;
  const requested = [], updates = [];
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (callback, delay) => { wake = callback; requested.push(delay); });
  startSimulationClock(() => base, () => updates.push(now));
  for (now of [1499, 1500, 2020, 2499, 2500]) wake();
  assert.deepEqual(updates, [1500, 2020, 2500]);
  assert.deepEqual(requested, [180, 1, 500, 480, 1, 500]);
  // A handoff can supply a future tick with a different phase. A clock jump
  // while suspended must also leave the next wake within one half-second.
  base = 3110;
  now = 3000; wake();
  assert.equal(requested.at(-1), 110);
  now = 1600; wake();
  assert.equal(requested.at(-1), 10);
  now = 7610; wake();
  assert.equal(requested.at(-1), 500);
});

test('定时存档避开已预约和刚发起的结算，合流换相位时也使用同一时钟', t => {
  let now = 1500, tick = 1000, monotonic = 0;
  const timers = [], updates = [];
  t.mock.method(Date, 'now', () => now);
  t.mock.method(performance, 'now', () => monotonic);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay }));
  const checkpointWriteDelay = startSimulationClock(() => tick, () => updates.push(now));
  now = 1979;
  assert.equal(checkpointWriteDelay(), 0);
  tick = 1450;
  now = 1980;
  assert.equal(checkpointWriteDelay(), 40, '新鱼位已经换相位，旧唤醒仍在等到期');
  now = 2003;
  assert.equal(checkpointWriteDelay(), 20, '晚到的唤醒仍未发起结算');
  timers.shift().run();
  assert.deepEqual(updates, [2003]);
  assert.equal(timers[0].at, 2450);
  now = 1022;
  monotonic = 19;
  assert.equal(checkpointWriteDelay(), 1, '从实际唤醒后的呈现预算计算');
  monotonic = 20;
  assert.equal(checkpointWriteDelay(), 0, '系统时钟回拨不会拖住后续存档');
  now = 2449;
  assert.equal(checkpointWriteDelay(), 21);
});
test('前台显示时钟可唤醒已到期的结算，晚到的计时器不会重复启动同一步', t => {
  let now = 1000, frame;
  const timers = [], updates = [];
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay }));
  startSimulationClock(() => 1000, () => updates.push(now), { requestFrame: run => { frame = run; } });
  const arm = timers.find(timer => timer.at < 1500);
  assert(arm, '结算前应有一次机会订阅显示时钟');
  now = arm.at;
  arm.run();
  now = 1499;
  frame();
  assert.deepEqual(updates, []);
  now = 1501;
  frame();
  now = 1520;
  timers.find(timer => timer.at === 1500).run();
  assert.deepEqual(updates, [1501]);
  now = 2000;
  timers.find(timer => timer.at === 2000).run();
  assert.deepEqual(updates, [1501, 2000], '没有显示回调时仍由计时器推进');
});

test('预订显示回调的计时器晚一帧时，仍能赶上到期的显示脉冲', t => {
  let now = 1000, frame;
  const timers = [], updates = [];
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay + 16 }));
  startSimulationClock(() => 1000, () => updates.push(now), { requestFrame: run => { frame = run; } });
  now = 1498;
  for (const timer of timers.filter(timer => timer.at <= now)) timer.run();
  assert(frame, '浏览器准备下一个显示脉冲时，回调应已订阅');
  now = 1500;
  frame();
  assert.deepEqual(updates, [1500]);
});

test('到期前十四毫秒已是最后一次显示回调时，前台通过同一消息通道按期唤醒', t => {
  let now = 1000, frame;
  const timers = [], updates = [];
  const wakeChannel = {
    port1: {},
    port2: {
      postMessage() {
        timers.push({ run: () => wakeChannel.port1.onmessage(), at: now + 1 });
      }
    }
  };
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => {
    timers.push({ run, at: now + delay + 8 });
  });
  function advance(instant) {
    timers.sort((a, b) => a.at - b.at);
    while (timers[0]?.at <= instant) {
      const timer = timers.shift();
      now = timer.at;
      timer.run();
      timers.sort((a, b) => a.at - b.at);
    }
    now = instant;
  }
  startSimulationClock(() => 1000, () => updates.push(now), {
    requestFrame: run => { frame = run; },
    wakeChannel
  });
  advance(1486);
  frame();
  advance(1499);
  assert.deepEqual(updates, [], '显示在到期前经过时不能提前结算');
  advance(1500);
  assert.deepEqual(updates, [1500]);
  advance(1508);
  frame();
  assert.deepEqual(updates, [1500], '原定时器和下一帧晚到时不能重复结算');
});

test('可异步等候时先让出主线程，再检查最后一次显示机会', async t => {
  let now = 1000, check, release;
  const timers = [], waits = [], updates = [], port1 = {};
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay }));
  startSimulationClock(() => 1000, () => updates.push(now), {
    requestFrame() {},
    wakeChannel: { port1, port2: { postMessage() { check = port1.onmessage; } } },
    waitForDeadline(delay) {
      waits.push(delay);
      return new Promise(resolve => { release = resolve; });
    }
  });
  now = 1483;
  timers.find(timer => timer.at === now).run();
  assert.deepEqual(waits, [9]);
  assert.equal(check, undefined, '异步等候期间不往页面队列发轮询消息');

  now = 1498;
  release();
  await Promise.resolve();
  assert.deepEqual(updates, []);
  now = 1499;
  check();
  assert.deepEqual(updates, []);
  now = 1500;
  check();
  timers.find(timer => timer.at === now).run();
  assert.deepEqual(updates, [1500]);
});

test('同一条唤醒消息内读到到期时刻，不再往页面排一条消息', t => {
  let now = 1000, elapsed = 0, readsBeforeDue = 0, messages = 0;
  const timers = [], updates = [], port1 = {};
  t.mock.method(Date, 'now', () => {
    if (readsBeforeDue && --readsBeforeDue === 0) now = 1500;
    return now;
  });
  t.mock.method(performance, 'now', () => { elapsed += 0.05; return elapsed; });
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay }));
  startSimulationClock(() => 1000, () => updates.push(now), {
    requestFrame() {}, wakeChannel: { port1, port2: { postMessage() { messages++; } } }
  });

  now = 1499;
  timers.find(timer => timer.at === 1483).run();
  assert.equal(messages, 1, '时刻未到时应把控制权交回浏览器');
  assert.deepEqual(updates, []);
  readsBeforeDue = 3;
  port1.onmessage();
  assert.deepEqual(updates, [1500]);
  assert.equal(messages, 1, '短检查读到到期时刻后直接结算');
  timers.find(timer => timer.at === 1500).run();
  assert.deepEqual(updates, [1500]);
});

test('异步唤醒迟到时，最后一次前台显示回调仍能按期检查', async t => {
  let now = 1000, frame, check, release;
  const timers = [], updates = [], port1 = {};
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay }));
  startSimulationClock(() => 1000, () => updates.push(now), {
    requestFrame(run) { frame = run; },
    wakeChannel: { port1, port2: { postMessage() { check = port1.onmessage; } } },
    waitForDeadline: () => new Promise(resolve => { release = resolve; })
  });
  for (now of [1466, 1483]) timers.find(timer => timer.at === now).run();
  now = 1499;
  frame();
  assert.equal(typeof check, 'function');
  now = 1500;
  check();
  now = 1508;
  release();
  await Promise.resolve();
  now = 1516;
  timers.find(timer => timer.at === 1500).run();
  assert.deepEqual(updates, [1500]);
});

test('异步等待期间隐藏页面或回拨时钟时，只由实际到期的任务结算', async t => {
  let now = 1000, visible = true, release;
  const timers = [], updates = [], port1 = {};
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay }));
  startSimulationClock(() => 1000, () => updates.push(now), {
    requestFrame() {},
    visible: () => visible,
    wakeChannel: { port1, port2: { postMessage() { assert.fail('隐藏或尚远离到期时不应轮询'); } } },
    waitForDeadline: () => new Promise(resolve => { release = resolve; })
  });
  now = 1483;
  timers.find(timer => timer.at === now).run();
  visible = false;
  now = 1498;
  release();
  await Promise.resolve();
  now = 1500;
  timers.find(timer => timer.at === now).run();

  visible = true;
  now = 1983;
  timers.find(timer => timer.at === now).run();
  now = 1750;
  release();
  await Promise.resolve();
  timers.find(timer => timer.at === 2000).run();
  assert.deepEqual(updates, [1500]);
  now = 2005;
  timers.at(-1).run();
  assert.deepEqual(updates, [1500, 2005]);
});

test('页面长时间停发显示脉冲时，计时器继续结算且只保留一个待处理脉冲', t => {
  let now = 1000, tick = now;
  const timers = [], frames = [], steps = [];
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay }));
  startSimulationClock(() => tick, () => steps.push(tick += CONFIG.step), { requestFrame: run => frames.push(run) });
  while (true) {
    timers.sort((a, b) => a.at - b.at);
    const timer = timers.shift();
    if (timer.at > 3000) break;
    now = timer.at;
    timer.run();
  }
  assert.deepEqual(steps, [1500, 2000, 2500, 3000]);
  assert.equal(frames.length, 1);
  frames.shift()();
  assert.equal(steps.length, 4);
});

test('前台缺少到期前的显示脉冲时，提早预约的任务按期唤醒', t => {
  let now = 1000, visible = false, polls = 0;
  const timers = [], updates = [], frames = [];
  const wakeChannel = {
    port1: {},
    port2: { postMessage() {
      polls++;
      timers.push({ run: () => wakeChannel.port1.onmessage(), at: now + 1 });
    } },
  };
  t.mock.method(Date, 'now', () => now);
  t.mock.method(globalThis, 'setTimeout', (run, delay) => timers.push({ run, at: now + delay + 8 }));
  startSimulationClock(() => 1000, () => updates.push(now), {
    requestFrame: run => frames.push(run),
    wakeChannel,
    visible: () => visible,
  });
  function advance(until) {
    for (;;) {
      timers.sort((a, b) => a.at - b.at);
      if (timers[0].at > until) return;
      const timer = timers.shift();
      now = timer.at;
      timer.run();
    }
  }
  advance(1508);
  assert.deepEqual(updates, [1508]);
  assert.equal(polls, 0, '后台由常规计时器推进');
  visible = true;
  advance(2008);
  assert.deepEqual(updates, [1508, 2000]);
  assert.equal(frames.length, 1);
});

test('连续八步的在途投喂按提交顺序入海，每步只计算一次', async () => {
  const world = new World(start, root, { populate: false, ambient: false });
  const worker = new WorkerSimulation(), operations = [];
  let requests = 0;
  const client = new SimulationClient(() => localWorker(async message => {
    if (message.kind !== 'step') return;
    const index = requests++;
    const op = { id: crypto.randomUUID(), kind: 'food', actor: 'visitor', nick: '喂鱼', x: index, y: 0, ch: '*', color: '#ace123', t: message.base, cost: 1 };
    operations.push(client.atStepBoundary(() => {
      assert.equal(world.data.tick, message.base + CONFIG.step);
      assert(world.apply(op).ok);
      return op.id;
    }));
  }, worker));
  try {
    await client.advance(world, start + 8 * CONFIG.step);
    const ids = await Promise.all(operations);
    assert.equal(requests, 8);
    assert.equal(world.data.tick, start + 8 * CONFIG.step);
    for (const id of ids) assert(world.data.chars[id]);
    for (const id of ids.slice(0, -1)) assert.deepEqual(world.data.chars[id], worker.world.data.chars[id]);
  } finally { client.close(); }
});
test('新一步的游动从发起结算时计时，后台结束后接上已过去的时间', async t => {
  let now = 100;
  t.mock.method(performance, 'now', () => now);
  const world = new World(start, root, { populate: false });
  const client = new SimulationClient(() => localWorker(message => {
    if (message.kind === 'step') now += 10;
  }));
  let startedAt;
  const stop = subscribeSimulationChanges((target, patch) => {
    if (target === world && patch?.values.tick === start + CONFIG.step) startedAt = patch.motionStartedAt;
  });
  try {
    await client.advance(world, start + CONFIG.step);
    assert.equal(startedAt, performance.timeOrigin + 100);
    assert.equal(now, 110);
  } finally { stop(); client.close(); }
});

function localWorker(beforeReceive = () => {}, simulation = new WorkerSimulation()) {
  let closed = false;
  return {
    terminate() { closed = true; },
    postMessage(value) {
      const message = structuredClone(value);
      setImmediate(async () => {
        try {
          await beforeReceive(message);
          if (!closed) {
            const result = await simulation.receive(message);
            this.onmessage({ data: { result: structuredClone(result, { transfer: simulationBuffers(result?.patch) }) } });
          }
        }
        catch (error) { this.onmessage({ data: { error: error.message } }); }
      });
    }
  };
}

test('连续两次已核合流只更新热线程里变过的鱼元，保留旧字段、顺序和后续生态结果', async () => {
  const make = () => new World(start, root, { populate: false, ambient: false });
  const replica = make(), authority = make();
  const op = { id: crypto.randomUUID(), kind: 'food', actor: 'visitor', nick: '甲', x: 5, y: 0, ch: '鱼', color: '#ace123', t: start, cost: 1 };
  for (const world of [replica, authority]) {
    world.attachArchives(new ArchiveStore());
    assert.ok(world.apply(op).ok);
    world.data.chars[op.id].former = { words: ['旧记录'] };
  }
  const workers = [], sent = [], cold = new SimulationClient(() => localWorker());
  const client = new SimulationClient(() => {
    const simulation = new WorkerSimulation();
    workers.push(simulation);
    return localWorker(message => sent.push(message), simulation);
  });
  try {
    await client.prepareAgreed(replica, () => true);
    const revisionAtHello = worldRevision(replica);
    const hello = authority.serialize();
    hello.chars[op.id].ecoGraceAt = start + 500;
    replica.data.chars[op.id].ecoGraceAt = start + 1000;
    const unchanged = { ...op, id: crypto.randomUUID(), t: start };
    assert.ok(replica.apply(unchanged).ok);
    assert.ok(authority.apply(unchanged).ok);
    const unchangedRow = replica.data.chars[unchanged.id], changedRow = replica.data.chars[op.id];
    hello.chars[unchanged.id] = authority.data.chars[unchanged.id];
    hello.ops[unchanged.id] = authority.data.ops[unchanged.id];
    // A locally winning claim can still take the earlier grace time from its
    // peer. An equal new foreground operation remains in the client's input queue.
    const joined = replica.merge(hello, {}, undefined, 'join');
    assert.deepEqual([...joined.chars], [op.id]);
    assert.equal(replica.data.chars[unchanged.id], unchangedRow, '已确认相同的本地鱼元不复制');
    assert.notEqual(replica.data.chars[op.id], changedRow, '补齐保护时刻须生成独立记录');
    assert.equal(changedRow.ecoGraceAt, start + 1000);
    await client.followVerifiedReplica(replica, start, revisionAtHello, joined, () => true);
    assert.equal(workers.length, 1);
    assert.equal(JSON.stringify(workers[0].world.data.chars), JSON.stringify(replica.data.chars));
    for (let n = 1; n <= 2; n++) {
      const prior = replica.data.tick, revision = worldRevision(replica);
      const input = { ...op, id: crypto.randomUUID(), t: prior };
      assert.ok(authority.apply(input).ok);
      const incoming = { ...authority.serialize(), chars: { [input.id]: authority.data.chars[input.id] }, tick: prior + CONFIG.step };
      const changes = replica.merge(incoming, {}, 'replica', true);
      assert.deepEqual([...changes.chars], [input.id]);
      sent.length = 0;
      await client.followVerifiedReplica(replica, prior, revision, changes, () => true);
      assert.ok(sent.find(message => message.kind === 'open').rebase);
      assert.deepEqual(sent.flatMap(message => (message.rows || []).filter(row => row[0] === 'chars').map(row => row[1])), [input.id]);
      assert.ok(sent.every(message => message.kind !== 'step'));
      assert.equal(workers.length, 1);
      assert.equal(JSON.stringify(workers[0].world.data.chars), JSON.stringify(replica.data.chars));
    }
    const copy = make();
    copy.data = replica.serialize();
    copy.attachArchives(new ArchiveStore());
    for (let n = 0; n < 3; n++) {
      const results = await Promise.all([[client, replica], [cold, copy]].map(async ([sim, world]) =>
        sim.advanceAgreed(world, world.data.tick + CONFIG.step, () => true, await sim.prepareAgreed(world, () => true))));
      assert.equal(results[0].changesDigest, results[1].changesDigest);
      assert.equal(JSON.stringify(replica.data), JSON.stringify(copy.data));
    }
    const revision = worldRevision(replica), prior = replica.data.tick;
    worldEdited(replica);
    await client.followVerifiedReplica(replica, prior - CONFIG.step, revision, { chars: new Set() }, () => true);
    assert.equal(workers.length, 1);
    await client.prepareAgreed(replica, () => true);
    assert.equal(workers.length, 2);
    assert.equal(sent.findLast(message => message.kind === 'open').rebase, undefined);
  } finally { client.close(); cold.close(); }
});

test('已装完的旧基准遇到连续副本时只补变过的鱼元，旧约定仍然失效', async () => {
  const make = () => new World(start, root, { populate: false, ambient: false });
  const replica = make(), authority = make();
  for (const world of [replica, authority]) world.attachArchives(new ArchiveStore());
  const food = { id: crypto.randomUUID(), kind: 'food', actor: 'visitor', nick: '甲', x: 5, y: 0, ch: '鱼', color: '#ace123', t: start, cost: 1 };
  for (const world of [replica, authority]) assert.ok(world.apply(food).ok);
  const enteredReady = Promise.withResolvers(), releaseReady = Promise.withResolvers();
  const sent = [], worker = new WorkerSimulation();
  const client = new SimulationClient(() => localWorker(async message => {
    sent.push(message);
    if (message.kind === 'ready') {
      enteredReady.resolve();
      await releaseReady.promise;
    }
  }, worker));
  const cold = new SimulationClient(() => localWorker());
  try {
    const preparing = client.prepareAgreed(replica, () => true);
    await enteredReady.promise;
    const nextFood = { ...food, id: crypto.randomUUID(), x: food.x + 1 };
    assert.ok(authority.apply(nextFood).ok);
    const priorTick = replica.data.tick, priorRevision = worldRevision(replica);
    const delta = { ...authority.serialize(), chars: { [nextFood.id]: authority.data.chars[nextFood.id] }, tick: priorTick + CONFIG.step };
    const changes = replica.merge(delta, {}, 'replica', true);
    sent.length = 0;
    const localFood = { ...food, id: crypto.randomUUID(), x: food.x + 2 };
    assert.ok(replica.apply(localFood).ok);
    const following = client.followVerifiedReplica(replica, priorTick, priorRevision, changes, () => true);
    const lateFood = { ...food, id: crypto.randomUUID(), x: food.x + 3 };
    assert.ok(replica.apply(lateFood).ok);
    releaseReady.resolve();
    assert.equal(await preparing, null, '旧基准不能继续提交这一步');
    await following;
    assert.equal(sent.find(message => message.kind === 'open')?.rebase?.base, priorTick);
    assert.deepEqual(sent.flatMap(message => message.rows || []).filter(row => row[0] === 'chars').map(row => row[1]),
      [nextFood.id, localFood.id, lateFood.id]);
    assert.deepEqual(Object.keys(worker.world.data.chars), Object.keys(replica.data.chars));

    const fresh = make();
    fresh.data = replica.serialize();
    fresh.attachArchives(new ArchiveStore());
    const results = await Promise.all([[client, replica], [cold, fresh]].map(async ([simulation, world]) =>
      simulation.advanceAgreed(world, world.data.tick + CONFIG.step, () => true, await simulation.prepareAgreed(world, () => true))));
    assert.equal(results[0].changesDigest, results[1].changesDigest);
    assert.equal(JSON.stringify(replica.data), JSON.stringify(fresh.data));
  } finally { releaseReady.resolve(); client.close(); cold.close(); }
});

test('旧伙伴线程只复用逐页一致的鱼元，补齐换序、增删和未知字段，过期检查点重装', async () => {
  const world = new World(start, root, { populate: false, ambient: false });
  const store = new ArchiveStore();
  world.attachArchives(store);
  const make = id => ({ id, payer: 'a', kind: 'burn', entity: '', x: 1, y: 1, path: [], created: start, old: { nested: [id] } });
  const ids = Array.from({ length: 300 }, (_,i) => 'c' + i);
  world.data.chars = Object.fromEntries(ids.map(id => [id, make(id)]));
  const simulations = [], opens = [], sent = [];
  const client = new SimulationClient(() => {
    const worker = new WorkerSimulation();
    simulations.push(worker);
    return localWorker(message => {
      if (message.kind === 'open') opens.push(message);
      if (message.kind === 'rows') for (const [field, id] of message.rows) if (field === 'chars') sent.push(id);
    }, worker);
  });
  try {
    await client.prepareAgreed(world, () => true);
    await client.checkRetained(world);
    // The middle page is unchanged but now comes first. A revised legacy field
    // and a removed/replaced record require sending the two other pages.
    const reordered = [...ids.slice(128, 256), ...ids.slice(0,128), ...ids.slice(256, 299), 'new'];
    worldEdited(world);
    world.data.chars = Object.fromEntries(reordered.map(id => [id, world.data.chars[id] || make(id)]));
    world.data.chars.c3.old.nested.push('变更');
    const before = sent.length;
    const cut = await orderedCheckpoint(world, store);
    await client.prepareAgreed(world, () => true, cut.characterPages);
    assert.equal(simulations.length, 1);
    assert.equal(opens.at(-1).characters[0], 1);
    assert.deepEqual(sent.slice(before), reordered.slice(128));
    assert.equal(JSON.stringify(simulations[0].world.data.chars), JSON.stringify(world.data.chars));

    await client.checkRetained(world);
    worldEdited(world);
    const stale = await orderedCheckpoint(world, store);
    applyInputRows(world, [['chars', 'added', make('added')]]);
    await client.prepareAgreed(world, () => true, stale.characterPages);
    assert.equal(simulations.length, 2);
    assert.equal(opens.at(-1).characters, undefined);
    assert.equal(JSON.stringify(simulations[1].world.data.chars), JSON.stringify(world.data.chars));
  } finally { client.close(); }
});

test('尚未在本机计算过的伙伴提前装鱼元，沿途普通同步继续提交，到共同点只补差异', async () => {
  const world = new World(start, root, { populate: false, ambient: false });
  const store = new ArchiveStore();
  world.attachArchives(store);
  const ids = Array.from({length:640},(_,i)=>'id' + i);
  for (const id of ids) world.data.chars[id] = { id, kind:'burn', entity:'', created:start, path:[] };
  let inSeed = true, changed = false, steps = 0;
  const loads = [], workers = [];
  const client = new SimulationClient(() => {
    const worker = new WorkerSimulation();
    workers.push(worker);
    return localWorker(message => {
      if (message.kind === 'open') loads.push(message);
      if (message.kind === 'step') steps++;
      if (inSeed && message.kind === 'rows' && !changed) {
        changed = true;
        worldEdited(world);
        world.data.tick += CONFIG.step;
        world.data.chars[ids[0]] = { ...world.data.chars[ids[0]], olderField: 1 };
      }
    },worker);
  });
  try {
    await client.checkRetained(world);
    inSeed = false;
    assert.equal(changed,true);
    assert.equal(client.owner,null);
    assert.equal(client.hasSavedCharacters(world),true);
    const cut = await orderedCheckpoint(world,store);
    assert.ok(await client.prepareAgreed(world,()=>true,cut.characterPages));
    assert.equal(workers.length,1);
    assert.equal(steps,0);
    assert.deepEqual(loads.at(-1).characters[0],ids.slice(0,128));
    assert.deepEqual(loads.at(-1).characters.slice(1),[1,2,3,4]);
    assert.equal(JSON.stringify(workers[0].world.data.chars),JSON.stringify(world.data.chars));
  } finally { client.close(); }
});

test('靠前两条鱼元被移除导致各页整体移位，逐页验证真实目标顺序只重送实际改写的一页', async () => {
  const world = new World(start, root, {populate:false,ambient:false}), store = new ArchiveStore();
  world.attachArchives(store);
  const ids = Array.from({length:800},(_,i)=>'x' + i);
  for (const id of ids) world.data.chars[id] = { id,kind:'burn',entity:'',created:start,path:[] };
  const worker = new WorkerSimulation(), sent = [];
  let checking = false;
  const client = new SimulationClient(()=>localWorker(message => {
    if (checking && message.kind === 'rows') for (const [field,id] of message.rows) if (field === 'chars') sent.push(id);
  },worker));
  try {
    await client.checkRetained(world);
    worldEdited(world);
    delete world.data.chars[ids[0]]; delete world.data.chars[ids[5]];
    world.data.chars[ids[131]].former = { phase:1 };
    checking = true;
    const cut = await orderedCheckpoint(world,store);
    const handle = await client.prepareAgreed(world,()=>true,cut.characterPages);
    assert.ok(handle);
    assert.deepEqual(sent,Object.keys(world.data.chars).slice(128,256));
    assert.equal(JSON.stringify(worker.world.data.chars),JSON.stringify(world.data.chars));
  } finally { client.close(); }
});

test('已预装的鱼元继续上报真实下落，未知历史字段参与页面证明', async () => {
  const worlds = [new World(start,root,{populate:false,ambient:false}),new World(start,root,{populate:false,ambient:false})];
  const id = crypto.randomUUID();
  const food = { id,kind:'food',actor:'visitor',nick:'甲',x:5,y:0,ch:'鱼',color:'#ace123',t:start,cost:1 };
  for (const world of worlds) {
    world.attachArchives(new ArchiveStore());
    assert.equal(world.apply(food).ok,true);
    world.data.chars[id].legacy = { ['旧\n栏']: ['$', '"', null, true] };
  }
  const clients = worlds.map(()=>new SimulationClient(()=>localWorker()));
  try {
    await clients[0].checkRetained(worlds[0]);
    const cut = await orderedCheckpoint(worlds[0],worlds[0].archives);
    for (let i=1;i<=4;i++) {
      const outputs = await Promise.all(clients.map(async (client,n) => {
        const world = worlds[n], handle = await client.prepareAgreed(world,()=>true,n===0 && i===1 ? cut.characterPages : undefined);
        return client.advanceAgreed(world,start+i*CONFIG.step,()=>true,handle);
      }));
      assert.equal(outputs[0].changesDigest,outputs[1].changesDigest);
      assert.equal(JSON.stringify(worlds[0].data),JSON.stringify(worlds[1].data));
    }
    assert.ok(worlds[0].data.chars[id].y + worlds[0].data.chars[id].fall > 0);
  } finally { for (const client of clients) client.close(); }
});

test('同一权威基准中食物位置和下落实时量散在每页，只补送路径等其他内容真正不同的页', async () => {
  const world = new World(start,root,{populate:false,ambient:false}), store = new ArchiveStore();
  world.attachArchives(store);
  const ids = Array.from({length:512},(_,index)=>'food' + index);
  for (const [i,id] of ids.entries()) world.data.chars[id] = {
    id,kind:'food',entity:'',x:i,y:2,moveAt:start,fall:0.2,path:[],old:{unknown:i}
  };
  const worker = new WorkerSimulation(), sent = [];
  let loading = false;
  const client = new SimulationClient(()=>localWorker(message=>{
    if (loading && message.kind === 'rows') for (const [field,id] of message.rows) if (field === 'chars') sent.push(id);
  },worker));
  try {
    await client.checkRetained(world);
    worldEdited(world);
    for (const [i,id] of ids.entries()) {
      const cell = world.data.chars[id];
      cell.y++; cell.moveAt+=500; cell.fall=0; cell.x++;
      if (i%2===0) delete cell.fall;
    }
    world.data.chars[ids[134]].old.unknown++;
    world.data.chars[ids[204]].path.push({reason:'eat',target:'some fish',t:start});
    loading = true;
    const cut = await orderedCheckpoint(world,store);
    const handle = await client.prepareAgreed(world,()=>true,cut.characterPages);
    assert.ok(handle);
    assert.deepEqual(sent,ids.slice(128,256));
    assert.equal(JSON.stringify(worker.world.data.chars),JSON.stringify(world.data.chars));
  } finally { client.close(); }
});

test('确认输入只装载基准，到点双方各提交一个相同的生态步，过期约定无法再用', async () => {
  const makeWorld = () => new World(start, root, { populate: false, ambient: false });
  const worlds = [makeWorld(), makeWorld()];
  const requested = [];
  const clients = worlds.map(() => new SimulationClient(() => localWorker(message => {
    if (message.kind === 'step') requested.push(message.base);
  })));
  try {
    const ready = await Promise.all(clients.map((client, i) => client.prepareAgreed(worlds[i], () => true)));
    assert.deepEqual(requested, []);
    assert.equal(await clients[0].advanceAgreed(worlds[0], start + 2 * CONFIG.step, () => true, ready[0]), null);
    const advance = (i, time, base) => clients[i].advanceAgreed(worlds[i], time, () => true, base);
    const next = start + CONFIG.step;
    const result = await Promise.all(ready.map((base, i) => advance(i, next, base)));
    assert.deepEqual(requested, [start, start]);
    assert.equal(result[0].tick, next);
    assert.match(result[0].changesDigest, /^[0-9a-f]{64}$/);
    assert.equal(result[0].changesDigest, result[1].changesDigest);
    assert.deepEqual(worlds[0].serialize(), worlds[1].serialize());
    assert.equal(await advance(0, next, ready[0]), null);
    const stale = await clients[0].prepareAgreed(worlds[0], () => true);
    worldEdited(worlds[0]);
    assert.equal(await advance(0, next + CONFIG.step, stale), null);
    assert.equal(worlds[0].data.tick, next);
  } finally { for (const client of clients) client.close(); }
});

test('按实际鱼逐步确认结果，老线程保留已经离开的鱼的序号也能接入同一海洋', async () => {
  const worlds = [new World(start, root), new World(start, root)];
  worlds[1].data = structuredClone(worlds[0].data);
  const id = Object.keys(worlds[0].data.fishes)[0], gone = '已离开的鱼';
  const fishes = worlds[0].data.fishes;
  worlds[0].data.fishes = { [gone]: { ...fishes[id], id: gone }, ...fishes };
  const workers = worlds.map(() => new WorkerSimulation());
  const clients = workers.map(worker => new SimulationClient(() => localWorker(undefined, worker)));
  try {
    await clients[0].open(worlds[0], () => true);
    delete worlds[0].data.fishes[gone];
    workers[0].receive({ kind: 'restore', rows: [['fishes', gone, undefined]] });
    for (let i = 1; i <= 4; i++) {
      if (i === 4) workers[1].world.data.fishes[id].name = '同一步出现不同鱼名';
      const results = await Promise.all(clients.map(async (client, side) => {
        const world = worlds[side], ready = await client.prepareAgreed(world, () => true);
        return client.advanceAgreed(world, start + i * CONFIG.step, () => true, ready);
      }));
      assert.notEqual(clients[0].knownFish.indexOf(id), clients[1].knownFish.indexOf(id));
      if (i === 4) assert.notEqual(results[0].changesDigest, results[1].changesDigest);
      else {
        assert.equal(results[0].changesDigest, results[1].changesDigest);
        assert.deepEqual(worlds[0].serialize(), worlds[1].serialize());
      }
    }
  } finally { for (const client of clients) client.close(); }
});

test('同一基准同时归并伙伴历史和参与者顺序，旧约定失效、已有线程无需重装', async () => {
  const world = new World(start, root);
  setParticipantName(world, 'first', '甲');
  setParticipantName(world, 'second', '乙');
  const worker = new WorkerSimulation(), requests = [];
  const client = new SimulationClient(() => localWorker(msg => requests.push(msg.kind), worker));
  const replica = new World(start, root);
  const cold = new SimulationClient(() => localWorker());
  try {
    await client.advance(world, start + CONFIG.step);
    const old = await client.prepareAgreed(world, () => true);
    const [a,b] = Object.keys(world.data.fishes).sort();
    const bond = { a, b, seconds: 42, at: world.data.tick, lastNear: world.data.tick, run: 8 };
    const participants = Object.fromEntries(Object.entries(world.data.participants).reverse());
    client.installCheckedHistory(world, { participants, life: { ...world.data.life, bonds: { ...world.data.life.bonds, [a + '|' + b]: bond } } });
    const tick = world.data.tick + CONFIG.step;
    assert.equal(await client.advanceAgreed(world, tick, () => true, old), null);
    replica.data = structuredClone(world.data);
    const results = await Promise.all([[client, world], [cold, replica]].map(async ([c,w]) => {
      const base = await c.prepareAgreed(w, () => true);
      return c.advanceAgreed(w, tick, () => true, base);
    }));
    assert.equal(requests.filter(kind => kind === 'open').length, 1);
    assert.equal(requests.filter(kind => kind === 'history').length, 1);
    assert.deepEqual(Object.keys(worker.world.data.participants), Object.keys(participants));
    assert.equal(results[0].changesDigest, results[1].changesDigest);
    assert.deepEqual(world.serialize(), replica.serialize());
  } finally { client.close(); cold.close(); }
});

test('半秒结算把接触顺序完整交给页面，包括仍保留的旧配对', async () => {
  const world = new World(start, root, { populate: false, ambient: false });
  for (let i = 0; i < 4; i++) {
    const id = `00000000-0000-4000-8000-00000000000${i}`;
    const cells = [0, 1, 2].map(x => ({ x, y: 0, ch: 'Q', color: '#acaabc' }));
    assert(world.apply({ id, kind: 'fish', gender: i % 2 ? 'female' : 'male', actor: id, nick: '鱼',
      t: start, cost: 3, x: 20 + 20 * Math.floor(i / 2) + 3 * (i % 2), y: 20, cells }).ok);
  }
  updateContacts(world, start, world.fishGroups(), world.sceneryMap());
  const expected = Object.keys(world.data.contacts);
  assert.equal(expected.length, 2);
  world.data.contacts = Object.fromEntries(Object.entries(world.data.contacts).reverse());
  const worker = new WorkerSimulation(), client = new SimulationClient(() => localWorker(undefined, worker));
  try {
    // Use the normal contact decision while keeping the four bodies in place.
    await client.open(world, () => true);
    worker.world.step = now => {
      updateContacts(worker.world, now, worker.world.fishGroups(), worker.world.sceneryMap());
      worker.world.data.tick = now;
    };
    await client.advance(world, start + CONFIG.step);
    assert.deepEqual(Object.keys(world.data.contacts), expected);
    assert.deepEqual(world.data.contacts, worker.world.data.contacts);
  } finally { client.close(); }
});

test('追赶中在第一步交接真实归档，保留鱼的最后一餐并清除线程里的旧热行', async () => {
  const world = new World(start, root), store = new ArchiveStore(), worker = new WorkerSimulation();
  world.attachArchives(store);
  const fish = Object.keys(world.data.fishes)[0], at = start - 3600000;
  const records = Object.fromEntries(ARCHIVE_FIELDS.map(field => [field, {}]));
  records.chars.history = world.data.chars.history = { id: 'history', kind: 'burn', wild: { source: 'floor:1' },
    path: [{ reason: 'eat', target: fish, t: at }] };
  records.ops.edit = world.data.ops.edit = { id: 'edit', kind: 'sceneEdit', cell: 'history' };
  records.chats.old = { id: 'old', body: { t: at, roots: [root] } };
  delete world.data.chats;
  const chunk = await encodeArchive(records, world.data.roots);
  const issued = Promise.withResolvers(), resume = Promise.withResolvers();
  const client = new SimulationClient(() => localWorker(async message => {
    if (message.kind === 'step' && message.base === start) { issued.resolve(); await resume.promise; }
  }, worker));
  try {
    const run = client.advance(world, start + 20 * CONFIG.step);
    await issued.promise;
    const targets = new Set();
    await store.ingest(chunk, chooseClaim, targets);
    world.data.archives.chunks[chunk.manifest.id] = chunk.manifest;
    const compact = await prepareCompaction(world, store);
    let cut;
    const committed = client.archiveAtStepBoundary(world, () => {
      cut = world.data.tick;
      return { removed: compact(), meals: Array.from(targets, id => [id, store.summary.lastMeals.get(id), store.summary.grassMeals.has(id)]) };
    });
    assert(world.data.chars.history);
    resume.resolve();
    await committed;
    await run;
    assert.equal(cut, start + CONFIG.step);
    assert.equal(world.data.tick, start + 20 * CONFIG.step);
    for (const copy of [world, worker.world]) {
      assert.equal(copy.data.chars.history, undefined);
      assert.equal(copy.data.ops.edit, undefined);
      assert.equal(copy.archives.summary.lastMeals.get(fish), at);
      assert(copy.archives.summary.grassMeals.has(fish));
    }
    assert.equal(await store.get('chars', 'history').then(c => c.path[0].target), fish);
  } finally { resume.resolve(); client.close(); }
});

test('本地归档等待期间远端接手同一餐，下一步清除线程刚读到的旧进食记录', async () => {
  const world = new World(start, root, { populate: false, ambient: false });
  const worker = new WorkerSimulation(), client = new SimulationClient(() => localWorker(undefined, worker));
  const reading = Promise.withResolvers(), resume = Promise.withResolvers();
  async function meal(target, t) {
    const records = Object.fromEntries(ARCHIVE_FIELDS.map(field => [field, {}]));
    records.chars.history = { id: 'history', kind: 'burn', wild: { source: 'floor:1' }, path: [{ reason: 'eat', target, t }] };
    return encodeArchive(records, world.data.roots);
  }
  const initial = await meal('A', start - 1), remote = await meal('B', start - 2), local = await meal('C', start - 3);
  const store = new ArchiveStore({ load: async () => {
    store.load = () => initial.encoded;
    reading.resolve();
    await resume.promise;
    return initial.encoded;
  } });
  world.attachArchives(store);
  try {
    await store.ingest(initial, chooseClaim);
    await client.advance(world, start + CONFIG.step);
    store.cache.clear();
    store.packs.clear();
    world.data.chars.history = local.raw.records.chars.history;
    const targets = new Set();
    const pending = store.ingest(local, chooseClaim, targets);
    await reading.promise;
    await store.ingest(remote, chooseClaim);
    worldEdited(world);
    await client.advance(world, start + 2 * CONFIG.step);
    assert.deepEqual([...worker.archive.summary.grassMeals], ['B']);
    resume.resolve();
    await pending;
    const compact = await prepareCompaction(world, store);
    await client.archiveAtStepBoundary(world, () => ({
      removed: compact(), meals: Array.from(targets, id => [id, store.summary.lastMeals.get(id), store.summary.grassMeals.has(id)])
    }));
    await client.advance(world, start + 3 * CONFIG.step);
    for (const summary of [store.summary, worker.archive.summary]) {
      assert.deepEqual([...summary.grassMeals], ['C']);
      assert.deepEqual([...summary.lastMeals], [['C', start - 3]]);
    }
  } finally { resume.resolve(); client.close(); }
});

test('后台模拟与同种子的前台基线逐步一致，已结束历史和创建凭据不进入线程', async () => {
  const a = new World(start, root), b = new World(start, root);
  for (const w of [a, b]) w.data.breeding.ended = { status: 'cancelled', at: start, id: 'ended' };
  const messages = [];
  const client = new SimulationClient(() => localWorker(message => {
    messages.push(message.kind);
    for (const [field, id, row] of message.rows || []) {
      assert(!(field === 'breeding' && id === 'ended'));
      assert(!(field === 'ops' && row.kind === 'fish'));
    }
  }));
  const stop = subscribeSimulationChanges((world, patch) => {
    if (world === b && patch) assert(!patch.tables.breeding?.set.some(([id]) => id === 'ended'));
  });
  try {
    for (let n = 1; n <= 35; n++) {
      a.step(start + n * CONFIG.step);
      await client.advance(b, start + n * CONFIG.step);
      assert.deepEqual(b.serialize(), a.serialize(), '第 ' + n + ' 步世界不同');
    }
    assert.equal(messages.filter(kind => kind === 'open').length, 1);
    assert.equal(messages.filter(kind => kind === 'step').length, 35);
  } finally { stop(); client.close(); }
});

test('玩家操作使正在计算的旧步骤失效，重算后保持操作和世界状态', async () => {
  const a = new World(start, root), b = new World(start, root);
  for (const world of [a, b]) world.data.life.at = start - 1000;
  let signal, resume;
  const gate = new Promise(resolve => { resume = resolve; });
  const issued = new Promise(resolve => { signal = resolve; });
  const commands = [];
  const client = new SimulationClient(() => localWorker(async message => {
    commands.push(message.kind);
    if (message.kind === 'step') { signal(); await gate; }
  }));
  try {
    const pending = client.advance(b, start + CONFIG.step);
    await issued;
    const op = { id: crypto.randomUUID(), kind: 'food', actor: 'feed', nick: '玩家', x: 35, y: 0, ch: '*', color: '#ace123', t: start, cost: 1 };
    for (const w of [a, b]) assert(w.apply(op).ok);
    resume();
    await pending;
    assert.equal(b.data.tick, start);
    a.step(start + CONFIG.step);
    await client.advance(b, start + CONFIG.step);
    assert.deepEqual(b.serialize(), a.serialize());
    assert(commands.includes('restore'));
    assert.equal(commands.filter(kind => kind === 'open').length, 1);
  } finally { resume(); client.close(); }
});

test('后台只发送变化的鱼记录与当日行程，订阅者收到完整记录和有序鱼生关系', async () => {
  const expected = new World(start, root, { populate: false });
  const fishes = [1, 2, 3, 4].map(i => `10000000-0000-4000-8000-00000000000${i}`);
  for (const [i, id] of fishes.entries()) {
    const cells = Array.from({ length: 3 }, (_, x) => ({ x, y: 0, ch: 'Q', color: '#ace123' }));
    assert(expected.apply({ id, cells, actor: id, nick: '玩家', t: start, cost: 3, x: 20 + i * 5, y: 10, kind: 'fish' }).ok);
    expected.data.travel[id] = { since: start, days: { '2025-06-14': 41 } };
  }
  expected.data.life.at = start - 1000;
  const [a, b, c, d] = fishes;
  expected.data.life.bonds[`${c}|${d}`] = { run: 12, a: c, b: d, seconds: 12, at: start, lastNear: start };
  expected.data.life.bonds[`${a}|${d}`] = { a, b: d, seconds: 9, at: start, lastNear: start, run: 9 };
  const world = new World(start, root, { populate: false });
  world.data = expected.serialize();
  const sent = [], before = [], after = [];
  class ObservedWorker extends WorkerSimulation {
    receive(message) {
      const reply = super.receive(message);
      if (reply?.patch) sent.push(structuredClone(reply.patch));
      return reply;
    }
  }
  const client = new SimulationClient(() => localWorker(undefined, new ObservedWorker()));
  const stopBefore = subscribeBeforeSimulationPatch((target, patch) => {
    if (target === world) before.push({ tick: world.data.tick, life: world.data.life, patch });
  });
  const stopAfter = subscribeSimulationChanges((target, patch) => { if (target === world && patch) after.push(patch); });
  try {
    for (let i = 1; i <= 8; i++) {
      const now = start + i * CONFIG.step;
      const previous = world.data.life;
      expected.step(now);
      await client.advance(world, now);
      assert.deepEqual(world.serialize(), expected.serialize());
      assert.deepEqual(Object.keys(world.data.life.bonds), Object.keys(expected.data.life.bonds));
      for (const key of Object.keys(expected.data.life.bonds)) {
        assert.deepEqual(Object.keys(world.data.life.bonds[key]), Object.keys(expected.data.life.bonds[key]));
      }
      assert.equal(before.at(-1).tick, now - CONFIG.step);
      assert.equal(before.at(-1).life, previous);
      assert.equal(before.at(-1).patch, after.at(-1));
      for (const [id, fish] of after.at(-1).tables.fishes.set) assert.deepEqual(fish, world.data.fishes[id]);
    }
    for (const change of sent) for (const row of change.tables.fishes.set) {
      if (!Array.isArray(row)) { assert(change.tables.fishes.motion instanceof Float64Array); continue; }
      const [, fields] = row;
      assert.equal(Object.hasOwn(fields, 'actor'), false);
      assert.equal(Object.hasOwn(fields, 'id'), false);
    }
    const trips = sent.map(change => change.tables.travel).filter(Boolean);
    assert(trips.some(trip => trip.distances instanceof Float64Array && trip.distances.length > 0));
    for (const trip of trips) for (const row of trip.set) {
      if (typeof row === 'number') { assert.equal(trip.day, '2025-06-15'); continue; }
      const [, fields, , days] = row;
      if (typeof fields === 'string') assert.equal(fields, '2025-06-15');
      else {
        assert.equal(Object.hasOwn(fields, 'since'), false);
        assert.equal(Object.hasOwn(days[0], '2025-06-14'), false);
      }
    }
    const life = sent.find(change => change.life?.bonds);
    assert(life);
    assert.equal(Object.hasOwn(life.values, 'life'), false);
    assert(after.some(patch => patch.values.life?.bonds[`${a}|${b}`]));
  } finally { stopBefore(); stopAfter(); client.close(); }
});

test('初始化和推进期间频繁改名继续使用同一线程，下一次自然沉积取最新昵称', async () => {
  const w = new World(start, root, { populate: false, ambient: false });
  const op = { id: crypto.randomUUID(), kind: 'food', actor: 'visitor', nick: '旧名', x: 35, y: 0, ch: '*', color: '#ace123', t: start, cost: 1 };
  assert(w.apply(op).ok);
  Object.assign(w.data.chars[op.id], { y: w.floorAt(35) - 1, born: start - CONFIG.foodLife + CONFIG.step * 2 });
  const commands = [];
  const client = new SimulationClient(() => localWorker(message => {
    commands.push(message.kind);
    if (message.kind === 'ready') setParticipantName(w, op.actor, '初次连接');
    if (message.kind === 'step' && message.base === start) {
      assert(w.apply({ kind: 'earn', id: 'visitor:hour:1', serial: 1, actor: 'visitor', t: start, cost: 0 }).ok);
      assert(w.addChat({ kind: 'chat', actor: 'visitor', id: crypto.randomUUID(), body: { nick: '来客', roots: [root], t: start, text: '大家好' } }).ok);
      for (const nick of ['昵称甲', '昵称乙', '最后昵称']) setParticipantName(w, op.actor, nick);
    }
  }));
  try {
    await client.advance(w, start + 2 * CONFIG.step);
    assert.equal(w.data.tick, start + 2 * CONFIG.step);
    assert.equal(commands.filter(kind => kind === 'open').length, 1);
    assert.equal(w.data.scenes[w.data.chars[op.id].entity].nick, '最后昵称');
    assert.equal(w.wallet('visitor'), CONFIG.initial);
    assert.equal(Object.keys(w.data.chats).length, 1);
    assert.equal(setParticipantName(w, op.actor, '最后昵称'), false);
  } finally { client.close(); }
});

test('同一批前台变更公布所有人，重复更新同一个人只计算一次新增', () => {
  const world = new World(start, root, { populate: false });
  world.data.participants.c = '已有';
  const updates = [];
  const stop = subscribeSimulationChanges((w, patch) => { if (w === world) updates.push(patch); });
  try {
    applyInputRows(world, [['participants', 'a', '甲'], ['participants', 'b', '乙'], ['participants', 'a', '新甲'], ['participants', 'c', '新丙']]);
    const { set, addedCount } = updates[0].tables.participants;
    assert.deepEqual(set, [['a', '新甲'], ['b', '乙'], ['c', '新丙']]);
    assert.equal(addedCount, 2);
    assert.deepEqual(Object.fromEntries(set), world.data.participants);
  } finally { stop(); }
});

test('投喂使用单格候选并保留穿越边界的占用、重复投放和鱼元扣费规则', async () => {
  const w = new World(start, root, { populate: false, ambient: false });
  const cell = { kind: 'fish', entity: 'f', x: 1, y: -1 };
  w.data.fishes.f = { x: 0, y: 1, facing: -1 };
  w.data.chars.eye = cell;
  const food = { id: crypto.randomUUID(), kind: 'food', actor: 'visitor', nick: '玩家', x: CONFIG.width - 1, y: 0, ch: '*', color: '#ace123', t: start, cost: 1 };
  w.sceneryMap = w.fishMap = () => assert.fail('单格投喂不应构造全世界占用图');
  assert.equal(w.apply(food).ok, false);
  w.surfaceCandidates = x => x === CONFIG.width - 1 ? [cell] : [];
  assert.equal(w.apply(food).ok, false);
  food.x = 10;
  assert.equal(w.wallet('visitor'), CONFIG.initial);
  const updates = [];
  const stop = subscribeSimulationChanges((world, patch) => { if (world === w) updates.push(patch); });
  try {
    assert(w.apply(food).ok);
    assert(w.apply(food).duplicate);
    assert(w.apply({ ...food, id: crypto.randomUUID() }).ok);
    assert.equal(w.wallet('visitor'), CONFIG.initial - 2);
    assert.deepEqual(updates.map(patch => patch.tables.ops.addedCount), [1, 1]);
  } finally { stop(); }
});

test('后台接替先安置重叠鱼，再移动，并传回同一份几何修复结果', async () => {
  const a = new World(start, root), b = new World(start, root);
  for (const w of [a, b]) {
    const [first, second] = Object.values(w.data.fishes);
    Object.assign(second, { x: first.x, y: first.y });
  }
  const expected = a.reconcileGeometry(start + CONFIG.step);
  assert(expected.fishMoved > 0);
  a.step(start + CONFIG.step);
  const client = new SimulationClient(() => localWorker());
  try {
    let repaired;
    await client.advance(b, start + CONFIG.step, () => true, { geometry: true, done: result => { repaired = result; } });
    assert.deepEqual(repaired, expected);
    assert.deepEqual(b.serialize(), a.serialize());
  } finally { client.close(); }
});

test('合流修复与补算重叠时，伙伴依次接受每一个确认鱼位', async () => {
  const owner = new World(start, root, { populate: false });
  const [first, second] = ['00000000-0000-4000-8000-000000000001', '00000000-0000-4000-8000-000000000002'];
  for (const [id, x] of [[first, 30], [second, 34]]) {
    const cells = [0, 1].map(x => ({ x, y: 0, ch: 'o', color: '#acaabc' }));
    assert(owner.apply({ id, actor: id, cells, t: start, cost: 2, x, y: 20, kind: 'fish' }).ok);
  }
  owner.data.fishes[second].x = 30;
  // A restored or newly merged fish may already have a more recent pose than the world clock.
  owner.data.fishes[second].posAt = start + CONFIG.step * 2;
  const follower = new World(start, root, { populate: false });
  follower.merge(owner.serialize());
  const cuts = [];
  const stop = subscribeSimulationChanges((world, patch) => {
    if (world === owner && patch) cuts.push(owner.serialize());
  });
  const client = new SimulationClient(() => localWorker());
  try {
    await client.advance(owner, start + CONFIG.step * 4, () => true, { geometry: true });
    assert.equal(cuts.length, 5, '应有一次修复和四次补算');
    let previous = follower.data.fishes[second].posAt;
    for (const cut of cuts) {
      const pose = cut.fishes[second];
      assert(pose.posAt > previous, `结算 ${cut.tick} 的鱼位必须比上一份更新`);
      previous = pose.posAt;
      follower.merge(cut);
      assert.deepEqual(follower.data.fishes[second], pose);
      for (const occupants of follower.fishOccupants().values()) assert.equal(occupants.size, 1);
    }
  } finally { stop(); client.close(); }
});

test('后台出生完整保留新鱼、鱼元转移和家谱，并移除亲鱼当前配对', async () => {
  const a = new World(start, root, { populate: false, ambient: false });
  const ids = [];
  for (const [i, gender] of ['male', 'female'].entries()) {
    const id = crypto.randomUUID();
    ids.push(id);
    const cells = [0, 1, 2].map(x => ({ x, y: 0, ch: 'Q', color: '#acaabc' }));
    assert(a.apply({ id, gender, cells, actor: id, nick: '鱼', t: start, cost: 3, x: 20 + i * 3, y: 20, kind: 'fish' }).ok);
  }
  for (let i = 0; i <= CONTACT_TIME; i += CONFIG.step) updateContacts(a, start + i, a.fishGroups(), a.sceneryMap());
  const record = a.breedingState(ids[0]);
  a.data.tick = record.ends - CONFIG.step;
  const b = new World(start, root, { populate: false, ambient: false });
  b.data = a.serialize();
  assert(b.breedingState(ids[0]));
  const client = new SimulationClient(() => localWorker());
  try {
    a.step(record.ends);
    await client.advance(b, record.ends);
    assert.equal(b.data.breeding[record.id].status, 'born');
    assert.equal(b.breedingState(ids[0]), undefined);
    assert.deepEqual(b.serialize(), a.serialize());
  } finally { client.close(); }
});

test('线程故障保留已完成步骤并暂停，协调者重新接管后可恢复', async () => {
  const world = new World(start, root);
  let faulty, starts = 0;
  const client = new SimulationClient(() => {
    if (++starts > 1) return localWorker();
    faulty = { terminate() {}, postMessage() { setImmediate(() => this.onerror({ message: 'worker stopped' })); } };
    return faulty;
  });
  try {
    await assert.rejects(client.advance(world, start + CONFIG.step), /worker stopped/);
    for (let i = 0; i < 3; i++) await client.advance(world, start + CONFIG.step);
    assert.equal(world.data.tick, start);
    assert.equal(starts, 1);
    client.close();
    const resumed = client.advance(world, start + CONFIG.step);
    faulty.onerror({ message: 'previous worker' });
    await resumed;
    assert.equal(world.data.tick, start + CONFIG.step);
    assert.equal(starts, 2);
  } finally { client.close(); }
});

test('后台关系逐项修改、删除再加入和回滚都保留原始字段与顺序', () => {
  const world = new World(start, root, { populate: false }), worker = new WorkerSimulation();
  const bond = (a, b) => ({ a, b, seconds: 10, at: start, lastNear: start, run: 3 });
  const first = bond('a', 'b'), second = bond('c', 'd');
  world.data.life.bonds = { 'a|b': first, 'c|d': second };
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: false });
  worker.receive({ kind: 'ready' });
  const table = worker.world.data.life.bonds;
  table['c|d'].seconds++;
  delete table['a|b'];
  table['a|b'] = { ...first, run: 4 };
  delete table['c|d'].run;
  const patch = worker.tracker.changes(), updated = expandSimulationPatch(world.data, patch).values.life;
  assert.deepEqual(Object.keys(updated.bonds), ['c|d', 'a|b']);
  assert.deepEqual(updated.bonds['c|d'], { a: 'c', b: 'd', seconds: 11, at: start, lastNear: start });
  assert.deepEqual(updated.bonds['a|b'], { ...first, run: 4 });
  worker.world.data.life.bonds = { 'a|b': { ...updated.bonds['a|b'], seconds: 30, legacy: true }, 'c|d': updated.bonds['c|d'] };
  worker.world.data.life.bonds['a|b'] = { ...worker.world.data.life.bonds['a|b'], run: 15 };
  const again = expandSimulationPatch({ life: updated }, worker.tracker.changes()).values.life;
  assert.deepEqual(Object.keys(again.bonds), ['a|b', 'c|d']);
  assert.deepEqual(again.bonds['a|b'], { ...first, seconds: 30, run: 15, legacy: true });
  worker.receive({ kind: 'restore', rows: [], previous: { life: structuredClone(world.data.life) }, foodRevision: 0 });
  assert.deepEqual(worker.world.readBonds(), world.data.life.bonds);
});

test('故事按上一版序号保留，替换、重排、删减和嵌套修改均可重放', () => {
  const world = new World(start, root, { populate: false }), worker = new WorkerSimulation();
  world.data.life.stories = { a: { id: 'a', old: { value: 1 } }, b: { id: 'b' }, c: { id: 'c' } };
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: false });
  worker.receive({ kind: 'ready' });
  const src = worker.world.data.life;
  const apply = () => {
    const patch = worker.tracker.changes();
    world.data.life = expandSimulationPatch(world.data, patch).values.life;
    return patch.life;
  };
  src.stories = { c: src.stories.c, a: src.stories.a, d: { id: 'd', new: 2 } };
  const moved = apply();
  assert.deepEqual(moved.stories, [2, 0, ['d', { id: 'd', new: 2 }]]);
  assert.deepEqual(Object.keys(world.data.life.stories), ['c', 'a', 'd']);
  const old = world.data.life.stories;
  src.stories = { a: src.stories.a };
  src.stories.a.old.value = 3;
  assert.equal(apply().stories, undefined);
  assert.deepEqual(world.data.life.stories, { a: { id: 'a', old: { value: 3 } } });
  assert.equal(old.a.old.value, 1);
  src.stories = {};
  assert.deepEqual(apply().stories, []);
  assert.deepEqual(world.data.life.stories, {});
});

test('连续关系只交付进出名单，时间跳变、逐项编辑和回滚按实际版本复原', () => {
  const world = new World(start, root, { populate: false }), worker = new WorkerSimulation();
  const ids = Array.from({ length: 94 }, (_, i) => 'fish-' + String(i).padStart(3, '0'));
  for (const [i, id] of ids.entries()) {
    world.data.fishes[id] = { id, x: i % 5, y: 20, facing: 1 };
    world.data.chars[id] = { id, entity: id, kind: 'fish', x: 0, y: 0, path: [] };
  }
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: false });
  worker.receive({ kind: 'ready' });
  let replica = { life: structuredClone(world.data.life) };
  function update(at, x) {
    worker.tracker.reset();
    for (const source of [world, worker.world]) {
      source.data.fishes[ids[0]].x = x;
      updateLife(source, at, lifeContext(source, at, source.sceneryMap(), source.fishGroups()));
    }
    const patch = worker.tracker.changes();
    replica = { life: expandSimulationPatch({ ...world.data, ...replica }, patch).values.life };
    assert.deepEqual(Object.keys(replica.life.bonds), Object.keys(world.data.life.bonds));
    assert.deepEqual(replica.life, world.data.life);
    return patch.life.bonds;
  }
  assert.equal(update(start + 1000, 1).intervals, undefined);
  const changed = update(start + 2000, 32);
  assert(changed.intervals && changed.keys.length > 0 && changed.keys.length < changed.intervals.length);
  assert.deepEqual(update(start + 3000, 32).keys, []);
  const key = Object.keys(replica.life.bonds)[100];
  const { table } = worker.tracker.activeBondSpans(start + 3000);
  const anchor = table[key];
  assert(anchor.at < start + 3000);
  assert.deepEqual(worker.tracker.readBond(key), replica.life.bonds[key]);
  assert.equal(table[key], anchor, '给画布读关系时不应物化或改写权威的关系锚点');
  assert.deepEqual(worker.world.data.life.bonds[key], replica.life.bonds[key]);
  worker.tracker.reset();
  worker.world.data.life.bonds[key].custom = true;
  world.data.life.bonds[key].custom = true;
  replica = { life: expandSimulationPatch(replica, worker.tracker.changes()).values.life };
  assert.deepEqual(replica.life, world.data.life);
  assert.equal(update(start + 4000, 32).intervals, undefined);
  assert(update(start + 5000, 32).intervals);
  assert.equal(update(start + 8000, 32).intervals, undefined);
  assert.equal(update(start + 6000, 32).intervals, undefined);
  worker.receive({ kind: 'restore', rows: [], previous: { life: structuredClone(replica.life) }, foodRevision: 0 });
  assert.equal(update(start + 7000, 32).intervals, undefined);
});

test('连续提交的故事沿用顺序，旧版本仍可独立改写字典', () => {
  const a = { id: 'a', kind: 'friend' }, b = { id: 'b', kind: 'friend' }, c = { id: 'c', kind: 'friend' };
  const data = { life: { stories: { a, b } } };
  function commit(stories) {
    const { values } = expandSimulationPatch(data, { values: {}, tables: {}, life: { properties: [{}], stories } }, [], true);
    return data.life = values.life;
  }
  const first = commit([1, ['c', c], 0]);
  const second = commit([2, 1]);
  assert.deepEqual(Object.keys(first.stories), ['b', 'c', 'a']);
  assert.deepEqual(Object.keys(second.stories), ['a', 'c']);
  assert.equal(second.stories.c, c);
  delete first.stories.c;
  assert.deepEqual(structuredClone(second).stories, { a, c });
  second.stories = { b };
  assert.equal(commit([0]).stories.b, b);
});

test('伙伴变更拒绝多余的位、不匹配的记录数、重复加入和中断的基准', () => {
  const at = start + 1000, previous = { 'a|b': { a: 'a', b: 'b', at: start, lastNear: start, seconds: 3599.25, run: 120 } };
  const change = { at, intervals: { before: 1, kept: [1], added: [2], length: 2 }, keys: ['b|c'] };
  assert.deepEqual(applyBondIntervals(previous, change), {
    'a|b': { a: 'a', b: 'b', seconds: 3600, at, lastNear: at, run: 120 },
    'b|c': { a: 'b', b: 'c', seconds: 1, at, lastNear: at, run: 0 }
  });
  for (const invalid of [
    { ...change, at: at + 1000 }, { ...change, keys: [] }, { ...change, keys: ['a|b'] },
    { ...change, intervals: { ...change.intervals, before: 2 } },
    { ...change, intervals: { ...change.intervals, kept: [2] } },
    { ...change, intervals: { ...change.intervals, kept: [0] } },
    { ...change, intervals: { before: 1, kept: [1], added: [], length: 0 }, keys: [] }
  ]) assert.throws(() => applyBondIntervals(previous, invalid));
});

test('主端伙伴关系跨帧保持顺序、旧记录和存档值', () => {
  const world = new World(start, root, { populate: false });
  const row = (a, b, seconds, at, run) => ({ a, b, seconds, at, lastNear: at, run });
  const initial = world.data.life.bonds = {
    'a|b': row('a', 'b', 0.001, start, 0.001),
    'a|c': row('a', 'c', 7, start, 4)
  };
  const install = (at, bonds) => {
    const patch = { tables: {}, values: { tick: at }, life: { properties: [{ at }], bonds } };
    Object.assign(world.data, expandSimulationPatch(world.data, patch, [], true).values);
    return world.data.life;
  };
  const firstAt = start + 1000, secondAt = start + 2000, thirdAt = start + 3000;
  const first = install(firstAt, { at: firstAt, intervals: { before: 2, length: 3, kept: [3], added: [4] }, keys: ['b|c'] });
  const firstHalf = install(firstAt + 500);
  initial['a|b'].seconds = 30;
  initial['a|c'].seconds = 40;
  const second = install(secondAt, { at: secondAt, intervals: { before: 3, length: 3, kept: [5], added: [2] }, keys: ['a|d'] });

  assert.equal(first.bonds, firstHalf.bonds);
  assert.deepEqual(first.bonds, {
    'a|b': row('a', 'b', 1.001, firstAt, 1.001),
    'a|c': row('a', 'c', 8, firstAt, 5),
    'b|c': row('b', 'c', 1, firstAt, 0)
  });
  first.bonds['b|c'].seconds = 99;
  const checkpoint = structuredClone({ world: { ...world.data } });
  const expected = {
    'a|b': row('a', 'b', 2.001, secondAt, 2.001),
    'a|d': row('a', 'd', 1, secondAt, 0),
    'b|c': row('b', 'c', 2, secondAt, 1)
  };
  assert.equal(JSON.stringify(second.bonds), JSON.stringify(expected));
  assert.deepEqual(checkpoint.world.life.bonds, expected);
  assert.deepEqual(world.serialize().life.bonds, expected);

  second.bonds['a|d'].seconds = 8;
  const third = install(thirdAt, { at: thirdAt, intervals: { before: 3, length: 3, kept: [7], added: [0] }, keys: [] });
  assert.deepEqual(third.bonds['a|d'], row('a', 'd', 9, thirdAt, 1));
  assert.equal(second.bonds['a|d'].at, secondAt);
  assert.deepEqual(checkpoint.world.life.bonds, expected);
});

test('长时间相处仍逐秒保留旧存档的小数舍入和熟鱼故事，旧表的编辑只影响旧表', () => {
  const world = new World(start, root, { populate: false }), worker = new WorkerSimulation(), key = 'a|b';
  for (const id of ['a', 'b', 'c']) {
    world.data.fishes[id] = { id, x: 3, y: 20, facing: 1 };
    world.data.chars[id] = { id, entity: id, kind: 'fish', x: 0, y: 0, path: [] };
  }
  world.data.life.bonds[key] = { a: 'a', b: 'b', seconds: 0.001, at: start, lastNear: start, run: 0.001 };
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: false });
  worker.receive({ kind: 'ready' });
  let replica = { life: structuredClone(world.data.life) }, oldTable, oldRow;
  for (let i = 1; i <= 125; i++) {
    const at = start + 1000 * i;
    worker.tracker.reset();
    for (const source of [world, worker.world]) {
      updateLife(source, at, lifeContext(source, at, source.sceneryMap(), source.fishGroups()));
    }
    replica = { life: expandSimulationPatch(replica, worker.tracker.changes()).values.life };
    if (i === 1) { oldTable = worker.world.data.life.bonds; oldRow = oldTable['a|c']; }
    if (i === 3) { oldRow.seconds = 999; oldTable['b|c'].seconds = 888; }
    assert.deepEqual(replica.life, world.data.life);
    const familiarKeys = Object.keys(world.data.life.bonds).filter(key => world.data.life.bonds[key].seconds >= LIFE.familiar);
    assert.deepEqual([...worker.world.familiarBondKeys()], familiarKeys);
    assert.deepEqual(worker.world.readFamiliarFish(), new Set(familiarKeys.flatMap(key => key.split('|'))));
    assert.deepEqual(worker.world.data.life.bonds[key], world.data.life.bonds[key]);
  }
  assert.equal(replica.life.stories['friend:a:b'].at, start + 45000);
});

test('连续游动复用同一张熟鱼表，直接编辑和换表后按最新伙伴选择', () => {
  const world = new World(start, root, { populate: false }), worker = new WorkerSimulation();
  const key = 'a|b|c';
  world.data.life.bonds[key] = { a: 'a', b: 'b|c', seconds: LIFE.familiar, at: start, lastNear: start, run: 0 };
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: false });
  worker.receive({ kind: 'ready' });
  const sea = worker.world, groups = sea.fishGroups(), layout = sea.bodyLayout(groups), scenery = new Map();
  const table = sea.data.life.bonds, first = table[key];
  let seconds = LIFE.familiar, reads = 0;
  Object.defineProperty(first, 'seconds', {
    get() { reads++; return seconds; },
    set(value) { seconds = value; }
  });
  const knownAt = at => lifeContext(sea, at, scenery, groups, layout).knowsFish;
  const known = knownAt(start);
  for (const id of ['a', 'a|b', 'b|c', 'c']) assert(known(id));
  assert(knownAt(start + CONFIG.step)('a'));
  assert.equal(reads, 1, '未编辑的相处记录只读一次');

  first.seconds = LIFE.familiar - 1;
  assert(!knownAt(start + CONFIG.step)('a'));
  sea.data.life.bonds = { 'd|e': { a: 'd', b: 'e', seconds: LIFE.familiar, at: start, lastNear: start, run: 0 } };
  first.seconds = LIFE.familiar + 1;
  assert(!knownAt(start + CONFIG.step)('a'));
  assert(knownAt(start + CONFIG.step)('d'));
  delete sea.data.life.bonds['d|e'];
  assert(!knownAt(start + CONFIG.step)('d'));
});

test('提前准备的相处观察交付新熟鱼，直接编辑后重新读取', () => {
  const at = Math.ceil(start / 180000) * 180000 + 20500;
  const world = makeFishWorld(World, 3, CONFIG.width, { now: at - 4 * CONFIG.step, spacingX: 4 });
  const [a, b] = Object.keys(world.data.fishes), key = `${a}|${b}`;
  const before = world.data.tick;
  world.data.life.bonds[key] = { a, b, seconds: LIFE.familiar - 2, at: before, lastNear: before, run: 0 };
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const sea = worker.world, groups = sea.fishGroups(), grid = sea.movementGrid(groups);
  indexSchoolBodies(sea, grid.layout).denseCrowd = true;
  lifeContext(sea, before, sea.sceneryMap(), groups, grid.layout).packedAvoidance();
  for (let base = before; base < at - CONFIG.step; base += CONFIG.step) {
    worker.receive({ kind: 'step', base, names: [], foods: [] });
  }
  const write = sea.writeActiveBonds;
  let known;
  sea.writeActiveBonds = (...args) => { known = args[4]; return write(...args); };
  prepareDenseNeighbors(sea, at);
  assert.deepEqual(sea.readFamiliarFish(), new Set(), '预备时未提交的熟鱼仍不可见');
  worker.receive({ kind: 'step', base: at - CONFIG.step, names: [], foods: [] });
  assert.deepEqual(known, new Set([a, b]));
  assert.strictEqual(sea.readFamiliarFish(), known, '选游向直接使用本步确认的熟鱼集合');
  sea.data.life.bonds[key].seconds = 0;
  assert.deepEqual(sea.readFamiliarFish(), new Set(), '直接编辑伙伴关系后不再使用预备集合');
});

test('游动同一步的进食、消亡和行程修订只交付一次，并保留其余鱼的位置', () => {
  const world = new World(start, root, { populate: false }), worker = new WorkerSimulation();
  const ids = ['gone', 'fed', 'swam'], day = '2025-06-15', now = start + CONFIG.step;
  for (const [i, id] of ids.entries()) {
    const facing = id === 'fed' ? -1 : 1, phase = id === 'fed' ? 3 : 2;
    world.data.fishes[id] = { id, x: 20 * (i + 1), y: 7, facing, cx: 0, cy: 0, posAt: start,
      created: start - phase * LIFE.wanderPeriod, hungerAt: now + CONFIG.hunger };
    world.data.travel[id] = { since: start, days: { [day]: 3 } };
    for (let x = 0; x < 2; x++) {
      const cellId = `${id}:${x}`;
      world.data.chars[cellId] = { id: cellId, kind: 'fish', entity: id, x, y: 0, ch: '鱼', path: [] };
    }
  }
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: false });
  worker.receive({ kind: 'ready' });
  const sea = worker.world;
  const swims = [];
  sea.step(now, swims);
  assert.deepEqual(swims[3], ['fed']);
  assert.deepEqual(swims[5], ['gone', 'swam']);
  delete sea.data.fishes.gone;
  delete sea.data.travel.gone;
  sea.data.fishes.fed.lastFed = now;
  sea.data.travel.fed.days[day] += 2;
  const patch = worker.tracker.changes(), expanded = expandSimulationPatch(world.data, patch, ids);
  for (const field of ['fishes', 'travel']) {
    const { set, remove } = expanded.tables[field];
    assert.deepEqual(remove, ['gone']);
    assert.deepEqual(set.map(([id]) => id).sort(), ['fed', 'swam']);
    for (const [id, record] of set) assert.deepEqual(record, sea.data[field][id]);
  }
  assert.equal(patch.tables.fishes.motion.length, 5);
  assert.deepEqual(Array.from(patch.tables.travel.distances), [4]);
  assert.equal(patch.tables.travel.set[0], ids.indexOf('swam'));
  assert.equal(expanded.tables.travel.set.find(([id]) => id === 'fed')[1].days[day], 6);

  worker.receive({ kind: 'restore', rows: [['travel', 'swam', { since: start, days: { [day]: 10 } }]] });
  worker.receive({ kind: 'step', base: now, names: [], foods: [] });
  assert.equal(sea.data.travel.swam.days[day], 11);
  sea.data.travel.swam.days = { [day]: 20 };
  worker.receive({ kind: 'step', base: now + CONFIG.step, names: [], foods: [] });
  assert.equal(sea.data.travel.swam.days[day], 21);
});

test('少量完整记录挖掉的鱼位按连续区间搬运，保留其余鱼位和行程序号', t => {
  const world = makeFishWorld(World, 120, CONFIG.width, { now: start, spacingX: 6 });
  const worker = new WorkerSimulation(), roster = Object.keys(world.data.fishes);
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const sea = worker.world, complete = sea.completeSwimBatch;
  let batch;
  sea.completeSwimBatch = (frame, day, packed) => { batch = frame; complete(frame, day, packed); };
  const tick = start + CONFIG.step;
  sea.step(tick, []);
  const n = batch.poses.length, middle = Math.floor(n / 2);
  for (const i of [0, 1, middle, n - 1]) sea.data.fishes[roster[batch.poses[i]]].lastFed = tick;
  const day = batch.day, trips = batch.travel.length;
  assert(trips > 5);
  for (const i of [0, 2, trips - 1]) sea.data.travel[roster[batch.travel[i]]].days[day] += 1;
  const copy = t.mock.method(batch.motion, 'copyWithin');

  const patch = worker.tracker.changes();
  const expanded = expandSimulationPatch(world.data, patch, roster);
  assert.equal(expanded.tables.fishes.set.length, n);
  assert.equal(expanded.tables.travel.set.length, trips);
  for (const field of ['fishes', 'travel']) for (const [id, record] of expanded.tables[field].set) {
    assert.deepEqual(record, sea.data[field][id]);
  }
  assert.deepEqual(copy.mock.calls.map(call => call.arguments), [
    [0, 10, middle * 5], [(middle - 2) * 5, (middle + 1) * 5, (n - 1) * 5]
  ], '连续鱼位只搬运两段');
});

test('眼睛没看见食物时可批量避让，看见时仍优先游向食物', t => {
  const world = new World(start, root, { populate: false }), worker = new WorkerSimulation();
  for (const [id, x] of [['near', 19], ['near-neighbor', 17], ['far', 40], ['far-neighbor', 38]]) {
    world.data.fishes[id] = { id, x, y: 30, facing: 1, cx: 0, cy: 0, posAt: start,
      created: start, lastFed: start, hungerAt: start + CONFIG.hunger };
    world.data.chars[id] = { id, kind: 'fish', entity: id, x: 0, y: 0, ch: 'o', path: [] };
  }
  // The ring and its neighbor share a center without occupying any common cell.
  for (const id of ['ring', 'still']) {
    world.data.fishes[id] = { ...world.data.fishes.far, id, x: 80 };
  }
  world.data.chars.still = { ...world.data.chars.far, id: 'still', entity: 'still' };
  for (let y = -1; y <= 1; y++) for (let x = -1; x <= 1; x++) {
    if (!x && !y) continue;
    const id = `ring:${x},${y}`;
    world.data.chars[id] = { ...world.data.chars.far, id, entity: 'ring', x, y };
  }
  for (const [id, x, y] of [['visible-food', 15, 35], ['out-of-sight-food', 40, 51]]) {
    world.data.chars[id] = { id, kind: 'food', entity: '', x, y, born: start, fall: 0, ch: '*', path: [] };
  }
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const sea = worker.world, layout = sea.movementGrid(sea.fishGroups()).layout;
  const geometry = indexSchoolBodies(sea, layout);
  geometry.denseCrowd = true;
  const needed = geometry.points.get.bind(geometry.points), searched = [];
  t.mock.method(geometry.points, 'get', id => { searched.push(id); return needed(id); });
  world.step(start + CONFIG.step, []);
  const paths = [];
  sea.step(start + CONFIG.step, paths);
  assert.equal(sea.data.fishes.near.y, 31, '眼睛可见的食物优先于避让');
  assert.equal(sea.data.fishes.far.x, 41, '邻鱼应按原方向避让');
  assert.deepEqual(sea.data.fishes, world.data.fishes);
  assert(!searched.includes('far'), '只落入食物粗筛范围的鱼应继续用已计算的避让方向');
  assert.equal(sea.data.fishes.still.x, 80);
  assert(!searched.includes('still'), '预先算出的静止方向也应跳过逐鱼计算');
});

test('浮游食物只复用已确认的视野，按结算时的进食状态选择', t => {
  const tick = 1796627880433, base = tick - CONFIG.step;
  const world = makeFishWorld(World, 3, CONFIG.width, { now: base, spacingX: 20 });
  const weather = weatherAt(world.data, tick);
  assert.equal(weather.type, 'plankton');
  const source = planktonSource(world.data, weather.seed, weather.slot, 0), [id] = Object.keys(world.data.fishes);
  Object.assign(world.data.fishes[id], { x: (source.x + 12) % CONFIG.width, y: source.y });
  function open() {
    const worker = new WorkerSimulation();
    worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: true });
    worker.receive({ kind: 'ready' });
    return worker;
  }
  const extra = { id: 'late-food', kind: 'food', entity: '', x: (source.x + 11) % CONFIG.width, y: source.y, born: base, fall: 0, ch: '食', path: [] };
  for (const change of ['fed', 'food', 'pose']) {
    const normal = open(), prepared = open(), sea = prepared.world;
    const snapshot = () => JSON.stringify([sea.data.tick, sea.data.life.bloomThrough, sea.data.chars, sea.data.fishes]);
    const before = snapshot(), grid = sea.movementGrid(sea.fishGroups());
    const near = t.mock.method(grid, 'ownersNear');
    preparePlanktonSight(sea, tick);
    assert.equal(snapshot(), before, '预备不生成食物或更改鱼位');
    assert.equal(near.mock.callCount(), 1, '按已确认的占位预备一次视野');
    for (const worker of [normal, prepared]) {
      const fish = worker.world.data.fishes[id];
      if (change === 'fed') fish.lastFed = base;
      if (change === 'pose') fish.x = (fish.x + 4) % CONFIG.width;
    }
    const foods = change === 'food' ? [[extra.id, extra]] : [];
    const step = { kind: 'step', base, names: [], foods };
    assert.deepEqual(prepared.receive(structuredClone(step)), normal.receive(structuredClone(step)));
    assert.equal(near.mock.callCount(), change === 'fed' ? 1 : 2, '鱼位或食物名单改变后须重查视野');
  }
});

test('大鱼群接入时为首步准备已确认鱼位，接入后改位则重新建索引', () => {
  const world = makeFishWorld(World, 1100, CONFIG.width, { now: start, spacingX: 4, rows: 16 });
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: true, generation: 'before' });
  worker.receive({ kind: 'ready' });
  const sea = worker.world, groups = sea.fishGroups();
  const layout = sea.movementGrid(groups).layout, geometry = layout.school;
  assert.equal(sea.data.tick, start, '接入只准备旧鱼位，不推进生态时间');
  assert.equal(sea.currentSwimColumns(), undefined);
  assert.equal(geometry.prepared?.tick, start + CONFIG.step);
  assert.equal(geometry.prepared.groups, groups);
  const id = Object.keys(sea.data.fishes)[0];
  const point = geometry.points.get(id);
  assert.equal(point.x, 0.5);

  sea.data.fishes[id].x = 999;
  const moved = sea.movementGrid(groups).layout;
  const context = lifeContext(sea, start + CONFIG.step, new Map(), groups, moved);
  assert.equal(context.points.get(id).x, 999.5);
  assert.equal(moved.school.prepared, undefined);

  sea.data.fishes[id].x = 0;
  worker.receive({ kind: 'step', base: start, names: [], foods: [] });
  assert(sea.currentSwimColumns());
  const replacement = world.serialize();
  replacement.tick = start + 2 * CONFIG.step;
  replacement.fishes[id].y = 60;
  worker.receive({ kind: 'open', values: replacement, tables: ['chars'], ambient: true, generation: 'after',
    rebase: { generation: 'before', base: start + CONFIG.step, removed: [] } });
  worker.receive({ kind: 'ready' });
  assert(worker.world.currentSwimColumns() === undefined, '同一个线程接入新基准后只保留该存档对应的鱼位');
  const school = worker.world.movingPopulation.grid.layout.school;
  assert.equal(school.prepared.tick, replacement.tick + CONFIG.step);
  assert.equal(school.points.get(id).y, 60);
});

test('同一性别的鱼群进食后，按已确认鱼身提前建立下一轮近邻', () => {
  const world = makeFishWorld(World, 3, CONFIG.width, { now: start, spacingX: 4 });
  const fish = Object.values(world.data.fishes)[0];
  world.data.chars.meal = { id: 'meal', kind: 'food', entity: '',
    x: fish.x + 2, y: fish.y, born: start, fall: 0, ch: '食', path: [] };
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const sea = worker.world, before = sea.fishGroups(), grid = sea.movementGrid(before);
  const geometry = indexSchoolBodies(sea, grid.layout);
  geometry.denseCrowd = true;
  lifeContext(sea, start, new Map(), before, grid.layout).packedAvoidance();

  const readFish = sea.readFish, contact = grid.foodContacts;
  let reads = 0, checks = 0;
  sea.readFish = id => { reads++; return readFish(id); };
  grid.foodContacts = function (food, scenery, canEat) {
    return contact.call(this, food, scenery, id => {
      const before = reads, eligible = canEat(id);
      assert.equal(reads - before, 1, '同一次进食判断只读取一次后台鱼记录');
      checks++;
      return eligible;
    });
  };
  worker.receive({ kind: 'step', base: start, names: [], foods: [] });
  assert(checks > 0);
  assert.equal(sea.data.chars.meal.entity, fish.id);
  sea.readFish = readFish;
  grid.foodContacts = contact;
  const fed = sea.fishGroups();
  assert.notEqual(fed, before);
  assert.equal(grid.layout.groups, before, '没有异性鱼时，接触阶段不重建占位网格');
  const next = start + 2 * CONFIG.step;
  prepareDenseNeighbors(sea, next);
  assert.equal(geometry.prepared?.groups, fed);
  assert.equal(grid.layout.groups, before, '准备近邻不改动旧占位网格');

  world.step(start + CONFIG.step);
  world.step(next);
  worker.receive({ kind: 'step', base: start + CONFIG.step, names: [], foods: [] });
  assert.deepEqual(sea.data.fishes, world.data.fishes);
  assert.deepEqual(sea.data.chars, world.data.chars);
});

test('后台捕获鱼时可按现有分组读取完整鱼身和原有顺序', t => {
  const world = makeFishWorld(World, 3, CONFIG.width, { now: start });
  const fish = Object.keys(world.data.fishes)[1];
  const worker = new WorkerSimulation();
  worker.receive({ kind: 'open', values: world.serialize(), tables: [], ambient: true });
  worker.receive({ kind: 'ready' });
  const sea = worker.world;
  t.mock.method(sea, 'charValues', () => assert.fail('读取一条鱼的鱼身不应遍历其他鱼的鱼元'));
  const caught = sea.fishCells(fish);
  assert.deepEqual(caught, world.fishCells(fish));
  caught.pop();
  assert.deepEqual(sea.fishCells(fish), world.fishCells(fish));
});
