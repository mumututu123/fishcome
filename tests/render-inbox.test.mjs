import assert from 'node:assert/strict';
import test from 'node:test';
import { RenderInbox } from '../www/render-inbox.js';
import { RenderClient } from '../www/render-client.js';
import { Renderer } from '../www/renderer.js';
import { renderBase, renderEdits, renderMerge } from '../www/render-view.js';
import { friendSignals, hasFriendSecret } from '../www/easter-eggs.js';
import { expandSimulationPatch } from '../www/simulation-delta.js';

test('加载、合流和结算只给独立画布交付环境事件及熟鱼暗号所需的记录', () => {
  const events = { whale: { kind: 'whale', started: 1000 } };
  const reunion = { kind: 'reunion', fish: 'a', other: 'b', at: 1000 };
  for (let i = 0; !reunion.id || !hasFriendSecret(reunion); i++) reunion.id = `reunion:a:b:${i}`;
  const life = { at: 1000, events, bonds: { 'a|b': { seconds: 45, lastNear: 1000 }, 'a|c': { seconds: 45 } },
    stories: { [reunion.id]: reunion, arrival: { kind: 'arrive' } } };
  const data = { tick: 1000, life, chars: {}, fishes: { a: { id: 'a' }, b: { id: 'b' } } };
  const projected = { events, bonds: { 'a|b': life.bonds['a|b'] }, stories: { [reunion.id]: reunion } };
  assert.deepEqual(renderBase(data).life, projected);
  assert.deepEqual(renderMerge(data, { fishes: [], chars: [], scenes: [] }).values.life, projected);
  assert.deepEqual(renderEdits({ values: { life }, tables: {} }, life).values.life, projected);

  let replica = renderBase(data);
  const patch = { values: { tick: 1500 }, tables: {}, life: { properties: [{ at: 1500 }], bonds: life.bonds, stories: life.stories } };
  life.stories[reunion.id] = new Proxy(reunion, {});
  for (const [i, word] of ['好', '久', '不', '见'].entries()) {
    const now = 1000 + i * 1500;
    life.bonds['a|b'].lastNear = now;
    const painted = structuredClone(renderEdits({ workerChanges: patch }, life));
    assert.equal(painted.life.bonds, undefined, '绘制端无需展开完整的关系变更');
    replica = { ...replica, ...expandSimulationPatch(replica, painted).values };
    assert.deepEqual(friendSignals(replica, now).map(signal => signal.ch), [word]);
  }
  assert.equal(patch.life.bonds, life.bonds, '权威结算仍持有完整的关系和记录');
  assert.equal(friendSignals(replica, 7000).length, 0);
  const unchanged = renderEdits({ values: { tick: 2000 }, tables: {}, life: { properties: [{ at: 2000 }] } }, {
    get stories() { assert.fail('生活时钟更新无需重查已有暗号'); }
  });
  assert.equal(unchanged.life, undefined);
  delete life.events;
  delete life.bonds['a|b'];
  patch.life.properties = [{}, ['events']];
  const after = expandSimulationPatch(replica, renderEdits(patch, life)).values;
  assert.equal(after.life.events, undefined);
  assert.equal(friendSignals({ ...replica, ...after }, 5500).length, 0);
});

test('绘制投影能保留旧存档使用的自有暗号键', () => {
  const story = { id: '__proto__', kind: 'reunion', fish: 'a', other: 'b', at: 1000 };
  assert(hasFriendSecret(story));
  const data = { chars: {}, fishes: { a: { id: 'a' }, b: { id: 'b' } }, life: {
    stories: Object.fromEntries([[story.id, story]]), bonds: { 'a|b': { seconds: 45, lastNear: 1000 } }
  } };
  const surface = renderBase(data);
  assert(Object.hasOwn(surface.life.stories, story.id));
  assert.deepEqual(friendSignals(surface, 1000), friendSignals(data, 1000));
});

test('合流暂时重新装载同一片海时，只由屏幕上可见的画布绘制', async () => {
  const canvas = { style: {} }, hit = { kind: 'fish', id: 'fish' };
  const render = new RenderClient({ canvas, hit: () => hit }, () => {});
  const messages = [], world = { data: { tick: 1000, chars: {} } };
  Object.assign(render, {
    worker: { postMessage(message) { messages.push(message); } },
    surface: { hidden: true }, world, data: world.data, generation: 1, ready: 1, active: true
  });
  render.display();
  assert.equal(render.visible, true);
  render.changed(world, null, 'merge', true);
  render.changed(world, { tables: {} }, 'step');

  assert.equal(messages[0].generation, 2);
  assert.equal(render.surface.hidden, false);
  assert.equal(canvas.style.opacity, '0');
  assert.equal(render.visible, true, '上一帧仍在屏幕上时，备用画布无需跟随每次结算再画');
  assert.equal(render.offer(world, []), undefined, '新一代画布尚未就绪，不接收新的提前结果');
  const clicked = render.hit(1, 2);
  const request = messages.at(-1);
  assert.equal(request.generation, 1, '点击使用屏幕上仍可见的旧画面');
  render.hits.get(request.hit[0])(hit);
  assert.equal(await clicked, hit);

  const merged = { data: { tick: 1500, chars: {} } };
  assert.equal(render.sync(merged, undefined, true), true);
  assert.equal(messages.at(-1).generation, 3);
  assert.equal(render.visible, true, '采用合流后世界时，由同一张画布在下一次个人帧率时点交接');
  assert.equal(canvas.style.opacity, '0');
  render.ready = render.generation;
  render.renderer.scene3d = {};
  render.sync(merged, undefined, true);
  assert.equal(render.visible, false, '切换立体海景时仍正常交回页面画布');
  render.renderer.scene3d = null;
  render.sync(merged, undefined, true);
  assert.equal(render.visible, false, '切回平面海景时，不露出停用前的旧画面');
});

