import assert from 'node:assert/strict';
import test from 'node:test';
import './browser-byte-arrays.mjs';
import { changesSince, coalesceWorld, fitsLegacyEnvelope, PAGE_UNITS, replicaPages, ReplicaReader, ReplicaTransfers } from '../www/replica-stream.js';
import { committedStepFields, decodeReplicaRowDelta, encodeReplicaRowDelta, replicaFishIds, replicaRowBase } from '../www/replica-row-delta.js';
import { mergeTravel } from '../www/fish-status.js';
import { mergeBreeding } from '../www/breeding.js';
import { ARCHIVE_FIELDS, ArchiveStore } from '../www/archive.js';
import { applyInputRows, simulationApplied, worldEdited } from '../www/simulation-changes.js';
import { ReplicaInventory, ReplicaRecovery, ReplicaSwims, WorldBroadcast } from '../www/world-broadcast.js';
import { chooseClaim } from '../www/engine.js';

test('心跳按已知记录并集修复，允许在途记录先到达，搬入归档不会触发全海重传', () => {
  const records = () => ({ roots: { sea: 1 }, ops: { fish: 1, feed: 1 }, chats: {}, chatSources: {} });
  const archives = () => ({ ids: { ops: new Map(), chats: new Map(), chatSources: new Map() } });
  const sender = new ReplicaInventory(), receiver = new ReplicaInventory();
  const left = records(), right = records(), a = archives(), b = archives();
  sender.heartbeat(left, a);
  b.ids.ops.set('feed', 'pack');
  delete right.ops.feed;
  a.ids.ops.set('fish', 'pack');
  left.ops.create = 1;
  const inFlight = sender.heartbeat(left, a);
  assert.equal(inFlight.opCount, 3);
  assert.equal(inFlight.settledRecords.ops, 2);
  assert.equal(receiver.missing(inFlight, right, b), false);
  const settled = sender.heartbeat(left, a);
  assert.equal(receiver.missing(settled, right, b), true);
  b.ids.ops.set('create', 'new');
  assert.equal(receiver.missing(settled, right, b), false);
  assert.equal(receiver.missing({ opCount: 2 }, right, b), true);
  assert.equal(receiver.missing({}, right, b), false);
  assert.equal(sender.heartbeat(records(), a).settledRecords.ops, 0);
});
import { CONFIG, World } from './empty-world.mjs';

test('直连库存只随已发布的世界增加，同一步归档仍能发现真正缺少的记录', () => {
  const sender = new ReplicaInventory(), receiver = new ReplicaInventory();
  const store = () => ({ ids: { ops: new Map(), chats: new Map(), chatSources: new Map() } });
  const left = { tick: 500, roots: { sea: 0 }, ops: { a: {} }, chats: {}, chatSources: {} };
  const right = structuredClone(left), a = store(), b = store();
  sender.atPublication(left, a, 0);
  sender.atPublication(left, a, 3000);
  left.ops.earned = {};
  const before = sender.heartbeat(left, a, true);
  assert.equal(before.inventoryOnWorld, true);
  assert.equal(before.opCount, 1);
  assert.equal(sender.heartbeat(left, a, true), before);
  a.ids.ops.set('earned', 'archive');
  delete left.ops.earned;
  sender.atPublication(left, a, 6000);
  const settledRecords = sender.atPublication(left, a, 9000);
  assert.equal(left.tick, right.tick);
  assert.equal(receiver.missing({ settledRecords }, right, b), true);
  b.ids.ops.set('earned', 'archive');
  assert.equal(receiver.missing({ settledRecords }, right, b), false);
});

test('分块保留标量、空表、跨块的字符、长记录及签名内的键顺序', async () => {
  const body = { delta: false, world: {
    tick: 12, roots: {}, notices: [], chats: {
      id: { nick: '鱼', text: '🐟"\n'.repeat(PAGE_UNITS), proof: { z: 1, a: 2 } }
    }, participants: { '伙伴': '来' }
  } };
  const reader = new ReplicaReader();
  const pages = [...replicaPages(body)];
  assert(pages.length > 2);
  for (const page of pages.slice(0, -1)) {
    assert.equal(page.text.length, PAGE_UNITS);
    assert.equal(reader.append(page.text, page.last), null);
  }
  assert.deepEqual(reader.append(pages.at(-1).text, true), body);
  const bytes = Buffer.byteLength(JSON.stringify(body));
  assert(await fitsLegacyEnvelope(body, bytes));
  assert.equal(await fitsLegacyEnvelope(body, bytes - 1), false);
});

test('确认版本后只补齐新增、同毫秒修改和出生的记录，过期基线不能合流', async t => {
  const old = { roots: { r: 1 }, tick: 1, fishes: { f: { x: 3 }, other: { x: 1 } }, participants: { a: '甲' }, breeding: {} };
  const current = { roots: { r: 1 }, tick: 2, fishes: { f: { x: 4 }, other: { x: 1 } }, participants: { a: '甲', b: '乙' }, breeding: { n: { at: 2 } } };
  const delta = await changesSince(old, current);
  assert.deepEqual(delta, { ...current, fishes: { f: { x: 4 } }, participants: { b: '乙' } });
  let merged = false;
  const receiver = new ReplicaTransfers({ onMessage: () => { merged = true; }, directControl() {} });
  t.after(() => receiver.stop());
  const [page] = replicaPages({ base: 'stale', world: delta });
  const message = { kind: 'replicaPage', from: 's', actor: 'a', body: { kind: 'catchup', id: crypto.randomUUID(), index: 0, ...page } };
  await assert.rejects(receiver.receive(message, { node: 's', confirmedReplica: 'current' }), /未确认/);
  assert.equal(merged, false);
});

test('合流与补发直接核对未变鱼元，异序或旧字段仍沿用存档表示', async t => {
  const first = { id: 'same', kind: 'fish', entity: 'f', x: 2, y: 3, path: [] };
  const equal = structuredClone(first);
  const earlier = { id: 'modified', kind: 'fish', entity: 'f', x: 7, y: 3, path: [] };
  const edited = { ...earlier, x: 8 };
  const reordered = { kind: 'fish', ...earlier, id: 'reordered' };
  const legacy = { ...earlier, id: 'legacy', optional: undefined };
  const stringify = JSON.stringify;
  let encodedUnchanged = 0;
  t.mock.method(JSON, 'stringify', (value, ...args) => {
    if (value === first || value === equal) encodedUnchanged++;
    return stringify(value, ...args);
  });
  assert.equal(chooseClaim(first, equal), first);
  const before = { tick: 1000, chars: { same: first, modified: earlier, reordered: { ...earlier, id: 'reordered' }, legacy } };
  const after = { tick: 1500, chars: { same: equal, modified: edited, reordered, legacy: JSON.parse(stringify(legacy)) } };
  assert.deepEqual((await changesSince(before, after)).chars, { modified: edited, reordered });
  assert.equal(encodedUnchanged, 0, '分别读入的同一鱼元无需各自生成 JSON');
});

test('同毫秒的鱼位置修正和先前日期的运动修正在广播和补发中保留', async () => {
  const now = Date.UTC(2026, 0, 20), today = '2026-01-20', yesterday = '2026-01-19';
  const world = new World(now), data = world.data, channel = new WorldBroadcast();
  const network = { live: () => [1], broadcast: (_, body) => body };
  data.fishes = { sameClock: { x: 1, posAt: now }, newClock: { x: 2, posAt: now }, unchanged: { x: 3, posAt: now } };
  data.travel = {
    earlierDay: { since: now - 86400000, days: { [yesterday]: 1, [today]: 2 } },
    currentDay: { since: now, days: { [today]: 3 } },
    unchanged: { since: now, days: { [today]: 4 } }
  };
  const before = (await channel.send(network, data, now)).world;
  data.fishes.sameClock.x = 10;
  data.fishes.newClock.posAt++;
  data.travel.earlierDay.days[yesterday]++;
  data.travel.currentDay.days[today]++;
  const broadcast = (await channel.send(network, data, now + 1000)).world;
  const catchup = await changesSince(before, data);
  for (const packet of [broadcast, catchup]) {
    assert.deepEqual(packet.fishes, { sameClock: { x: 10, posAt: now }, newClock: { x: 2, posAt: now + 1 } });
    assert.deepEqual(packet.travel, {
      earlierDay: { since: now - 86400000, days: { [yesterday]: 2, [today]: 2 } },
      currentDay: { since: now, days: { [today]: 4 } }
    });
  }
});

test('广播跨路径乱序时只交付一次完整版本，拒绝缺失数据和跨发送者拼接', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const received = [];
  const streams = new ReplicaTransfers({ onMessage: msg => received.push(msg) });
  t.after(() => streams.stop());
  const body = { world: { life: { story: 'a'.repeat(PAGE_UNITS * 2) } } };
  const id = crypto.randomUUID();
  const messages = [...replicaPages(body)].map((p, index) => ({
    kind: 'replicaPage', actor: 'one', from: 'one-1', body: { kind: 'merge', id, index, ...p }
  }));
  await streams.receive(messages[2], { node: 'relay-before-reconnect' });
  await streams.receive(messages[2], { node: 'alternate-relay' });
  assert.equal(streams.incoming.size, 0, '只有尾页时尚未开始装入世界');
  assert.equal([...streams.awaitingHead.values()][0].pending.size, 1, '待首块期间同一尾页只暂存一次');
  assert.deepEqual(received, []);
  await assert.rejects(streams.receive({ ...messages[0], actor: 'two' }, {}), /版本不一致/);
  t.mock.timers.tick(110000);
  await streams.receive(messages[0], { node: 'alternate-relay' });
  t.mock.timers.tick(20000);
  assert.equal(streams.incoming.size, 1, '首块到达后等齐余下分块才完成');
  assert.deepEqual(received, []);
  await streams.receive(messages[1], { node: 'relay-after-reconnect' });
  await streams.receive(messages[0], {});
  assert.equal(received.length, 1);
  assert.equal(streams.incoming.size, 0);
  assert.deepEqual(received[0].body, body);
  assert.throws(() => new ReplicaReader().append('["header",{}]\n["table","__proto__"]\n', true));
});

test('缺少首块的分块也占用接收额度，超时后释放给后续合流', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const streams = new ReplicaTransfers({ onMessage: () => assert.fail('缺少首块的世界不能装入') });
  t.after(() => streams.stop());
  function tail() {
    return streams.receive({ kind: 'replicaPage', actor: 'one', from: 'one-1',
      body: { id: crypto.randomUUID(), kind: 'merge', index: 1, last: true, text: '' } }, {});
  }
  for (let i = 0; i < 16; i++) await tail();
  assert.equal(streams.incoming.size, 0);
  await assert.rejects(tail(), /接收队列已满/);
  t.mock.timers.tick(120000);
  await tail();
  assert.equal(streams.incoming.size, 0);
});

