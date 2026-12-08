import test from 'node:test';
import assert from 'node:assert/strict';
import { decodePoseFrame, NativeWorldAdapter, BinaryFeed } from '../www/render/binary-feed.js';

function pose(rows, revision = 7, tick = 1760000000123) {
  const buffer = new ArrayBuffer(25 + rows.length * 16), view = new DataView(buffer);
  view.setUint32(0, 0x46435031);
  view.setBigUint64(5, BigInt(tick), true);
  view.setBigUint64(13, BigInt(revision), true);
  view.setUint32(21, rows.length, true);
  rows.forEach(([index, x, y, facing, trail, flags], i) => {
    const off = 25 + i * 16;
    view.setUint32(off, index, true); view.setFloat32(off + 4, x, true);
    view.setFloat32(off + 8, y, true); view.setInt8(off + 12, facing);
    view.setUint8(off + 13, trail); view.setUint16(off + 14, flags, true);
  });
  return buffer;
}
const fixture = () => ({
  roots: { z: 1, a: 2 }, terrainSeed: 'z', terrainCreatedAt: 1,
  tick: 100, topologyRev: 7, fishOrder: ['a', 'b'], terrainDepths: Array(1000).fill(85),
  monument: { x: 610, y: 80, rows: ['x'] }, actor: 'alice', nick: 'Alice', wallet: 13,
  fishes: [{ id: 'a', actor: 'alice', created: 10, x: 999, y: 3, facing: 1, parents: null },
    { id: 'b', actor: 'bob', created: 20, x: 4, y: 3, facing: -1 }],
  cells: [{ id: 'c2', kind: 'fish', entity: 'a', x: 1, y: 0 }, { id: 'c1', kind: 'fish', entity: 'a', x: 0, y: 0 },
    { id: 'sc', kind: 'scene', entity: 's', x: 0, y: 0 }, { id: 'bc', kind: 'fish', entity: 'b', x: 0, y: 0 }],
  scenes: { s: { x: 9, y: 8 } }, ops: {}, breeding: {}, travel: { a: { since: 10, days: {} } },
  counts: { fish: 2, scene: 1, food: 0, characters: 4 },
  origins: { a: { actor: 'alice', name: 'A', created: 10 } },
  life: { stories: {} }, legends: {}, bubbleSources: { bubble: { id: 'bubble' } },
  archives: { version: 1, at: 0, chunks: {} }, archivedCatalog: { old: { id: 'old', actor: 'alice' } },
  rocks: [{ id: 'r', x: 12, y: 8 }], peers: { nodeId: 'n', leaderId: 'n', peers: [], known: ['invite'] },
  histories: { history: {} }, onlineSeconds: 12, lastOnlineAt: 100,
});

test('FCP1 decodes float coordinates, seam crossing, signed facing, trails and illness in place', () => {
  const a = { x: 999, y: 0, facing: 1 }, b = { x: 4, y: 4, facing: -1 };
  const fishes = { a, b }, swims = new Map([['old', 2]]), sick = new Set(['old']);
  assert.deepEqual(decodePoseFrame(pose([[1, 5.5, 8.25, 1, 4, 2], [0, 0, 3.5, -1, 6, 3]]), ['a', 'b'], fishes, swims, sick),
    { tick: 1760000000123, topologyRev: 7 });
  assert.equal(fishes.a, a); assert.equal(fishes.b, b);
  assert.deepEqual(a, { x: 0, y: 3.5, facing: -1 });
  assert.deepEqual(b, { x: 5.5, y: 8.25, facing: 1 });
  assert.deepEqual(swims, new Map([['a', 6]])); assert.deepEqual(sick, new Set(['a']));
});

test('corrupt FCP1 frames are rejected atomically, including invalid final index', () => {
  const original = { a: { x: 100, y: 2, facing: 1 }, b: { x: 2, y: 3, facing: 1 } };
  const valid = () => pose([[0, 1, 5, -1, 3, 1], [1, 2, 5, -1, 4, 0]]);
  const badMagic = valid(); new DataView(badMagic).setUint8(0, 0);
  const badVersion = valid(); new DataView(badVersion).setUint8(4, 1);
  const badCount = valid(); new DataView(badCount).setUint32(21, 3, true);
  const badPosition = valid(); new DataView(badPosition).setFloat32(45, NaN, true);
  for (const buffer of [new ArrayBuffer(0), valid().slice(0, 56), badMagic, badVersion, badCount, badPosition,
    pose([[0, 1, 5, -1, 3, 1], [2, 2, 5, -1, 4, 0]]), pose([[0, 1, 5, -1, 3, 1], [0, 2, 5, -1, 4, 0]])]) {
    const fishes = structuredClone(original), swims = new Map([['a', 7]]), sick = new Set(['b']);
    assert.equal(decodePoseFrame(buffer, ['a', 'b'], fishes, swims, sick), null);
    assert.deepEqual(fishes, original);
    assert.deepEqual(swims, new Map([['a', 7]])); assert.deepEqual(sick, new Set(['b']));
  }
});