function inbox() {
  const applied = [], prepared = [];
  const queue = new RenderInbox((update, stage) => applied.push([update, stage]), raw => {
    prepared.push(raw);
    return { raw };
  });
  queue.reset(1);
  function offer(id, generation = 1) {
    const port = { close() { this.closed = true; } };
    queue.offer({ id, generation, port, stableRoster: true });
    return { get closed() { return port.closed; }, send(raw) { port.onmessage?.({ data: raw }); } };
  }
  return { queue, applied, prepared, offer };
}

test('独立画布换到较早的世界时，首个新鱼位仍可使用当前个人帧', async t => {
  let now = 0, frame;
  const drawn = [];
  const globals = { onmessage: undefined, postMessage() {}, requestAnimationFrame(callback) { frame = callback; return 1; } };
  for (const [key, value] of Object.entries(globals)) {
    const previous = Object.getOwnPropertyDescriptor(globalThis, key);
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
    t.after(() => { if (previous) Object.defineProperty(globalThis, key, previous); else delete globalThis[key]; });
  }
  t.mock.method(performance, 'now', () => now);
  t.mock.method(Renderer.prototype, 'draw', function (world) {
    this.cellIndex(world).advance(Infinity);
    drawn.push([world.data.tick, now]);
  });
  await import('../www/render-owner.js');
  const send = data => globalThis.onmessage({ data });
  const canvas = { getContext: () => ({ setTransform() {} }) };
  send({ canvas, view: { dimensions: { width: 100, height: 100, dpr: 1 }, frameRate: 30 }, generation: 1, base: { tick: 5000 } });
  frame(now);
  now = 6;
  send({ generation: 2, base: { tick: 500 } });
  assert.deepEqual(drawn, [[5000, 0]], '切换基准本身仍等待正常画帧');
  send({ generation: 2, changes: { values: { tick: 1000 }, tables: {} }, startedAt: performance.timeOrigin + now });
  await Promise.resolve();
  assert.deepEqual(drawn, [[5000, 0], [1000, 6]]);
  now = 1000 / 30;
  frame(now);
  assert.deepEqual(drawn, [[5000, 0], [1000, 6]], '提前呈现的新鱼位占用本次个人帧');
});

test('a prepared step remains private until its ordered page permission', () => {
  const { queue, applied, prepared, offer } = inbox();
  offer(1).send('future');
  assert.deepEqual(applied, []);
  assert.deepEqual(prepared, ['future']);
  queue.update({ generation: 1, permit: 1, startedAt: 25 });
  assert.deepEqual(applied, [[{ generation: 1, changes: 'future', startedAt: 25 }, { raw: 'future' }]]);
});

test('a pending permission serializes later edits, and invalidates preparations across changes', () => {
  const { queue, applied, offer } = inbox();
  const first = offer(1);
  queue.update({ generation: 1, permit: 1 });
  queue.update({ generation: 1, changes: 'food' });
  offer(2).send('second');
  queue.update({ generation: 1, permit: 2 });
  assert.deepEqual(applied, []);
  first.send('first');
  assert.deepEqual(applied, [
    [{ generation: 1, changes: 'first' }, { raw: 'first' }],
    [{ generation: 1, changes: 'food' }, undefined],
    [{ generation: 1, changes: 'second' }, undefined],
  ]);

  offer(3).send('third');
  queue.update({ generation: 1, changes: 'input' });
  queue.update({ generation: 1, permit: 3 });
  assert.deepEqual(applied.at(-1), [{ generation: 1, changes: 'third' }, undefined]);
});

test('input cancellation and new generations discard unconfirmed positions', () => {
  const { queue, applied, offer } = inbox();
  offer(1).send('rejected');
  queue.cancel(1);
  const old = offer(2);
  queue.update({ generation: 1, permit: 2 });
  queue.reset(2);
  assert.ok(old.closed);
  old.send('retired');
  queue.update({ generation: 1, permit: 1 });
  offer(3, 2).send('current');
  queue.update({ generation: 2, permit: 3 });
  assert.deepEqual(applied, [[{ generation: 2, changes: 'current' }, { raw: 'current' }]]);
});