test('三端转发的合流和全量快照允许超过十六页的乱序，仍仅装入一次', async t => {
  const received = [], streams = new ReplicaTransfers({ onMessage: msg => received.push(msg) });
  t.after(() => streams.stop());
  const body = { world: { tick: 500, life: { story: '鱼'.repeat(PAGE_UNITS * 24) } } };
  const pages = [...replicaPages(body)];
  for (const [kind, first] of [['merge', 0], ['world', pages.length - 1]]) {
    const id = crypto.randomUUID();
    const deliver = index => streams.receive({ kind: 'replicaPage', actor: 'original', from: 'origin',
      body: { kind, id, index, ...pages[index] } }, { node: index % 2 ? 'relay' : 'origin' });
    await deliver(first);
    if (first === 0) await deliver(pages.length - 1);
    assert.equal(received.some(msg => msg.kind === kind), false);
    for (let i = 0; i < pages.length; i++) await deliver(i);
    assert.deepEqual(received.filter(msg => msg.kind === kind).map(msg => msg.body), [body]);
  }
});

test('握手中断后在新连接继续上一已确认块，接收方重启后从头恢复', async t => {
  for (const restart of [false, true]) {
    const applied = [], indices = [];
    const source = { node: 'source' }, target = { node: 'target' };
    const inPeer = { node: source.node }, outPeer = () => ({ dc: { readyState: 'open' }, node: target.node });
    let peer = outPeer(), interrupt = true;
    let receiver;
    const sender = new ReplicaTransfers({
      async directControl(p, kind, packet) {
        indices.push(packet.index);
        if (packet.index === 2 && interrupt) throw new Error('断开');
        return receiver.receive({ actor: 's', from: source.node, kind, body: packet }, inPeer);
      }
    });
    const fresh = () => new ReplicaTransfers({
      onMessage: msg => applied.push(msg.body),
      directControl: (_, kind, packet) => sender.receive({ from: target.node, kind, body: packet }, peer)
    });
    receiver = fresh();
    t.after(() => { sender.stop(); receiver.stop(); });
    const body = { world: { rows: { a: 'a'.repeat(4 * PAGE_UNITS) } } };
    await assert.rejects(sender.hello(peer, body), /断开/);
    assert.deepEqual(applied, []);
    if (restart) { receiver.stop(); receiver = fresh(); }
    interrupt = false; peer = outPeer();
    await sender.hello(peer, { world: {} });
    assert.deepEqual(applied, [body]);
    assert.deepEqual(indices.slice(0, restart ? 6 : 5), restart ? [0, 1, 2, 2, 0, 1] : [0, 1, 2, 2, 3]);
  }
});

test('最后的确认丢失后重发末页，不重复合流', async t => {
  let applied = 0, drop = true, peer = { node: 'b', dc: { readyState: 'open' } };
  const sender = new ReplicaTransfers({ async directControl(_, kind, packet) {
    await receiver.receive({ from: 'a', actor: 'a', kind, body: packet }, { node: 'a' });
    if (drop) throw new Error('确认丢失');
  } });
  const receiver = new ReplicaTransfers({
    onMessage: () => { applied++; },
    directControl: (_, kind, body) => drop ? undefined : sender.receive({ from: 'b', kind, body }, peer)
  });
  t.after(() => { sender.stop(); receiver.stop(); });
  const body = { world: { tick: 1 } };
  await assert.rejects(sender.hello(peer, body), /确认丢失/);
  drop = false; peer = { node: 'b', dc: { readyState: 'open' } };
  const result = await sender.hello(peer, { world: { tick: 2 } });
  assert.equal(applied, 1);
  assert.deepEqual(result.world, body.world);
});

test('首连补发较新接触时钟时同时保留未变接触并清除已结束接触', async () => {
  const world = new World(100);
  world.data.contacts = { ongoing: { since: 25 }, ended: { since: 60 } };
  const before = world.serialize(), after = world.serialize();
  after.contactAt++;
  after.contacts = { ongoing: after.contacts.ongoing, added: { since: 100 } };
  const delta = await changesSince(before, after);
  mergeBreeding(world, delta);
  assert.deepEqual(world.data.contacts, after.contacts);
  assert.equal(world.data.contactAt, after.contactAt);
});

test('合流按鱼元归属清理空造景，同位置的两份造景各自保留', () => {
  const at = Date.now() - 1000;
  const world = new World(at), other = new World(at, world.id);
  const place = (target, x) => {
    const id = crypto.randomUUID();
    const cells = [0, 1].map(x => ({ x, y: 0, ch: '景', color: '#88aacc' }));
    assert(target.apply({ id, actor: id, kind: 'scene', t: at, x, y: 20, cost: cells.length, cells }).ok);
    return id;
  };
  const kept = place(world, 40), empty = place(world, 50), samePosition = place(other, 40);
  for (const cell of world.sceneCells(empty)) cell.kind = 'burn';
  world.merge(other.serialize());
  assert.deepEqual(Object.keys(world.data.scenes).sort(), [kept, samePosition].sort());
  assert.deepEqual(world.sceneCells(kept).map(cell => cell.id), [kept + ':0', kept + ':1']);
  assert.deepEqual(world.sceneCells(samePosition).map(cell => cell.id), [samePosition + ':0', samePosition + ':1']);
});

test('连续合流跳过未变的鱼元归属，仍与完整合流同样处理进食、掉落、归档和前台编辑', () => {
  const at = Date.now() - 10000, full = new World(at), live = new World(at, full.id);
  const fish = crypto.randomUUID(), cell = { x: 0, y: 0, ch: 'o', color: '#88aacc' };
  for (const world of [full, live]) {
    assert(world.apply({ id: fish, actor: fish, kind: 'fish', t: at, x: 40, y: 20, cost: 2, gender: 'male',
      cells: [cell, { ...cell, x: 1, ch: '鱼' }] }).ok);
    world.attachArchives(new ArchiveStore());
  }
  const loose = { ...cell, id: 'loose', kind: 'food', entity: '', born: at, created: at, path: [] };
  let tick = at, scans = 0;
  const charValues = live.charValues.bind(live);
  live.charValues = (...kinds) => { if (!kinds.length) scans++; return charValues(...kinds); };
  const merge = (chars = {}, fishes = {}, scenes = {}) => {
    const delta = { protocol: 1, roots: { ...full.data.roots }, tick: tick += 500, ops: {}, scenes, chars, fishes };
    const previous = scans;
    full.merge(delta);
    live.merge(delta, {}, 'replica');
    assert.deepEqual(live.serialize(), full.serialize());
    return scans - previous;
  };
  assert.equal(merge({ loose }), 1);
  assert.equal(merge({ loose: { ...loose, y: 1, moveAt: tick + 500 } }), 0);
  const scene = { id: 'deposit', x: 20, y: 10, posAt: tick };
  const grain = { ...loose, id: 'one', kind: 'scene', entity: scene.id, path: [{ id: 'settle', reason: 'expire', t: tick }] };
  const burn = id => ({ ...grain, id, kind: 'burn', entity: '', path: [...grain.path, { id: 'remove', reason: 'delete', t: tick }] });
  assert.equal(merge({ one: grain, two: { ...grain, id: 'two' } }, {}, { deposit: scene }), 0);
  assert.equal(merge({ one: burn('one') }), 0);
  assert(live.data.scenes.deposit);
  assert.equal(merge({ two: burn('two') }), 0);
  assert.equal(live.data.scenes.deposit, undefined);
  const meal = { ...loose, kind: 'fish', entity: fish, x: 2, path: [{ id: 'eat', reason: 'eat', target: fish, t: tick }] };
  merge({ loose: meal });
  assert.equal(live.data.fishes[fish].lastFed, meal.path[0].t);
  const archivedMealAt = tick + 100;
  function ingest(id, rows) {
    const records = Object.assign(Object.fromEntries(ARCHIVE_FIELDS.map(field => [field, {}])), rows);
    for (const world of [full, live]) {
      world.archives.addVerified({ manifest: { id }, encoded: '', raw: { records, roots: world.data.roots } });
      worldEdited(world, 'archive');
    }
  }
  ingest('income', { ops: { income: { kind: 'earn', id: 'income', actor: fish, serial: 1 } } });
  assert.equal(merge(), 0);
  ingest('feeding', { chars: { food: { path: [{ reason: 'eat', target: fish, t: archivedMealAt }] } } });
  assert.equal(merge(), 1);
  assert.equal(live.data.fishes[fish].lastFed, archivedMealAt);
  for (const world of [full, live]) {
    applyInputRows(world, [['chars', 'loose', { ...loose }]]);
    delete world.data.chars[fish + ':0'];
    simulationApplied(world, { tables: { chars: { set: [], remove: [fish + ':0'] } }, values: {} });
  }
  merge();
  assert.equal(live.data.fishes[fish], undefined);
  assert.equal(live.data.chars[fish + ':1'].kind, 'food');
});

test('一条鱼消散时仅核对它的鱼元，剩下一字的鱼仍在原位置变为鱼食', () => {
  const at = Date.now() - 10000, full = new World(at), live = new World(at, full.id);
  const lost = crypto.randomUUID(), lone = crypto.randomUUID();
  for (const [i, id] of [lost, lone].entries()) {
    const cells = [0, 1, 2].map(x => ({ x, y: 0, ch: x ? '鱼' : 'o', color: '#88aacc' }));
    for (const world of [full, live]) assert(world.apply({ id, actor: id, kind: 'fish', t: at, x: 40 + 10 * i, y: 20, cost: cells.length, cells }).ok);
  }
  let tick = at, scans = 0;
  const all = live.charValues.bind(live);
  live.charValues = (...kinds) => { if (!kinds.length) scans++; return all(...kinds); };
  function remove(ids) {
    tick += CONFIG.step;
    const chars = {};
    for (const id of ids) chars[id] = { ...full.data.chars[id], kind: 'burn', entity: '', path: [{ reason: 'ecoDeath', t: tick }] };
    const packet = { protocol: 1, roots: full.data.roots, tick, chars, fishes: {}, scenes: {}, ops: {} };
    scans = 0;
    full.merge(packet);
    live.merge(packet, {}, 'replica', true);
    assert.deepEqual(live.serialize(), full.serialize());
  }
  remove([]);
  remove([lost + ':0', lost + ':1', lost + ':2', lone + ':0']);
  assert.equal(scans, 0);
  assert.equal(live.data.fishes[lost], undefined);
  assert(live.data.fishes[lone]);
  remove([lone + ':1']);
  assert.equal(live.data.fishes[lone], undefined);
  assert.equal(live.data.chars[lone + ':2'].kind, 'food');
});