test('native world contract preserves ordered cells, authoritative counts/wallet and synchronous placement', () => {
  const world = new NativeWorldAdapter(fixture());
  assert.equal(world.id, 'a'); assert.deepEqual(world.roots, ['z', 'a']);
  assert.equal(world.data.protocol, 1); assert.equal(world.floorAt(-1), 85);
  assert.equal(world.data.terrain.depths, world.data.terrainDepths);
  assert.deepEqual(Object.keys(world.data.chars), ['c2', 'c1', 'sc', 'bc']);
  assert.deepEqual(world.counts(), fixture().counts); assert.equal(world.wallet('alice'), 13);
  assert.deepEqual(world.myFishes('alice').map(f => f.id), ['a']);
  assert.equal(world.fishOrigin('a').name, 'A'); assert.equal(world.fishOrigin('old').id, 'old');
  assert.equal(world.breedingState('a'), undefined);
  assert.deepEqual(world.swimVelocities('a'), { x: 2, y: 1 });
  assert.equal(world.canOccupy({ x: 9, y: 8, facing: 1 }, [{ x: 0, y: 0 }]), false);
  assert.equal(world.canOccupy({ x: 12, y: 8, facing: 1 }, [{ x: 0, y: 0 }]), false);
  assert.equal(world.canOccupy({ x: 0, y: 3, facing: 1 }, [{ x: 0, y: 0 }]), false);
  assert.equal(world.canOccupy({ x: 0, y: 85, facing: 1 }, [{ x: 0, y: 0 }]), false);
  assert.equal(world.canOccupy({ x: 20, y: 20, facing: 1 }, [{ x: 0, y: 0 }]), true);
  assert.equal(world.data.bubbles.bubble.id, 'bubble');
  const snapshot = world.serialize(); snapshot.fishes.a.x = 8; assert.equal(world.data.fishes.a.x, 999);
});

test('native fish origins include birth certificates, original operations and archived catalog', () => {
  const state = fixture();
  state.ops.b = { id: 'b', kind: 'fish', actor: 'bob', nick: 'Bob', t: 20, cells: [{}] };
  state.breeding.birth = { status: 'born', baby: { id: 'born:birth', actor: 'alice', created: 30, cells: [{}], parents: ['a', 'b'] } };
  const world = new NativeWorldAdapter(state);
  assert.equal(world.fishOrigin('b').actor, 'bob');
  assert.equal(world.fishOrigin('b').created, 20);
  assert.deepEqual(world.fishOrigin('born:birth').parents, ['a', 'b']);
});

class FakeSocket extends EventTarget {
  static instances = [];
  constructor(url) { super(); this.url = url; this.readyState = 0; this.sent = []; FakeSocket.instances.push(this); }
  open() { this.readyState = 1; this.dispatchEvent(new Event('open')); }
  send(raw) { this.sent.push(JSON.parse(raw)); }
  message(data) { this.dispatchEvent(new MessageEvent('message', { data: typeof data === 'string' || data instanceof ArrayBuffer || data instanceof Blob ? data : JSON.stringify(data) })); }
  close() { this.readyState = 3; this.dispatchEvent(new Event('close')); }
}
const turn = () => new Promise(resolve => setImmediate(resolve));
test('WS hello, state, revision gating including Blob, command/reply and bounded reconnect', async t => {
  FakeSocket.instances.length = 0;
  const states = [], poses = [];
  const feed = new BinaryFeed({ token: 'secret', url: 'ws://localhost/ws', WebSocket: FakeSocket, onState: w => states.push(w), onPose: p => poses.push(p) });
  t.after(() => feed.close());
  const ready = feed.start(), socket = FakeSocket.instances[0];
  assert.equal(socket.url, 'ws://localhost/ws'); assert.equal(socket.binaryType, 'arraybuffer');
  socket.open(); socket.message({ kind: 'hello', actor: 'alice', nick: 'Alice', nodeId: 'n', leaderId: 'n', topologyRev: 7 });
  assert.deepEqual(socket.sent[0], { kind: 'subscribe' });
  socket.message({ kind: 'state', state: fixture() });
  await ready;
  assert.equal(states.length, 1); assert.equal(states[0], feed.world); assert.equal(feed.identity.actor, 'alice');
  assert.equal(feed.peers.known[0], 'invite'); assert.equal(feed.onlineSeconds, 12);
  const fish = feed.world.data.fishes.a;
  socket.message(pose([[0, 2, 5, -1, 4, 0]], 6)); await turn();
  assert.equal(fish.x, 999); assert.equal(poses.length, 0);
  socket.message(new Blob([pose([[0, 3, 5, -1, 2, 1]], 7)])); await turn();
  assert.equal(fish.x, 3); assert.equal(poses.length, 1);
  assert.equal(poses[0].swims.get('a'), 2); assert(poses[0].sickFishIds.has('a'));
  assert.equal(feed.world.data.tick, 1760000000123);
  const pending = feed.sendCommand('nick', { nick: 'New' });
  const command = socket.sent.at(-1);
  assert.equal(command.command, 'nick'); assert.deepEqual(command.body, { nick: 'New' });
  socket.message({ kind: 'reply', id: command.id, ok: true, result: 'ok' }); assert.equal(await pending, 'ok');
  const bad = feed.sendCommand('op', {}); socket.message({ kind: 'reply', id: socket.sent.at(-1).id, ok: false, error: 'bad op' });
  await assert.rejects(bad, /bad op/);
  const interrupted = feed.sendCommand('op', {});
  socket.close();
  await assert.rejects(interrupted, /connection closed/);
  await new Promise(resolve => setTimeout(resolve, 400));
  assert.equal(FakeSocket.instances.length, 2);
  const next = FakeSocket.instances[1]; next.open(); next.message({ kind: 'hello', actor: 'alice', topologyRev: 8 });
  next.message(pose([[0, 5, 5, 1, 4, 0]], 8));
  assert.equal(fish.x, 3, 'must not decode a new session pose against the old topology');
  next.message({ kind: 'state', state: { ...fixture(), topologyRev: 8 } }); await turn();
  assert.equal(states[1], states[0]); assert.equal(feed.topologyRev, 8);
  feed.close(); await new Promise(resolve => setTimeout(resolve, 400));
  assert.equal(FakeSocket.instances.length, 2);
});

