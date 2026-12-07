import assert from 'node:assert/strict';
import test from 'node:test';
import { RenderInbox } from '../www/render-inbox.js';
import { RenderClient } from '../www/render-client.js';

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