test('日常广播只读取变化行，签名时的新变化进入下一包，未知前台编辑只重建一次', async () => {
  const world = new World(100), data = world.data;
  data.fishes = { fish: { x: 1 }, resting: { x: 2 } };
  data.chars = { cell: { ch: '鱼' } };
  data.travel = { fish: { days: { today: 1 } } };
  let inform, allowScan = true, release;
  const channel = new WorldBroadcast(callback => { inform = callback; });
  const network = { live: () => [1], broadcast: (_, body) => body };
  await channel.send(network, data, 100);
  for (const field of ['fishes', 'chars', 'travel', 'scenes', 'ops', 'participants', 'chats', 'chatSources']) {
    data[field] = new Proxy(data[field], { ownKeys(table) {
      assert(allowScan, '已知变更时枚举了 ' + field);
      return Reflect.ownKeys(table);
    } });
  }
  allowScan = false;
  const mark = (field, id) => inform(world, { values: {}, tables: { [field]: { set: [[id, data[field][id]]], remove: [] } } });
  const idle = await channel.send(network, data, 1100);
  for (const field of ['fishes', 'chars', 'travel']) assert.deepEqual(idle.world[field], {});
  data.fishes.fish.x = 3;
  data.travel.fish.days.today = 2;
  mark('fishes', 'fish'); mark('fishes', 'resting'); mark('travel', 'fish');
  const held = channel.send({ ...network, broadcast: (_, body) => new Promise(resolve => { release = () => resolve(body); }) }, data, 2100);
  data.fishes.fish.x = 4; mark('fishes', 'fish');
  release();
  const first = (await held).world;
  assert.deepEqual(first.fishes, { fish: { x: 3 } });
  assert.deepEqual(first.travel, { fish: { days: { today: 2 } } });
  assert.deepEqual((await channel.send(network, data, 3100)).world.fishes, { fish: { x: 4 } });
  inform(world, null); allowScan = true;
  data.chars.cell.ch = '游';
  const rebuilt = (await channel.send(network, data, 4100)).world;
  assert.deepEqual(rebuilt.chars, { cell: { ch: '游' } }); assert.deepEqual(rebuilt.fishes, {});
  allowScan = false;
  assert.deepEqual((await channel.send(network, data, 5100)).world.chars, {});
});

const dir = (index, ids) => { const directions = []; directions[index] = ids; return directions; };

test('广播等待发送期间，鱼的父辈、普通鱼和关系记录各自保留捕获时的值', async () => {
  const world = new World(100), data = world.data;
  data.fishes = { plain: { x: 1, facing: 1 }, child: { x: 2, parents: ['p', 'q'] } };
  data.life.bonds = { 'p|q': { a: 'p', b: 'q', seconds: 1 }, old: { details: [1] } };
  let notify, release;
  const channel = new WorldBroadcast(callback => { notify = callback; });
  const network = { live: () => [1], broadcast: (_, body) => body };
  await channel.send(network, data, 100);
  data.tick = 600;
  data.fishes.plain.x = 4;
  data.fishes.child.x = 5;
  notify(world, { values: { tick: 600 }, tables: { fishes: { set: Object.entries(data.fishes), remove: [] } } });
  const expectedFish = structuredClone(data.fishes), expectedLife = structuredClone(data.life);
  const sending = channel.send({ ...network, broadcast: (_, body) => new Promise(resolve => { release = () => resolve(body); }) }, data, 600);
  data.fishes.child.parents.push('r');
  data.fishes.plain.x++;
  data.life.bonds['p|q'].seconds++;
  data.life.bonds.old.details.push(2);
  release();
  const { world: sent } = await sending;
  assert.deepEqual(sent.fishes, expectedFish);
  assert.deepEqual(sent.life, expectedLife);
});

test('连续步以增量中的鱼行序号携带泳姿，繁忙时合并状态并省略缺步泳姿', async () => {
  const channel = new WorldBroadcast(), world = new World(100), data = world.data;
  const packets = [], network = { live: () => [1], broadcast: (_, body) => { packets.push(body); return body; } };
  data.fishes = { a: { x: 1 }, b: { x: 2 } };
  await channel.send(network, data, 100);
  data.tick += CONFIG.step;
  data.fishes.b.x++;
  let release;
  const first = channel.send({ ...network, broadcast: (_, body) => {
    packets.push(body);
    return new Promise(resolve => { release = resolve; });
  } }, data, 600, undefined, dir(5, ['b', 'absent']));
  const sent = packets.at(-1);
  assert.deepEqual(sent.swims, dir(5, [0]));
  const reader = new ReplicaReader();
  let received;
  for (const page of replicaPages(sent)) received = reader.append(page.text, page.last);
  assert.deepEqual(received, JSON.parse(JSON.stringify(sent)));
  assert.equal(received.delta, true);
  assert.deepEqual(received.world.fishes, { b: { x: 3 } });
  assert(!Object.hasOwn(received.world, 'swims'));

  data.tick += CONFIG.step;
  data.fishes.a.x++;
  await channel.send(network, data, 1100, undefined, dir(5, ['a']));
  assert.equal(packets.length, 2);
  release(); await first;
  data.tick += CONFIG.step;
  data.fishes.b.x++;
  await channel.send(network, data, 1600, undefined, dir(5, ['b']));
  assert.deepEqual(packets.at(-1).world.fishes, { a: { x: 2 }, b: { x: 4 } });
  assert(!Object.hasOwn(packets.at(-1), 'swims'));
});

test('只播放同一来源相邻确认步的泳姿，跨缝可游动，转向和合流修正直接定位', () => {
  const local = new World(100).data, animation = new ReplicaSwims();
  const fish = (id, x, facing, posAt) => ({ id, x, y: 20, facing, posAt, actor: 'owner', created: 1 });
  local.fishes = { a: fish('a', 999, 1, 100), b: fish('b', 2, 1, 100), c: fish('c', 4, 1, 100), d: fish('d', 8, 1, 100) };
  const message = (tick, fishes, swims, from = 'leader', actor = 'actor', roots = local.roots) =>
    ({ from, actor, body: { delta: true, world: { tick, fishes, roots, terrain: local.terrain }, swims } });
  const apply = (packet, correct) => animation.merge(local, packet, () => {
    local.tick = Math.max(local.tick, packet.body.world.tick);
    if (local.tick === packet.body.world.tick) Object.assign(local.fishes, structuredClone(packet.body.world.fishes));
    correct?.();
  });
  assert.equal(apply(message(100, {})).directions, undefined);
  const next = message(600, {
    a: fish('a', 0, 1, 600), b: fish('b', 3, -1, 600), c: fish('c', 5, 1, 600), d: fish('d', 9, 1, 600)
  }, dir(5, [0, 1, 2, 3]));
  next.body.world.chars = { cell: { kind: 'fish', entity: 'd' } };
  assert.deepEqual(apply(next, () => { local.fishes.c.x = 6; }).directions?.flat(), ['a']);

  const started = animation.latest.startedAt;
  const archive = message(600, {}, dir(5, [0]));
  assert.deepEqual(apply(archive).directions.flat(), ['a']);
  assert.equal(animation.latest.startedAt, started, '同一步补归档不应让鱼游回起点');
  const delayed = apply(message(100, { a: fish('a', 999, 1, 100) }, dir(3, [0])));
  assert.deepEqual(delayed.directions.flat(), ['a']);
  assert.equal(delayed.tick, 600);
  assert.equal(delayed.startedAt, started, '旧包不能中断已确认的当前一步');
  assert.equal(apply(message(600, { a: fish('a', 4, 1, 600) })).directions, undefined);
  assert.equal(apply(archive).directions, undefined, '后续归档不能恢复已经纠正的路径');

  const latest = animation.latest;
  assert.equal(apply(message(100, { a: fish('a', 999, 1, 100) }, dir(5, [0]))), undefined);
  assert.equal(animation.latest, latest);
  assert.equal(local.fishes.a.x, 4);
  assert.equal(apply(message(1600, { a: fish('a', 2, 1, 1600) }, dir(5, [0]))).directions, undefined);
  assert.equal(local.fishes.a.x, 2);
  assert.deepEqual(apply(message(2100, { a: fish('a', 3, 1, 2100) }, dir(5, [0]))).directions?.flat(), ['a']);
  const changed = message(2100, {});
  changed.body.world.chars = { body: { kind: 'fish', entity: 'a' } };
  assert.equal(apply(changed).directions, undefined, '同一步内鱼体发生变化应撤销该鱼的路径');

  assert.equal(apply(message(2600, { a: fish('a', 4, 1, 2600) })).directions, undefined);
  assert.equal(apply(message(3100, { a: fish('a', 5, 1, 3100) }, dir(5, [0]), 'new leader')).directions, undefined);
  assert.equal(apply(message(3600, { a: fish('a', 6, 1, 3600) }, dir(5, [0]), 'new leader', 'new actor')).directions, undefined);
  assert.equal(apply(message(4100, { a: fish('a', 7, 1, 4100) }, dir(5, [0, 0]), 'new leader', 'new actor')).directions, undefined);
  assert.equal(apply(message(4600, { a: fish('a', 8, 1, 4600) }, dir(5, [0]), 'new leader', 'new actor', {})), undefined);
  assert.equal(animation.latest, null);
});