test('HTTP helpers carry token and extract native response payloads', async t => {
  const requests = [];
  const fetch = async (path, init) => {
    requests.push({ path, init });
    return new Response(path.endsWith('/backup') ? '{"backup":1}' : JSON.stringify(path.includes('/archive?') ? { ok: true, encoded: 'gzip' } : { ok: true, result: { valid: true } }), { status: 200 });
  };
  const feed = new BinaryFeed({ token: 'secret', fetch, url: 'ws://localhost/ws', WebSocket: FakeSocket }); t.after(() => feed.close());
  assert.deepEqual(await feed.sendCommand('op', { kind: 'food' }), { valid: true });
  assert.deepEqual(await feed.preview({ kind: 'fish' }), { valid: true });
  assert.equal(await feed.getArchive('a/b'), 'gzip');
  assert.equal(await feed.exportBackup(), '{"backup":1}');
  await feed.importBackup('{"backup":1}'); await feed.local('update/status', {}); await feed.getPeers(); await feed.getDiagnostics(); await feed.repairDiagnostics();
  assert.deepEqual(requests.map(r => r.path), ['/local/world/op', '/local/world/preview', '/local/world/archive?id=a%2Fb', '/local/world/backup', '/local/world/backup/import', '/local/update/status', '/local/world/peers', '/local/world/diagnostics', '/local/world/diagnostics/repair']);
  for (const { init } of requests) assert.equal(init.headers['X-Fishcome-Token'], 'secret');
  assert.equal(requests[4].init.body, '{"backup":1}');
});

test('browser HTTP helpers call native fetch with the global receiver', async () => {
  const previous = globalThis.fetch;
  globalThis.fetch = function () {
    assert.equal(this, globalThis, 'Window fetch must not be invoked as a BinaryFeed method');
    return new Response('{"peers":[]}');
  };
  try {
    const feed = new BinaryFeed({ token: 'secret', url: 'ws://localhost/ws', WebSocket: FakeSocket });
    assert.deepEqual(await feed.getPeers(), { peers: [] });
    feed.close();
  } finally { globalThis.fetch = previous; }
});

test('5006 fish FCP1 decode benchmark stays under 2 ms', () => {
  const order = Array.from({ length: 5006 }, (_, i) => 'fish-' + i);
  const fishes = Object.fromEntries(order.map(id => [id, { x: 0, y: 0, facing: 1 }]));
  const buffer = pose(order.map((_, i) => [i, i % 1000, i % 80, -1, i % 9, i % 2]));
  const swims = new Map(), sick = new Set();
  for (let i = 0; i < 25; i++) decodePoseFrame(buffer, order, fishes, swims, sick);
  const samples = Array.from({ length: 31 }, () => {
    const start = performance.now(); assert(decodePoseFrame(buffer, order, fishes, swims, sick)); return performance.now() - start;
  }).sort((a, b) => a - b);
  const median = samples[15];
  assert(median < 2, '5006 fish median: ' + median.toFixed(3) + ' ms');
  console.log('5006 fish decode median: ' + median.toFixed(3) + ' ms');
});