test('伙伴暂时等候归档提交时，后续每个连续世界步和游动路径仍按序交付，两端独立前进', async t => {
  const received = { slow: [], fast: [] }, forwarded = [], errors = [];
  const peers = ['slow', 'fast'].map(node => ({ node, confirmedReplica: 'joined' }));
  let releaseSlow;
  const hold = new Promise(resolve => { releaseSlow = resolve; });
  const receivers = new Map();
  const sender = new ReplicaTransfers({
    directControl(peer, kind, body) {
      const { replica, via } = receivers.get(peer.node);
      return Promise.resolve().then(() => {
        replica.receive({ kind, from: 'source', actor: 'actor', body }, via).then(relay => forwarded.push(relay), error => errors.push(error));
      });
    },
    close: (_, error) => errors.push(error)
  });
  t.after(() => { releaseSlow(); sender.stop(); for (const { replica } of receivers.values()) replica.stop(); });
  for (const peer of peers) receivers.set(peer.node, {
    via: { node: 'source', replicaLive: true },
    replica: new ReplicaTransfers({
      onMessage(message) {
        assert.equal(message.kind, 'world');
        received[peer.node].push(message.body);
        if (peer.node === 'slow' && message.body.world.tick === 500) return hold.then(() => true);
        return true;
      },
      directControl(_, kind, body) { return sender.receive({ kind, from: peer.node, body }, peer); }
    })
  });
  const wait = async check => {
    for (let i = 0; i < 100 && !check(); i++) await new Promise(resolve => setImmediate(resolve));
    assert(check());
  };
  sender.publishLive({ delta: true, fromTick: 0, world: { tick: 500, fishes: { a: { x: 1 } } } }, peers);
  await wait(() => received.slow.length === 1 && received.fast.length === 1);
  assert.equal(receivers.get('slow').replica.incoming.size, 1);
  await wait(() => !sender.live.has(peers[1]));
  sender.publishLive({ delta: true, fromTick: 500, swims: [null, [0]], world: { tick: 1000, chars: { c: { x: 7 } }, fishes: { a: { x: 2 } }, contacts: { aged: {} } } }, peers);
  await wait(() => received.fast.length === 2 && !sender.live.has(peers[1]));
  sender.publishLive({ delta: true, fromTick: 1000, world: { tick: 1000, archives: { chunks: { income: {} } }, ops: {} } }, peers);
  await wait(() => received.fast.length === 3 && !sender.live.has(peers[1]));
  sender.publishLive({ delta: true, fromTick: 1000, swims: [null, [0]], world: { tick: 1500, breeding: { finished: { status: 'born' } }, fishes: { b: { x: 3 } }, contacts: {} } }, peers);
  await wait(() => received.fast.length === 4 && !sender.live.has(peers[1]));
  assert.deepEqual(received.fast.map(body => body.world.tick), [500, 1000, 1000, 1500]);
  assert.equal(received.slow.length, 1);
  assert.equal(receivers.get('slow').replica.incoming.size, 1);
  releaseSlow();
  await wait(() => !sender.live.size);
  assert.deepEqual(received.slow, received.fast);
  assert.deepEqual(errors, []);
  assert(forwarded.length && forwarded.every(value => value === false));
});

test('长时间积压有界，最后的合并仍保留每次提交的独有记录', async t => {
  const peer = { node: 'slow', confirmedReplica: 'joined' }, seen = [], sender = new ReplicaTransfers({});
  let release;
  const hold = new Promise(resolve => { release = resolve; });
  sender.sendLivePacket = async (_, __, body) => {
    seen.push(body);
    if (seen.length === 1) await hold;
    return { id: crypto.randomUUID(), committed: true };
  };
  t.after(() => { release(); sender.stop(); });
  const records = {};
  for (let tick = 500; tick <= 120000; tick += 500) {
    records[tick] = tick;
    sender.publishLive({ delta: true, fromTick: tick - 500, world: { tick, ops: { [tick]: tick } } }, [peer]);
  }
  release();
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(seen.slice(0, 4).map(body => body.world.tick), [500, 1000, 1500, 2000]);
  assert.equal(seen.at(-1).world.tick, 120000);
  assert(seen.length < Object.keys(records).length);
  assert.deepEqual(Object.assign({}, ...seen.map(body => body.world.ops)), records);
});

test('定期全量接替积压增量，回执丢失会释放连接并由新连接的完整状态恢复', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const sent = [], closed = [];
  const older = { node: 'peer', confirmedReplica: 'joined' }, fresh = { node: 'peer', confirmedReplica: 'joined' };
  const sender = new ReplicaTransfers({
    directControl(peer, kind, body) { sent.push({ peer, kind, ...body }); },
    close(peer, error) { closed.push([peer, error.message]); sender.close(peer, error); }
  });
  t.after(() => sender.stop());
  const flush = () => new Promise(resolve => setImmediate(resolve));
  const ack = (peer, packet) => sender.receive({
    kind: 'replicaReceipt', from: peer.node, body: { id: packet.id, index: packet.index, next: packet.index + 1 }
  }, peer);
  sender.publishLive({ delta: true, world: { tick: 1, fishes: {} } }, [older]);
  sender.publishLive({ delta: true, world: { tick: 2, fishes: { old: { x: 2 } } } }, [older]);
  sender.publishLive({ delta: false, world: { tick: 3, fishes: { current: { x: 3 } } } }, [older]);
  sender.publishLive({ delta: true, world: { tick: 4, fishes: { current: { x: 4 } } } }, [older]);
  assert.equal(sent.length, 1);
  await ack(older, sent[0]); await flush();
  assert.equal(sent.length, 2);
  assert.deepEqual(new ReplicaReader().append(sent[1].text, true), {
    delta: false, world: { tick: 4, fishes: { current: { x: 4 } } }
  });
  sender.publishLive({ delta: true, world: { tick: 5, fishes: { current: { x: 5 } } } }, [older]);
  t.mock.timers.tick(120000); await flush();
  assert.deepEqual(closed, [[older, '伙伴应用世界增量超时']]);
  assert.equal(sent.length, 2);
  assert.equal(sender.live.size, 0);

  sender.publishLive({ delta: false, world: { tick: 6, fishes: { current: { x: 6 } } } }, [fresh]);
  await ack(older, sent[1]); await flush();
  assert(sender.live.has(fresh));
  await ack(fresh, sent[2]); await flush();
  assert.equal(sender.live.size, 0);
  assert.equal(new ReplicaReader().append(sent[2].text, true).world.fishes.current.x, 6);
});

test('实时更新的末页比中间页更早验签时仍应用完整版本并确认', async t => {
  const received = [], receipts = [];
  const peer = { node: 'source', replicaLive: true };
  const replica = new ReplicaTransfers({
    onMessage(message) { received.push(message.body); return true; },
    directControl(_, kind, body) { receipts.push({ kind, body }); }
  });
  t.after(() => replica.stop());
  const world = { tick: 500, chars: { large: { text: '鱼'.repeat(PAGE_UNITS * 20) } } };
  const pages = [...replicaPages({ delta: true, world })];
  const id = crypto.randomUUID();
  const deliver = index => replica.receive({ kind: 'replicaPage', from: peer.node, actor: 'actor',
    body: { kind: 'live', id, index, ...pages[index] } }, peer);
  await deliver(0);
  await deliver(pages.length - 1);
  assert.deepEqual(received, []);
  for (let index = 1; index < pages.length - 1; index++) await deliver(index);
  assert.deepEqual(received, [{ delta: true, world }]);
  assert.deepEqual(receipts, [{ kind: 'replicaReceipt', body: { id, index: pages.length - 1, next: pages.length } }]);
});

test('紧凑更新重建字段和鱼行顺序，切主或缺步原样发送', () => {
  const before = { tick: 500, fishes: { a: { id: 'a', actor: 'one', x: 1, parents: ['p'] }, b: { id: 'b', x: 4 } },
    chars: { x: { id: 'x', state: 'food' } }, travel: { a: { since: 500, days: { today: 2 } } },
    life: { at: 500, bonds: { 'a|b': { at: 500, seconds: 2 }, 'a|c': { at: 500, seconds: 4 } }, stories: { s: { kind: 'a' } } } };
  const body = { delta: true, swims: [[0]], world: { tick: 1000, fishes: { b: { id: 'b', x: 5 },
    a: { id: 'a', actor: 'one', x: 2, parents: ['p'] }, born: { id: 'born', x: 1 } },
    chars: { x: { state: 'burn', id: 'x' } }, travel: { a: { since: 500, days: { today: 3 } } },
    life: { at: 1000, bonds: { 'a|c': { at: 1000, seconds: 5 } }, stories: {} } } };
  const base = replicaRowBase(crypto.randomUUID(), before);
  const compact = encodeReplicaRowDelta(body, base);
  assert.equal(compact.rowBase, base.id);
  assert.deepEqual(compact.world.fishes[0], [1, 2, 5]);
  assert.deepEqual(compact.world.chars[0], ['x', body.world.chars.x]);
  const reader = new ReplicaReader();
  let received;
  for (const page of replicaPages(compact)) received = reader.append(page.text, page.last);
  assert.equal(JSON.stringify(decodeReplicaRowDelta(received, base)), JSON.stringify(body));
  assert.equal(decodeReplicaRowDelta(received, null), null);
  const skipped = { ...body, world: { ...body.world, tick: 1500 } };
  assert.equal(encodeReplicaRowDelta(skipped, base), skipped);
  const takeover = { ...body, delta: false };
  assert.equal(encodeReplicaRowDelta(takeover, base), takeover);
});

test('同一步归档和积压的多步更新都使用对方确认的行，前态有缺口或伙伴不支持时沿用原格式', () => {
  const before = { tick: 500, fishes: { a: { x: 2 }, b: { x: 1 } }, chars: { c: { owner: 'a' } }, travel: {}, life: {} };
  const base = replicaRowBase(crypto.randomUUID(), before, true);
  const packet = (fromTick, tick, fishes, chars) => ({ fromTick, delta: true, world: { ...before, tick, fishes, chars } });
  const first = packet(500, 1000, { a: { x: 3 } }, { c: { owner: 'b' } });
  const second = packet(1000, 1500, { b: { x: 4 } }, {});
  for (const edits of [packet(500, 500, {}, { c: { owner: 'b' } }), coalesceWorld(first, second)]) {
    const wire = encodeReplicaRowDelta(edits, base, true, false, true);
    assert.equal(wire.rowBase, base.id);
    const reader = new ReplicaReader(true);
    let received;
    for (const page of replicaPages(wire, true)) received = reader.append(page.text, page.last);
    assert.deepEqual(decodeReplicaRowDelta(received, base, true, false, true), edits);
    assert.equal(decodeReplicaRowDelta(received, null, true, false, true), null);
    assert.throws(() => decodeReplicaRowDelta(received, base, true), /不连续/);
    assert.equal(encodeReplicaRowDelta(edits, base, true), edits);
    for (const bad of [{ ...edits, fromTick: 1000 }, { ...edits, world: { ...edits.world, tick: 751 } }]) {
      assert.equal(encodeReplicaRowDelta(bad, base, true, false, true), bad);
    }
  }
});

for (const frames of [false, true]) test(`一端遗失基准时原格式重发，随后恢复${frames ? '实时帧' : '旧伙伴格式'}`, async t => {
  const peer = { node: 'follower', replicaLive: true, replicaRows: true, replicaFrames: frames, confirmedReplica: 'joined' };
  const via = { node: 'leader', replicaLive: true, replicaRows: true, replicaFrames: frames };
  const received = [], packets = [], errors = [];
  const sender = new ReplicaTransfers({
    directControl(_, kind, body) {
      packets.push(JSON.parse(body.text.split('\n')[0])[1]);
      return receiver.receive({ kind, body, from: via.node, actor: 'publisher' }, via);
    },
    close(_, error) { errors.push(error); }
  });
  const receiver = new ReplicaTransfers({
    onMessage(message) { received.push(message.body.world); return true; },
    directControl(_, kind, body) { return sender.receive({ kind, body, from: peer.node }, peer); }
  });
  t.after(() => { sender.stop(); receiver.stop(); });
  const publish = async tick => {
    sender.publishLive({ delta: true, world: { tick, fishes: { a: { id: 'a', x: tick / 500 } } } }, [peer]);
    for (let i = 0; i < 100 && sender.live.size; i++) await new Promise(resolve => setImmediate(resolve));
    assert.equal(sender.live.size, 0);
  };
  await publish(500);
  receiver.rowsReceived.delete(via);
  await publish(1000);
  await publish(1500);
  assert.deepEqual(received.map(world => [world.tick, world.fishes.a.x]), [[500, 1], [1000, 2], [1500, 3]]);
  assert.deepEqual(packets.map(packet => !!packet.rowBase), [false, true, false, true]);
  assert.deepEqual(packets.map(packet => !!packet.frameRows), [false, frames, false, frames]);
  assert.deepEqual(errors, []);
});

test('实时帧保留隔步行程、关系顺序、异常旧格式和接触记录，失去确认后的序号不可用', () => {
  const fishes = { a: { id: 'a' }, b: { id: 'b' }, c: { id: 'c' } };
  const day = '1970-01-01', days = { '1969-12-31': 9, [day]: 2 };
  const bond = (a, b, at) => ({ a, b, seconds: 4, at, lastNear: at, run: 1 });
  const roots = { test: 1 }, terrain = { seed: 42 }, stories = { one: { text: '鱼' } };
  const first = { tick: 500, roots, terrain, fishes, travel: { a: { since: 1, days } }, life: { at: 500, bonds: {}, stories } };
  const initial = replicaRowBase(crypto.randomUUID(), first, true);
  const second = { ...first, fishes: { ...fishes }, tick: 1000, travel: {}, life: { at: 1000, stories, bonds: { 'a|b': bond('a', 'b', 1000) } } };
  const base = replicaRowBase(crypto.randomUUID(), second, true, initial);
  const body = { delta: true, world: { ...second, fishes: { ...fishes }, tick: 1500,
    travel: { a: { since: 1, days: { ...days, [day]: 5 } } }, contactAt: 1500,
    contacts: { 'b|a': { male: 'b', female: 'a', since: 1450, lastAt: 1500 }, old: { extra: true } },
    life: { at: 1500, stories, bonds: { 'a|c': bond('a', 'c', 1500), 'a|b': bond('a', 'b', 1500), old: { custom: true } } } } };
  const compact = encodeReplicaRowDelta(body, base, true);
  assert.equal(compact.world.roots, true);
  assert.equal(compact.world.terrain, true);
  assert.equal(compact.world.life.stories, true);
  assert.deepEqual(compact.world.travel, [[0, -1, 5]]);
  assert.deepEqual(compact.world.life.bonds, [['a|c', bond('a', 'c', 1500)], [0, 24, 1500, 1500], ['old', { custom: true }]]);
  assert.deepEqual(compact.world.contacts, [[1, 0, 1450], ['old', { extra: true }]]);
  const stream = [...replicaPages(compact, true)];
  assert.equal(stream.length, 1);
  assert.throws(() => new ReplicaReader().append(stream[0].text, true));
  const received = new ReplicaReader(true).append(stream[0].text, true);
  assert.deepEqual(decodeReplicaRowDelta(received, base, true), body);
  assert.throws(() => decodeReplicaRowDelta(received, base, false));
  for (const invalid of [{ travel: [[14, -1, 5]] }, { contacts: [[0, 22, 1250]] }, { fishes: [[0, -64]] },
                         { life: { bonds: [[-1, 12, 15, 2, 3]] } }, { contacts: [[1, 0, 1450], [1, 0, 1450]] }]) {
    assert.throws(() => decodeReplicaRowDelta({ ...compact, world: { ...compact.world, ...invalid } }, base, true));
  }
  assert.equal(replicaRowBase(crypto.randomUUID(), { tick: 1500, fishes: {} }, true, base).travel.size, 0);
  assert.equal(decodeReplicaRowDelta(received, initial, true), null);
});

test('连续工作线程更新保留旧快照，将完整位置与稀疏字符变更交付伙伴', async () => {
  let notify;
  const sender = new WorldBroadcast(callback => { notify = callback; }), world = new World(100), data = world.data;
  const sink = { live: () => [1], broadcast: (_, body) => body };
  data.fishes.a = { id: 'a', x: 1, y: 2, facing: 1, cx: 1, cy: 2, posAt: 100, parents: ['p'] };
  data.chars.c = { id: 'c', x: 1, path: ['north'], old: true };
  const still = data.chars.still = { id: 'still', x: 4, path: ['east'] };
  const first = await sender.send(sink, data, 100);
  data.tick += CONFIG.step;
  const { a } = data.fishes, { c } = data.chars;
  a.x = a.cx = 2; a.posAt = data.tick;
  c.x = 2; c.new = { info: 'retained' }; delete c.old;
  notify(world, { values: { tick: data.tick }, tables: { fishes: { set: [['a', a]], remove: [] }, chars: { set: [['c', c], ['still', still]], remove: [] } },
    workerChanges: { values: { tick: data.tick }, tables: { fishes: { set: [0], remove: [], motion: Float64Array.of(2, 2, 1, 2, 2) },
      chars: { set: [['c', { x: 2, new: c.new }, ['old']], ['still', { x: 4, path: ['east'] }, ['absent']]] } } } });
  const next = await sender.send(sink, data, 200);
  const base = replicaRowBase(crypto.randomUUID(), first.world, true), encoded = encodeReplicaRowDelta(next, base, true);
  assert(encoded.world.fishes[0][1] < 0);
  const poses = committedStepFields.get(next.world).poses;
  assert(poses);
  replicaRowBase(crypto.randomUUID(), next.world, true, base);
  assert.equal(poses.materialized, undefined);
  const packed = encodeReplicaRowDelta(next, base, true, true);
  assert.equal(typeof packed.world.fishes.poses, 'string');
  assert.equal(encodeReplicaRowDelta(next, base, true, true).world.fishes, packed.world.fishes);
  assert.throws(() => decodeReplicaRowDelta(packed, base, true, false));
  for (const bytes of [[], [1], [0, 0], [32], [64], [1, 0, 0, 0, 0, 0, 0, 248, 127]]) {
    const fish = { poses: Uint8Array.from(bytes).toBase64() };
    assert.throws(() => decodeReplicaRowDelta({ ...packed, world: { ...packed.world, fishes: fish } }, base, true, true));
  }
  assert.deepEqual(decodeReplicaRowDelta(packed, base, true, true), next);
  assert.deepEqual(decodeReplicaRowDelta(encoded, base, true), next);
  a.parents.push('later'); c.new.info = 'later';
  assert.deepEqual(first.world.fishes.a.parents, ['p']);
  assert.equal(first.world.fishes.a.x, 1);
  assert.deepEqual(next.world.fishes.a.parents, ['p']);
  assert.deepEqual(Object.keys(next.world.chars), ['c']);
  assert.deepEqual(next.world.chars.c, { id: 'c', x: 2, path: ['north'], new: { info: 'retained' } });
  // A foreground correction at the same clock compares against the last actual
  // motion rather than the cold columns saved before the worker started.
  a.x = 1; a.parents.pop();
  notify(world, null);
  const corrected = await sender.send(sink, data, 300);
  assert.equal(corrected.world.fishes.a.x, 1);
  assert.equal(next.world.fishes.a.x, 2);
  const terrain = data.terrain = { ...data.terrain, seed: 'changed-at-boundary' };
  notify(world, { values: { terrain }, tables: {} });
  data.tick += CONFIG.step;
  notify(world, { values: { tick: data.tick }, tables: {}, workerChanges: { values: { tick: data.tick }, tables: {} } });
  assert.deepEqual((await sender.send(sink, data, 400)).world.terrain, terrain);
});

test('签名收入、同格前台输入和已归档删除可随下一步交付，并保留最终记录', async () => {
  const world = new World(100, 'sea', { populate: false, ambient: false }), { data } = world;
  let notify;
  const sender = new WorldBroadcast(fn => { notify = fn; });
  const sink = { live: () => [1], broadcast: (_, body) => body };
  const fish = { id: 'f', x: 1, y: 9, facing: 1, cx: 1, cy: 9, posAt: data.tick };
  const letter = data.chars.letter = { id: 'letter', ch: '鱼', data: { from: '旧' } };
  const burn = data.chars.burn = { id: 'burn', ch: '迹', kind: 'burn' };
  data.fishes.f = fish;
  data.ops.retired = { id: 'retired', kind: 'earn' };
  const first = await sender.send(sink, data, 100), base = replicaRowBase(crypto.randomUUID(), first.world, true);

  const earn = data.ops.earn = { id: 'earn', kind: 'earn', proof: { signature: 'signed' } };
  data.participants.p = '归档员';
  const edited = data.chars.letter = { ...letter, data: { from: '输入' } };
  notify(world, { values: {}, tables: {
    ops: { set: [['earn', earn]], remove: [] },
    participants: { set: [['p', '归档员']], remove: [] },
    chars: { set: [['letter', edited]], remove: [] }
  } });

  delete data.ops.retired;
  delete data.chars.burn;
  notify(world, { values: {}, tables: {
    ops: { set: [], remove: ['retired'] }, chars: { set: [], remove: ['burn'] }
  } });
  const tick = data.tick += CONFIG.step;
  const pose = data.fishes.f = { ...fish, x: 2, cx: 2, posAt: tick };
  const finalLetter = data.chars.letter = { ...edited, ch: '海' };
  notify(world, { values: { tick }, tables: {
    fishes: { set: [['f', pose]], remove: [] },
    chars: { set: [['letter', finalLetter]], remove: [] }
  }, workerChanges: { values: { tick }, tables: {
    fishes: { set: [0], remove: [], motion: Float64Array.of(2, 9, 1, 2, 9) },
    chars: { set: [['letter', { ch: '海' }, undefined]] }
  } } });

  const next = await sender.send(sink, data, tick), encoded = encodeReplicaRowDelta(next, base, true, true);
  assert.equal(typeof encoded.world.fishes.poses, 'string');
  const received = decodeReplicaRowDelta(encoded, base, true, true);
  assert.deepEqual(received, next);
  assert.deepEqual(received.world.fishes, data.fishes);
  assert.deepEqual(received.world.chars, { letter: finalLetter });
  assert.deepEqual(received.world.ops, { earn });
  assert.deepEqual(received.world.participants, { p: '归档员' });
  finalLetter.data.from = '后续编辑';
  earn.proof.signature = '后续编辑';
  assert.equal(next.world.chars.letter.data.from, '输入');
  assert.equal(next.world.ops.earn.proof.signature, 'signed');
  assert.equal(first.world.chars.letter.ch, '鱼');
  assert.deepEqual(first.world.chars.burn, burn);
});