test('applyPose updates daily travel distance and hydrate retains BrowserWorldJSON fields', () => {
  const tick0 = Date.UTC(2026, 11, 9, 4, 0, 0);
  const world = new NativeWorldAdapter({
    tick: tick0,
    roots: { r1: tick0 },
    terrainDepths: new Array(1000).fill(50),
    fishes: [{ id: 'f1', x: 10, y: 10, facing: 1, created: tick0 }],
    cells: [],
    fishOrder: ['f1'],
    contacts: { 'a:b': { since: tick0 } },
    contactAt: tick0,
    seaweedHour: 12,
    bubbleMinute: 34,
    travel: { f1: { since: tick0, days: { '2026-12-09': 3 } } },
  });
  assert.deepEqual(world.data.contacts, { 'a:b': { since: tick0 } });
  assert.equal(world.data.contactAt, tick0);
  assert.equal(world.data.seaweedHour, 12);
  assert.equal(world.data.bubbleMinute, 34);
  assert.deepEqual(world.data.notices, []);
  const frame1 = pose([[0, 11, 10, 1, 5, 0]], 0, tick0 + 500);
  assert.ok(world.applyPose(frame1));
  assert.equal(world.data.travel.f1.days['2026-12-09'], 4);
  // Same-tick replay must not double-count travel distance.
  assert.ok(world.applyPose(frame1));
  assert.equal(world.data.travel.f1.days['2026-12-09'], 4);
  const frame2 = pose([[0, 12, 11, 1, 8, 0]], 0, tick0 + 1000);
  assert.ok(world.applyPose(frame2));
  assert(Math.abs(world.data.travel.f1.days['2026-12-09'] - (4 + Math.SQRT2)) < 1e-9);
});

test('non-default profileId scopes WS/HTTP routes and reconnect refreshes stale token on restart', async t => {
  FakeSocket.instances.length = 0;
  let activeToken = 'token-v1';
  let refreshCount = 0;
  let reconnectEvents = 0;
  const seen = [];
  const fetch = async (path, init) => {
    seen.push({ path, token: init.headers['X-Fishcome-Token'], body: init.body });
    if (init.headers['X-Fishcome-Token'] !== activeToken) {
      return new Response(JSON.stringify({ ok: false, error: 'local world authorization required' }), { status: 403 });
    }
    return new Response(JSON.stringify({ ok: true, result: { valid: true } }), { status: 200 });
  };
  const feed = new BinaryFeed({
    token: activeToken,
    profileId: 'p-second',
    url: 'ws://localhost/ws?profile=p-second',
    WebSocket: FakeSocket,
    fetch,
    refreshMeta: async () => { refreshCount++; return { token: activeToken }; },
    onReconnect: () => { reconnectEvents++; }
  });
  t.after(() => feed.close());
  const started = feed.start();
  const s1 = FakeSocket.instances[0];
  s1.open();
  s1.message({ kind: 'hello', actor: 'alice', topologyRev: 1 });
  s1.message({ kind: 'state', state: { ...fixture(), topologyRev: 1 } });
  await started;
  assert.equal(reconnectEvents, 0);

  // Simulate daemon restart issuing a brand-new HTTP token while the tab stays open.
  activeToken = 'token-v2';
  // Even before WS reconnect completes, a 403 HTTP request refreshes the token once and succeeds.
  assert.deepEqual(await feed.preview({ kind: 'fish' }), { valid: true });
  assert.equal(seen[0].path, '/local/world/preview?profile=p-second');
  assert.equal(seen[0].token, 'token-v1');
  assert.equal(seen[1].path, '/local/world/preview?profile=p-second');
  assert.equal(seen[1].token, 'token-v2');
  assert.equal(refreshCount, 1);

  // Now simulate WS drop + daemon restart with token-v3.
  activeToken = 'token-v3';
  s1.close();
  await new Promise(resolve => setTimeout(resolve, 400));
  assert.equal(FakeSocket.instances.length, 2);
  const s2 = FakeSocket.instances[1];
  s2.open();
  s2.message({ kind: 'hello', actor: 'alice', topologyRev: 2 });
  s2.message({ kind: 'state', state: { ...fixture(), topologyRev: 2 } });
  await new Promise(resolve => setTimeout(resolve, 30));
  assert.equal(feed.token, 'token-v3');
  assert.equal(reconnectEvents, 1);
  assert.deepEqual(await feed.getDiagnostics(), { ok: true, result: { valid: true } });
  assert.equal(seen.at(-1).path, '/local/world/diagnostics?profile=p-second');
  assert.equal(seen.at(-1).token, 'token-v3');
});