test('游动发布按伙伴确认的鱼序编码，保留乱序数值列和同一步的完整记录', async () => {
  const world = new World(100, 'sea', { populate: false, ambient: false }), { data } = world;
  let notify;
  const sender = new WorldBroadcast(fn => { notify = fn; });
  const sink = { live: () => [1], broadcast: (_, body) => body };
  const ids = ['a', 'b', 'c', 'd'];
  for (const id of ids) data.fishes[id] = { id, x: 0, y: 3, facing: 1, cx: 0, cy: 0, posAt: data.tick };
  const first = await sender.send(sink, data, 100);
  let base = replicaRowBase(crypto.randomUUID(), first.world, true);

  async function play(order, x) {
    const tick = data.tick += CONFIG.step;
    const set = [], motion = [];
    for (const [i, index] of order.entries()) {
      const id = ids[index], before = data.fishes[id];
      const row = data.fishes[id] = { ...before, x: x + i, posAt: tick };
      if (x === 10 && id === 'b') { row.name = '新名字'; set.push([id, row]); }
      else if (x === 10 && id === 'c') set.push([id, { x: row.x, posAt: tick }, undefined]);
      else { set.push(index); motion.push(row.x, row.y, row.facing, row.cx, row.cy); }
    }
    const tables = { fishes: { set: order.map(index => [ids[index], data.fishes[ids[index]]]), remove: [] } };
    const values = { tick };
    notify(world, { values, tables, workerChanges: { values, tables: { fishes: { set, motion: Float64Array.from(motion), remove: [] } } } });
    const sent = await sender.send(sink, data, tick);
    for (const bytes of [false, true]) {
      const encoded = encodeReplicaRowDelta(sent, base, true, bytes);
      assert.deepEqual(decodeReplicaRowDelta(encoded, base, true, bytes).world.fishes, data.fishes);
    }
    base = replicaRowBase(crypto.randomUUID(), sent.world, true, base);
    return sent;
  }

  const previous = await play([3, 2, 0, 1], 10);
  await play([1, 3, 2, 0], 20);
  assert.deepEqual(Object.values(previous.world.fishes).map(({ x }) => x), [12, 13, 11, 10]);
  assert.equal(previous.world.fishes.b.name, '新名字');
});

test('发布缺口锁住只覆盖较晚时刻的包，合包保留最早覆盖时刻', () => {
  const recovery = new ReplicaRecovery(), actor = 'host', from = 'direct';
  const packet = (fromTick, tick) => ({ delta: true, fromTick, world: { tick, travel: {} } });
  const peer = { actor, from };
  const merged = coalesceWorld(packet(1000, 1500), packet(1500, 2000));
  assert.equal(merged.fromTick, 1000);
  assert.equal(recovery.gap({ ...peer, body: merged }, 1000), false);
  assert.throws(() => recovery.gap({ ...peer, body: packet(2500, 2000) }, 1000));
  assert.equal(recovery.gap({ ...peer, body: merged }, 500), true);
  assert.equal(recovery.request(peer).to, from);
});

test('跨日和停游后继续累计时，已签名的历史行程和较早的伙伴基准仍各自固定', async () => {
  let notify;
  const midnight = Date.parse('2026-11-28T00:00:00+08:00'), world = new World(midnight - 1000);
  const { data } = world, sender = new WorldBroadcast(fn => { notify = fn; });
  const sink = { live: () => [1], periodicWorldRequired: () => false, broadcast: (_, body) => body };
  data.fishes.a = { id: 'a', x: 0 };
  const firstDay = '2026-11-27', nextDay = '2026-11-28';
  data.travel.a = { since: 100, days: { [firstDay]: 12 } };
  const initial = await sender.send(sink, data);
  let base = replicaRowBase(crypto.randomUUID(), initial.world, true), received = base;
  const retained = [];
  async function publish(day, distance) {
    data.tick += 500;
    const tick = data.tick;
    const fishes = { set: [['a', { id: 'a', x: tick }]], remove: [] };
    data.fishes.a = fishes.set[0][1];
    if (day) data.travel.a.days[day] = distance;
    const update = day ? { travel: { set: [['a', data.travel.a]], remove: [] } } : {};
    const raw = day ? { travel: { set: [['a', day, distance]], remove: [] } } : {};
    notify(world, { tables: { fishes, ...update }, values: { tick }, workerChanges: { tables: { fishes, ...raw }, values: { tick } } });
    const body = await sender.send(sink, data), encoded = encodeReplicaRowDelta(body, base, true, true);
    const decoded = decodeReplicaRowDelta(encoded, received, true, true);
    assert.deepEqual(decoded, body);
    if (day) assert.deepEqual(decoded.world.travel.a, data.travel.a);
    const id = crypto.randomUUID();
    base = replicaRowBase(id, body.world, true, base);
    received = replicaRowBase(id, decoded.world, true, received);
    retained.push([body, received]);
  }
  await publish(firstDay, 13); await publish(nextDay, 1); await publish(); await publish(nextDay, 3);
  assert.deepEqual(retained[0][0].world.travel.a.days, { [firstDay]: 13 });
  assert.deepEqual(retained[1][1].travel.get('a').days, { [firstDay]: 13, [nextDay]: 1 });
  assert.deepEqual(received.travel.get('a').days, { [firstDay]: 13, [nextDay]: 3 });
});

test('游动顺序与收包顺序不同，亲鱼、进食与旧字段例外仍共用同一份位置帧', async () => {
  let notify;
  const sender = new WorldBroadcast(fn => { notify = fn; });
  const world = new World(100, 'sea', { populate: false, ambient: false }), data = world.data;
  const sink = { live: () => [1], broadcast: (_, body) => body };
  const ids = ['z', 'a', 'b'];
  for (const id of ids) data.fishes[id] = { id, x: 1, y: 4, facing: 1, cx: 0, cy: 0, posAt: data.tick };
  data.fishes.a.cx = 0.9;
  let previous = await sender.send(sink, data, 100), base = replicaRowBase(crypto.randomUUID(), previous.world, true);
  const first = previous.world.fishes.z;
  const initial = base, updates = [];
  for (let step = 1; step <= 2; step++) {
    const tick = data.tick += CONFIG.step;
    const a = data.fishes.a = { ...data.fishes.a, x: step + 1, cx: 1e-18, posAt: tick };
    const b = data.fishes.b = { ...data.fishes.b, x: step + 2, posAt: tick };
    const z = data.fishes.z = { ...data.fishes.z, x: step + 3, posAt: tick, lastFed: 600, cx: 0 };
    let raw;
    if (step === 1) {
      delete z.cx;
      raw = { set: [1, ['b', { x: b.x, posAt: tick }, undefined], ['z', { ...z }, ['cx']]],
        motion: Float64Array.of(a.x, a.y, a.facing, a.cx, a.cy), remove: [] };
    } else raw = { set: [1, 2, 0],
      motion: Float64Array.from([a, b, z].flatMap(f => [f.x, f.y, f.facing, f.cx, f.cy])), remove: [] };
    notify(world, { values: { tick }, tables: { fishes: { set: [['a', a], ['b', b], ['z', z]], remove: [] } },
      workerChanges: { values: { tick }, tables: { fishes: raw } } });
    const next = await sender.send(sink, data, tick);
    updates.push(next);
    const frame = committedStepFields.get(next.world).poses, encoded = encodeReplicaRowDelta(next, base, true);
    assert(frame);
    assert.equal(frame.materialized, undefined);
    assert(encoded.world.fishes[1][1] < 0 && encoded.world.fishes[2][1] < 0);
    const decoded = decodeReplicaRowDelta(encoded, base, true);
    assert.deepEqual(decoded.world.fishes, data.fishes);
    const packed = encodeReplicaRowDelta(next, base, true, true);
    assert.deepEqual(decodeReplicaRowDelta(packed, base, true, true), decoded);
    const transitions = encodeReplicaRowDelta(next, base, true, true, true, true);
    assert.equal(typeof transitions.world.fishes.moves, 'string');
    if (step === 1) assert.deepEqual(transitions.world.fishes.literals, [1e-18]);
    const restored = decodeReplicaRowDelta(transitions, base, true, true, true, true);
    assert.deepEqual(restored, decoded);
    assert.equal(replicaFishIds(restored.world), base.fishIds);
    assert.throws(() => decodeReplicaRowDelta(transitions, base, true, true));
    const corrupt = structuredClone(transitions);
    corrupt.world.fishes.increments = [];
    assert.throws(() => decodeReplicaRowDelta(corrupt, base, true, true, true, true));
    assert.deepEqual(Object.keys(decoded.world.fishes), ids);
    if (step === 2) assert.equal(Object.hasOwn(previous.world.fishes.z, 'cx'), false);
    base = replicaRowBase(crypto.randomUUID(), next.world, true, base);
    previous = next;
  }
  assert.equal(first.x, 1);
  assert.equal(first.lastFed, undefined);
  const combined = coalesceWorld(...updates);
  const wire = encodeReplicaRowDelta(combined, initial, true, true, true, true);
  assert.deepEqual(decodeReplicaRowDelta(wire, initial, true, true, true, true).world.fishes, data.fishes,
    '补发跨过进食等静态字段变化时，仍须保留中间步的新字段');
});

function pendingPublication(transfers, peer) {
  const queue = transfers.live.get(peer)?.pending ?? [];
  assert(queue.length <= 1);
  return queue[0];
}

test('漏掉一次发布的伙伴直接补足上一帧独有的行程，不必等待重新加入', () => {
  const transfers = new ReplicaTransfers({}), peer = {}, other = {};
  const packet = (fromTick, tick, travel) => ({ delta: true, fromTick, world: { tick, travel } });
  const a = packet(0, 500, {}), missing = packet(500, 1000, { resting: { since: 0, days: { today: 3 } } });
  const next = packet(1000, 1500, { swimmer: { since: 0, days: { today: 1 } } });
  transfers.publishLive(a, [peer, other]);
  transfers.live.clear();
  transfers.stageLive(missing, [peer, other]);
  transfers.publishLive(missing, [other]);
  transfers.live.clear();
  transfers.stageLive(next, [peer, other]);
  transfers.publishLive(next, [peer, other]);
  assert.deepEqual(pendingPublication(transfers, peer), { ...next, fromTick: 500, world: { tick: 1500, travel: { ...missing.world.travel, ...next.world.travel } } });
  assert.equal(pendingPublication(transfers, other), next);
});

test('归档多次发布同一步，漏收这一步的伙伴仍能在下一步取得全部变化', async () => {
  const { data } = new World(100), sender = new WorldBroadcast(), transfers = new ReplicaTransfers({});
  const peer = {}, other = {};
  const sink = { live: () => [peer, other], stageWorld: packet => transfers.stageLive(packet, [peer, other]), broadcast(_, packet) {
    transfers.publishLive(packet, data.tick === 1100 ? [other] : [peer, other]);
  } };
  const publish = async tick => {
    data.tick = tick;
    await sender.send(sink, data, tick);
    const pending = [peer, other].map(p => pendingPublication(transfers, p));
    transfers.live.clear();
    return pending;
  };
  await publish(100);
  await publish(600);
  data.travel.one = { since: 0, days: { today: 3 } };
  await publish(1100);
  data.participants.reader = '读者';
  await publish(1100);
  data.participants.writer = '作者';
  await publish(1100);
  const [recovered, current] = await publish(1600);
  assert.equal(recovered.fromTick, 600);
  assert.deepEqual(recovered.world.travel.one, data.travel.one);
  assert.deepEqual(recovered.world.participants, { reader: '读者', writer: '作者' });
  assert.equal(current.fromTick, 1100);
  assert.deepEqual(current.world.participants, {});
});

test('伙伴已解码但未提交时保留欠下的记录，下一次更新补齐且不空转重发', async t => {
  const peer = { node: 'reader', confirmedReplica: 'hello', replicaLive: true };
  const origin = { node: 'writer', replicaLive: true };
  const received = [], receipts = [], failures = [];
  const sender = new ReplicaTransfers({
    directControl(_, kind, body) { return receiver.receive({ from: origin.node, kind, body }, origin); },
    close(_, error) { failures.push(error); }
  });
  const receiver = new ReplicaTransfers({
    onMessage(message) { received.push(message.body); if (received.length > 1) return true; },
    directControl(_, kind, body) { receipts.push(body); return sender.receive({ from: peer.node, kind, body }, peer); }
  });
  t.after(() => { sender.stop(); receiver.stop(); });
  const publish = (fromTick, tick, ops) => sender.publishLive({ delta: true, fromTick, world: { tick, ops } }, [peer]);
  publish(0, 500, { old: 1 });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(received.length, 1);
  assert.equal(receipts[0].committed, false);
  assert.equal(sender.live.get(peer).running, false);
  publish(500, 1000, { recent: 2 });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(received[1].fromTick, 0);
  assert.deepEqual(received[1].world.ops, { old: 1, recent: 2 });
  assert.equal(receipts[1].committed, undefined);
  assert.equal(sender.live.size, 0);
  assert.deepEqual(failures, []);
});

test('修复只占用该伙伴的实时通道，取全海和等待确认期间的增量一起接在后面', async () => {
  const transfers = new ReplicaTransfers({});
  const peer = { confirmedReplica: 'known', replicaCatchingUp: true }, other = {};
  const packet = (fromTick, tick, id) => ({ delta: true, fromTick, world: { tick, ops: { [id]: tick } } });
  const full = { delta: false, request: 'request', world: { tick: 1000 } };
  let releaseCapture, acknowledgeFull, startedSending;
  const sent = [], sending = new Promise(resolve => { startedSending = resolve; });
  transfers.sendLivePacket = async (target, _, body) => {
    assert.equal(target, peer);
    sent.push(body);
    if (body === full) { startedSending(); await new Promise(resolve => { acknowledgeFull = resolve; }); }
    return { id: crypto.randomUUID(), committed: true };
  };
  transfers.repairLive(peer, () => new Promise(resolve => { releaseCapture = () => resolve(full); }));
  const lane = transfers.live.get(peer);
  const running = transfers.sendLive(peer, lane);
  transfers.repairLive(peer, () => assert.fail('同一个伙伴只需要一次全海'));
  transfers.publishLive(packet(1000, 1500, 'a'), [peer]);
  releaseCapture();
  await sending;
  transfers.publishLive(packet(1500, 2000, 'b'), [peer, other]);
  assert.equal(pendingPublication(transfers, other).fromTick, 1500);
  assert.deepEqual(sent, [full]);
  acknowledgeFull();
  await running;
  assert.deepEqual(sent, [full, { delta: true, fromTick: 1000, world: { tick: 2000, ops: { a: 1500, b: 2000 } } }]);
});

test('伙伴已收到游动却错过同一步的收入，下一步仍会带上这笔收入', () => {
  const transfers = new ReplicaTransfers({}), peer = {}, other = {};
  const peers = [peer, other];
  const publish = (body, recipients) => {
    transfers.stageLive(body, peers);
    transfers.publishLive(body, recipients);
    const result = peers.map(peer => pendingPublication(transfers, peer));
    transfers.live.clear();
    return result;
  };
  publish({ delta: true, fromTick: 500, world: { tick: 1000, ops: {} } }, peers);
  publish({ delta: true, fromTick: 1000, world: { tick: 1000, ops: { income: 1 } } }, [other]);
  const [missed, current] = publish({ delta: true, fromTick: 1000, world: { tick: 1500, ops: {} } }, peers);
  assert.deepEqual(missed.world.ops, { income: 1 });
  assert.deepEqual(current.world.ops, {});
  transfers.stageLive({ delta: true, fromTick: 1500, world: { tick: 1500, ops: { oldSea: 1 } } }, [peer, other]);
  transfers.close(peer, new Error('断线'));
  transfers.discardPendingLive();
  const fresh = { delta: true, fromTick: 3000, world: { tick: 3500, ops: {} } };
  transfers.publishLive(fresh, [peer, other]);
  for (const target of [peer, other]) assert.equal(pendingPublication(transfers, target), fresh);
});

test('仅对确认同一关系基准的伙伴发送区间，新增行与延续行均还原到原序', async () => {
  const world = new World(1000), { data } = world;
  data.life.at = 500;
  data.life.bonds = { 'a|b': { a: 'a', b: 'b', seconds: 2.001, at: 500, lastNear: 500, run: 1.001 } };
  const sink = { live: () => [1], broadcast: (_, body) => body };
  let notify;
  const sender = new WorldBroadcast(fn => { notify = fn; }), first = await sender.send(sink, data, 1000);
  const base = replicaRowBase(crypto.randomUUID(), first.world, true);
  const bonds = { at: 1500, keys: ['a|c'], intervals: { before: 1, length: 2, kept: Uint8Array.of(1), added: Uint8Array.of(1) } };
  data.tick = 1500;
  data.life = { ...data.life, at: 1500, bonds: {
    'a|c': { a: 'a', b: 'c', seconds: 1, at: 1500, lastNear: 1500, run: 0 },
    'a|b': { a: 'a', b: 'b', seconds: 2.001 + 1, at: 1500, lastNear: 1500, run: 1.001 + 1 } } };
  notify(world, { tables: {}, values: { tick: 1500, life: data.life },
    workerChanges: { tables: {}, values: { tick: 1500 }, life: { properties: [{ at: 1500 }], bonds } } });
  const next = await sender.send(sink, data, 1500), wire = encodeReplicaRowDelta(next, base, true);
  assert.deepEqual(wire.world.life.bonds, { before: 1, length: 2, kept: [1], added: [1], keys: ['a|c'] });
  const received = decodeReplicaRowDelta(wire, base, true);
  assert.deepEqual(received.world.life.bonds, data.life.bonds);
  const sentBase = replicaRowBase(crypto.randomUUID(), next.world, true);
  const receivedBase = replicaRowBase(sentBase.id, received.world, true);
  const firstFrame = committedStepFields.get(next.world).bondFrame;
  assert.equal(firstFrame.materialized, undefined);
  data.tick = 2000;
  notify(world, { tables: {}, values: { tick: 2000 }, workerChanges: { tables: {}, values: { tick: 2000 } } });
  const same = await sender.send(sink, data, 2000), sameWire = encodeReplicaRowDelta(same, sentBase, true);
  assert.equal(sameWire.world.life.bonds, true);
  const sameReceived = decodeReplicaRowDelta(sameWire, receivedBase, true);
  assert.deepEqual(sameReceived.world.life.bonds, data.life.bonds);
  const acrossPause = encodeReplicaRowDelta(coalesceWorld(next, same), base, true, true, true);
  assert.deepEqual(acrossPause.world.life.bonds, wire.world.life.bonds, '跳过半秒时仍可沿用对方已确认的一秒关系区间');
  assert.deepEqual(decodeReplicaRowDelta(acrossPause, base, true, true, true).world.life.bonds, data.life.bonds);
  const sameBase = replicaRowBase(crypto.randomUUID(), same.world, true);
  const finalBase = replicaRowBase(sameBase.id, sameReceived.world, true);
  const changed = { at: 2500, keys: ['a|d'], intervals: { before: 2, length: 2, kept: Uint8Array.of(2), added: Uint8Array.of(2) } };
  const before = data.life.bonds['a|b'];
  data.tick = 2500;
  data.life = { ...data.life, at: 2500, bonds: {
    'a|b': { ...before, seconds: before.seconds + 1, at: 2500, lastNear: 2500, run: before.run + 1 },
    'a|d': { a: 'a', b: 'd', seconds: 1, at: 2500, lastNear: 2500, run: 0 } } };
  notify(world, { tables: {}, values: { tick: 2500, life: data.life },
    workerChanges: { tables: {}, values: { tick: 2500 }, life: { properties: [{ at: 2500 }], bonds: changed } } });
  const last = await sender.send(sink, data, 2500), lastWire = encodeReplicaRowDelta(last, sameBase, true);
  assert.deepEqual(lastWire.world.life.bonds, { before: 2, length: 2, kept: [2], added: [2], keys: ['a|d'] });
  assert.equal(decodeReplicaRowDelta(lastWire, receivedBase, true), null);
  const canonical = decodeReplicaRowDelta(lastWire, finalBase, true);
  assert.deepEqual(canonical.world.life.bonds, data.life.bonds);
  assert.deepEqual(Object.keys(canonical.world.life.bonds), ['a|b', 'a|d']);
  assert.equal(firstFrame.materialized, undefined);
  const lastFrame = committedStepFields.get(last.world).bondFrame;
  assert.equal(lastFrame.materialized, undefined);
  const retransmit = encodeReplicaRowDelta(last, finalBase, true);
  assert(Array.isArray(retransmit.world.life.bonds));
  assert.deepEqual(decodeReplicaRowDelta(retransmit, finalBase, true).world.life.bonds, data.life.bonds);
  const legacy = replicaRowBase(sameBase.id, same.world);
  assert.deepEqual(decodeReplicaRowDelta(encodeReplicaRowDelta(last, legacy), legacy).world.life.bonds, data.life.bonds);
  data.life.bonds['a|b'].seconds++;
  assert.deepEqual(structuredClone(last.world).life.bonds, canonical.world.life.bonds);
  wire.world.life.bonds.before = 2;
  assert.throws(() => decodeReplicaRowDelta(wire, base, true));
});

test('已确认直连持续发差量，归档删除后回收比较基线，旧网状成员仍定期补齐', async () => {
  let notify, legacy = false;
  const channel = new WorldBroadcast(callback => { notify = callback; });
  const world = new World(100), data = world.data;
  const record = { id: 'cold', kind: 'fish' };
  const network = { live: () => [1], periodicWorldRequired: () => legacy, broadcast: (_, body) => body };
  data.ops.cold = record;
  assert.equal((await channel.send(network, data, 100)).delta, false);
  assert(channel.previous.rows.ops.has('cold'));
  delete data.ops.cold;
  notify(world, { values: {}, tables: { ops: { set: [], remove: ['cold'] } } });
  const afterArchive = await channel.send(network, data, 31000);
  assert.equal(afterArchive.delta, true);
  assert.deepEqual(afterArchive.world.ops, {});
  assert(!channel.previous.rows.ops.has('cold'));

  data.ops.cold = record;
  notify(world, { values: {}, tables: { ops: { set: [['cold', record]], remove: [] } } });
  assert.deepEqual((await channel.send(network, data, 32000)).world.ops, { cold: record });
  legacy = true;
  const repair = await channel.send(network, data, 33000);
  assert.equal(repair.delta, false);
  assert.deepEqual(repair.world.ops, { cold: record });
});

test('选主期间跳过的更新只向原发布者补齐，较早的全量及其他发布者不清除等待', () => {
  const recovery = new ReplicaRecovery();
  const packet = (from, actor, tick) => ({ from, actor, body: { world: { tick } } });
  const source = tick => packet('original-publisher', 'original-actor', tick);
  recovery.ignore(source(100));
  assert.equal(recovery.request(packet('other', 'other-actor', 200), 1000), undefined);
  const first = recovery.request(source(200), 1000);
  assert.equal(first.to, 'original-publisher');
  assert.match(first.request, /^[0-9a-f-]{36}$/i);
  assert.equal(recovery.request(source(200), 2000), undefined);

  recovery.covered(packet('other', 'other-actor', 900), first.request);
  recovery.covered(packet('original-publisher', 'other-actor', 900), first.request);
  recovery.covered(source(99), first.request);
  recovery.ignore(source(100));
  recovery.covered(source(250), first.request);
  const latest = recovery.request(source(300), 6000);
  assert.equal(latest.to, 'original-publisher');
  assert.notEqual(latest.request, first.request);
  recovery.covered(source(300), latest.request);
  assert.equal(recovery.request(source(400), 12000), undefined);

  recovery.ignore(source(500));
  recovery.covered(source(500));
  assert.equal(recovery.request(source(600), 13000).to, 'original-publisher');
  recovery.covered(source(550));
  assert.equal(recovery.request(source(600), 19000), undefined);
  recovery.ignore(source(700));
  const direct = recovery.request(source(700), 20000);
  recovery.ignore(source(750));
  recovery.covered(source(700), direct.request, true);
  assert(recovery.missed.has('original-publisher'));
  recovery.covered(source(750), direct.request, true);
  assert.equal(recovery.request(source(800), 26000), undefined);
});

test('已确认的每条鱼按原行序相对累计，绝对修正、旧格式、跨日和本地分支仍可合流', () => {
  const start = Date.parse('2026-11-27T23:59:59.500+08:00'), day = '2026-11-28', yesterday = '2026-11-27';
  const ids = ['straight', 'diagonal', 'other'], fishes = Object.fromEntries(ids.map(id => [id, { id }]));
  const history = { since: start - 10000, days: { [yesterday]: 4 } };
  const initial = { tick: start, fishes, travel: Object.fromEntries(ids.map(id => [id, history])) };
  const base = replicaRowBase(crypto.randomUUID(), initial, true);
  const first = { delta: true, world: { tick: start + 500, fishes,
    travel: Object.fromEntries([['other', 6.5], ['diagonal', Math.SQRT2], ['straight', 1]]
      .map(([id, distance]) => [id, { ...history, days: { ...history.days, [day]: distance } }])) } };
  const wire = encodeReplicaRowDelta(first, base, true, false, true);
  assert.deepEqual(wire.world.travel, [[2, -1, 6.5], 3, 0]);
  assert.throws(() => decodeReplicaRowDelta(wire, base, true, false, false));
  for (const number of [Number.MAX_SAFE_INTEGER, -1, 0.5]) {
    assert.throws(() => decodeReplicaRowDelta({ ...wire, world: { ...wire.world, travel: [number] } }, base, true, false, true));
  }
  const decoded = decodeReplicaRowDelta(wire, base, true, false, true);
  assert.deepEqual(decoded, first);
  assert.deepEqual(Object.keys(decoded.world.travel), ['other', 'diagonal', 'straight']);
  const again = replicaRowBase(crypto.randomUUID(), decoded.world, true, base);
  const second = structuredClone(first);
  second.world.tick += 500;
  for (const row of Object.values(second.world.travel)) row.days[day] += 1;
  const next = decodeReplicaRowDelta(encodeReplicaRowDelta(second, again, true, false, true), again, true, false, true);
  const untouched = mergeTravel(history, decoded.world.travel.straight);
  const local = mergeTravel(history, decoded.world.travel.straight);
  local.days[yesterday] = 12;
  const changed = mergeTravel(local, next.world.travel.straight);
  const following = mergeTravel(untouched, next.world.travel.straight);
  following.days[day] = 40;
  assert.deepEqual(changed.days, { [yesterday]: 12, [day]: 2 });
  assert.equal(untouched.days[day], 1);
  assert.deepEqual(next.world.travel.straight.days, { [yesterday]: 4, [day]: 2 });
  assert.deepEqual(structuredClone(changed), changed);
});

test('连续接收整群位置时不再遍历本地鱼表，分支进食和并发位置仍按完整合流选取', () => {
  const at = Date.now() - 10000, local = new World(at), reference = new World(at, local.id);
  const fish = crypto.randomUUID(), cells = [0, 1].map(x => ({ x, y: 0, ch: '鱼', color: '#88aacc' }));
  const op = { id: fish, actor: 'writer', kind: 'fish', t: at, x: 30, y: 20, cost: 2, cells };
  assert(local.apply(op).ok && reference.apply(op).ok);
  const initial = local.serialize(), packet = structuredClone(initial);
  packet.chars = {}; packet.ops = {}; packet.travel = {}; packet.breeding = {};
  let scans = 0;
  local.data.fishes = new Proxy(local.data.fishes, { ownKeys(table) { scans++; return Reflect.ownKeys(table); } });
  const apply = () => {
    reference.merge(packet);
    scans = 0;
    local.merge(packet, {}, 'replica', true);
    const count = scans;
    assert.equal(JSON.stringify(local.data), JSON.stringify(reference.data));
    return count;
  };
  apply();
  for (let i = 1; i <= 3; i++) {
    packet.tick += 500;
    packet.fishes[fish] = { ...packet.fishes[fish], posAt: packet.tick, x: 30 + i };
    assert.equal(apply(), 0);
  }
  packet.tick += 500;
  packet.fishes[fish] = { ...packet.fishes[fish], posAt: packet.tick, x: 35, hungerAt: at, lastFed: at - 1 };
  assert.equal(apply(), 0);
  assert.equal(local.data.fishes[fish].lastFed, at);
  assert.equal(local.data.fishes[fish].hungerAt, at + CONFIG.hunger);
  for (const world of [reference, local]) {
    worldEdited(world);
    Object.assign(world.data.fishes[fish], { x: 50, posAt: packet.tick + 1500 });
  }
  assert(apply() > 0);
  assert.equal(local.data.fishes[fish].x, 50);
  packet.tick += 500;
  assert.equal(apply(), 0);
  assert.equal(local.data.fishes[fish].x, 50);
});

test('漏发连续游动后按对方已确认的位置补发，下一步仍使用整群位置编号', async () => {
  let notify;
  const sender = new WorldBroadcast(callback => { notify = callback; });
  const world = new World(100, 'sea', { populate: false }), data = world.data;
  const sink = { live: () => [1], broadcast: (_, body) => body };
  const ids = ['z', 'a'];
  for (const id of ids) data.fishes[id] = { id, x: 1, y: 4, facing: 1, cx: 0, cy: 0, posAt: 100 };
  const day = '1970-01-01';
  data.travel.z = { since: 100, days: { [day]: 0 } };
  const initial = await sender.send(sink, data, 100);
  async function advance() {
    const tick = data.tick += CONFIG.step;
    const set = ids.map(id => {
      const fish = data.fishes[id] = { ...data.fishes[id], x: data.fishes[id].x + 1, posAt: tick };
      return [id, fish];
    });
    const motion = Float64Array.from(set.flatMap(([, f]) => [f.x, f.y, f.facing, f.cx, f.cy]));
    const distance = ++data.travel.z.days[day];
    notify(world, { values: { tick }, tables: { fishes: { set, remove: [] }, travel: { set: [['z', data.travel.z]], remove: [] } },
      workerChanges: { values: { tick }, tables: { fishes: { set: [0, 1], motion, remove: [] }, travel: { set: [['z', day, distance]], remove: [] } } } });
    return sender.send(sink, data, tick);
  }
  const base = replicaRowBase(crypto.randomUUID(), initial.world, true);
  const batches = [await advance(), await advance(), await advance()];
  const joined = batches.reduce(coalesceWorld);
  const sent = encodeReplicaRowDelta(joined, base, true, true, true, true);
  assert.equal(typeof sent.world.fishes.moves, 'string', '漏步补发应直接编码相对已确认鱼位的移动');
  assert(batches.every(body => !committedStepFields.get(body.world).poses.materialized), '补发无需展开逐鱼记录');
  assert(batches.every(body => !committedStepFields.get(body.world).trips.z.materialized), '补发应直接合并当日距离，无需复制整份历史行程');
  const received = decodeReplicaRowDelta(sent, base, true, true, true, true);
  assert.deepEqual(received.world.fishes, data.fishes);
  assert.deepEqual(received.world.travel, data.travel);
  const receipt = crypto.randomUUID();
  const next = await advance();
  const following = encodeReplicaRowDelta(next, replicaRowBase(receipt, joined.world, true, base), true, true, true, true);
  assert.equal(typeof following.world.fishes.moves, 'string');
  assert.deepEqual(decodeReplicaRowDelta(following, replicaRowBase(receipt, received.world, true, base), true, true, true, true).world.fishes, data.fishes);
});
