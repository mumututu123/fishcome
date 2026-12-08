import test from 'node:test';
import assert from 'node:assert/strict';
import { World, CONFIG, chooseClaim } from '../www/engine.js';
import { ARCHIVE_FIELDS, ArchiveStore, compactKnown, encodeArchive } from '../www/archive.js';
import { SeaViewStore } from '../www/ui/store.js';

const stores = new WeakMap();
function applyInputRows(world, rows) {
  const changes = {};
  for (const [field, id, value] of rows) {
    const table = world.data[field];
    const change = changes[field] ??= { set: [], remove: [] };
    change.set.push([id, value]);
    table[id] = value;
  }
  stores.get(world).applyChanges(world, changes);
}
const setParticipantName = (world, id, value) => applyInputRows(world, [['participants', id, value]]);

function fixture(t) {
  const world = new World(1000, 'sea', { populate: false });
  const cells = [{ id: 'c', kind: 'fish', entity: 'a', x: 0, y: 0, ch: 'o', color: '#ffffff' }];
  world.data.ops.a = { id: 'a', kind: 'fish', actor: 'me', nick: 'Old', t: 1000, cost: 1, cells };
  world.data.fishes.a = { id: 'a', actor: 'me', created: 1000, x: 1, y: 3, facing: 1 };
  world.data.chars.c = cells[0];
  return observeWorld(t, world);
}

function observeWorld(t, world) {
  const calls = { catalog: 0, membership: 0, groups: 0, chars: 0, scenes: 0, wallet: 0 };
  world.data.ops = new Proxy(world.data.ops, { ownKeys(target) { calls.catalog++; return Reflect.ownKeys(target); } });
  world.data.chars = new Proxy(world.data.chars, { ownKeys(target) { calls.chars++; return Reflect.ownKeys(target); } });
  world.data.scenes = new Proxy(world.data.scenes, { ownKeys(target) { calls.scenes++; return Reflect.ownKeys(target); } });
  for (const [method, key] of [['myFishes', 'membership'], ['fishGroups', 'groups'], ['wallet', 'wallet']]) {
    const original = world[method].bind(world);
    world[method] = (...args) => { calls[key]++; return original(...args); };
  }
  const store = new SeaViewStore(); store.bindWorld(world, 'me'); stores.set(world, store); t.after(() => store.dispose());
  const snapshot = () => ({ catalog: store.getCatalog(world), mine: store.getMyFishes(world, 'me'), groups: store.getFishGroups(world), counts: store.getCounts(world), wallet: store.getWallet(world, 'me') });
  return { world, store, calls, snapshot };
}

test('swimming replacements retain every cache and expose the latest fish pose without scanning', t => {
  const { world, store, calls, snapshot } = fixture(t), before = snapshot(), version = store.catalogVersion, reads = { ...calls };
  for (let i = 0; i < 240; i++) {
    applyInputRows(world, [['fishes', 'a', { ...world.data.fishes.a, x: i, facing: -1 }]]);
    const after = snapshot();
    for (const key of ['catalog', 'mine', 'groups', 'counts']) assert.equal(after[key], before[key]);
    assert.equal(after.wallet, before.wallet);
    assert.equal(after.mine[0].x, i);
    assert.equal(store.getFishCells(world, 'a'), before.groups.get('a'));
  }
  assert.equal(store.catalogVersion, version);
  assert.deepEqual(calls, reads);
});

test('birth, death, ledger, body, scenery and nickname edits invalidate only dependent views', t => {
  const { world, store, snapshot, calls } = fixture(t); let before = snapshot(), version = store.catalogVersion;
  applyInputRows(world, [['ops', 'earn', { id: 'earn', kind: 'earn', actor: 'me', cost: 0 }]]);
  let after = snapshot(); assert.equal(after.wallet, before.wallet + 1); assert(store.catalogVersion > version); assert.equal(after.groups, before.groups); assert.equal(after.counts, before.counts); assert.equal(after.mine, before.mine);
  before = after;
  applyInputRows(world, [['chars', 'c', { ...world.data.chars.c, ch: 'O' }]]);
  after = snapshot(); assert.equal(store.getFishCells(world, 'a')[0].ch, 'O'); assert.equal(after.catalog, before.catalog); assert.equal(after.mine, before.mine); assert.equal(after.wallet, before.wallet);
  before = after;
  applyInputRows(world, [['ops', 's', { id: 's', kind: 'scene', actor: 'me', cost: 0 }], ['scenes', 's', { id: 's' }]]);
  after = snapshot(); assert.equal(after.counts.scene, 2); assert.equal(after.groups, before.groups);
  before = after;
  setParticipantName(world, 'me', 'New'); after = snapshot(); assert.equal(after.catalog.get('a').nick, 'New'); assert.equal(after.mine, before.mine); assert.equal(after.groups, before.groups);
  before = after;
  applyInputRows(world, [['breeding', 'pending', { status: 'active', male: 'a', female: 'other' }]]);
  after = snapshot(); assert.equal(after.catalog, before.catalog); assert.equal(after.mine, before.mine); assert.equal(after.counts, before.counts);
  const scenesReads = calls.scenes;
  const baby = { id: 'born:b', actor: 'me', created: 1001, cells: [], parents: ['a'], facing: 1 };
  applyInputRows(world, [['breeding', 'b', { status: 'born', baby }], ['fishes', baby.id, baby]]);
  after = snapshot(); assert.equal(after.mine.length, 2); assert.equal(after.catalog.get(baby.id).alive, true); assert.equal(after.counts.fish, 2);
  delete world.data.fishes.a;
  store.applyChanges(world, { fishes: { set: [], remove: ['a'], addedCount: 0, removedCount: 1 } });
  after = snapshot(); assert.equal(after.mine.length, 1); assert.equal(after.catalog.get('a').alive, false); assert.equal(after.counts.fish, 1);
  assert.equal(calls.scenes, scenesReads, 'birth and death do not rescan scenery');
});

test('active pair pose changes retain caches, a completed birth invalidates dependent views', t => {
  const { world, store, snapshot } = fixture(t);
  applyInputRows(world, [['breeding', 'pair', { status: 'active', male: 'a', female: 'b' }]]);
  const before = snapshot();
  applyInputRows(world, [['fishes', 'a', { ...world.data.fishes.a, x: 11, y: 4 }]]);
  assert.equal(snapshot().mine, before.mine);
  assert.equal(snapshot().catalog, before.catalog);
  assert.equal(snapshot().mine[0].x, 11);
  const baby = { id: 'born:pair', actor: 'me', created: 2000, parents: ['a', 'b'], cells: [] };
  applyInputRows(world, [['breeding', 'pair', { status: 'born', baby }], ['fishes', baby.id, baby]]);
  assert.notEqual(snapshot().mine, before.mine);
  assert.notEqual(snapshot().catalog, before.catalog);
  assert.equal(snapshot().catalog.get(baby.id).alive, true);
  assert.equal(snapshot().counts.fish, 2);
});

test('born records invalidate dependent views when changed or removed even without a live baby', t => {
  const { world, store, snapshot, calls } = fixture(t);
  const baby = { id: 'born:b', actor: 'me', created: 1001, parents: ['a'], gender: 'female', cells: [] };
  applyInputRows(world, [['breeding', 'b', { status: 'born', baby }]]);
  store.resetWorld(world); // Rebuild the known born IDs from an existing world.
  let before = snapshot(), version = store.catalogVersion, membershipVersion = store.membershipVersion;
  assert.equal(store.getOwnedCount(world, 'me'), 2);
  assert.equal(before.catalog.get(baby.id).alive, false);
  const assertInvalidated = () => {
    const reads = calls.wallet, after = snapshot();
    assert.equal(store.catalogVersion, ++version);
    assert.equal(store.membershipVersion, ++membershipVersion);
    assert.notEqual(after.catalog, before.catalog);
    assert.notEqual(after.mine, before.mine);
    assert.equal(calls.wallet, reads + 1);
    before = after;
  };
  applyInputRows(world, [['breeding', 'b', { status: 'born', baby: { ...baby, gender: 'male' } }]]);
  assertInvalidated();
  assert.equal(before.catalog.get(baby.id).gender, 'male');
  delete world.data.breeding.b;
  store.applyChanges(world, { breeding: { set: [], remove: ['b'] } });
  assertInvalidated();
  assert.equal(before.catalog.has(baby.id), false);
  assert.equal(store.getOwnedCount(world, 'me'), 1);
  applyInputRows(world, [['breeding', 'b', { status: 'born', baby }]]);
  assertInvalidated();
  applyInputRows(world, [['breeding', 'b', { status: 'active' }]]);
  assertInvalidated();
  assert.equal(before.catalog.has(baby.id), false);
  applyInputRows(world, [['breeding', 'b', { status: 'cancelled' }]]);
  const reads = { ...calls };
  assert.equal(snapshot().catalog, before.catalog);
  assert.equal(store.catalogVersion, version);
  assert.equal(store.membershipVersion, membershipVersion);
  assert.deepEqual(calls, reads);
});

test('full reset, archive replacement and world binding never retain stale caches', t => {
  const { world, store, snapshot } = fixture(t), before = snapshot(), version = store.catalogVersion;
  world.data.ops = {}; world.data.archivedCatalog = { a: { id: 'a', actor: 'other', nick: 'Archived', created: 1000 } };
  store.resetWorld(world);
  assert.equal(snapshot().catalog.get('a').actor, 'other'); assert.equal(snapshot().mine.length, 0); assert(store.catalogVersion > version);
  store.resetWorld(world);
  assert.notEqual(snapshot().catalog, before.catalog);
  const next = new World(1000, 'other', { populate: false }); store.bindWorld(next, 'me');
  assert.equal(store.getCatalog(next).size, 0); assert.equal(store.getMyFishes(next, 'me').length, 0); assert.equal(store.getCounts(next).fish, 0);
  const last = store.catalogVersion; store.dispose(); assert.equal(store.catalogVersion, last);
});

test('character edits refresh only the affected bodies and rolling meal counts without a full character scan', t => {
  const { world, store, calls, snapshot } = fixture(t);
  const before = snapshot(), scanned = calls.chars, now = 2000;
  assert.equal(store.getFishStatus(world, 'a', now).meals24, 0);
  const other = { id: 'food', kind: 'food', x: 1, y: 1, ch: 'o', color: '#ffffff', path: [] };
  applyInputRows(world, [['chars', other.id, other]]);
  assert.equal(store.getFishCells(world, 'a'), before.groups.get('a'));
  const originalBody = store.getFishCells(world, 'a');
  applyInputRows(world, [['chars', other.id, { ...other, kind: 'fish', entity: 'a', path: [{ id: 'meal', reason: 'eat', target: 'a', t: now - 10 }] }]]);
  assert.notEqual(store.getFishCells(world, 'a'), originalBody);
  assert.equal(store.getFishCells(world, 'a').length, 2);
  assert.equal(store.getFishStatus(world, 'a', now).meals24, 1);
  assert.equal(store.getFishStatus(world, 'a', now + 86400000).meals24, 0);
  delete world.data.chars.food;
  store.applyChanges(world, { chars: { set: [], remove: ['food'] } });
  assert.equal(store.getFishCells(world, 'a').length, 1);
  assert.equal(store.getFishStatus(world, 'a', now).meals24, 0);
  assert.equal(calls.chars, scanned);
});

test('cold archive ingestion updates every archive-dependent view even without a hot-row patch', async t => {
  const { world, store, snapshot } = fixture(t), archives = new ArchiveStore();
  world.attachArchives(archives);
  const before = snapshot(), version = store.catalogVersion, membershipVersion = store.membershipVersion;
  assert.equal(store.getOwnedCount(world, 'me'), 1);
  const records = Object.fromEntries(ARCHIVE_FIELDS.map(field => [field, {}]));
  records.ops.cold = { ...world.data.ops.a, id: 'cold', cost: 2 };
  await archives.ingest(await encodeArchive(records, world.data.roots), chooseClaim);
  assert.equal(await compactKnown(world, archives), false);
  assert.equal(store.getWallet(world, 'me'), before.wallet - 2);
  const after = snapshot();
  assert.equal(after.catalog.get('cold').alive, false);
  assert.equal(store.getOwnedCount(world, 'me'), 2);
  assert.notEqual(after.mine, before.mine);
  assert.notEqual(after.counts, before.counts);
  assert.equal(after.groups, before.groups);
  assert.equal(store.catalogVersion, version + 1);
  assert.equal(store.membershipVersion, membershipVersion + 1);
  // The revision alone is not an identity: a different cold store can have the same revision.
  const replacement = new ArchiveStore();
  await replacement.ingest(await encodeArchive({ ...records, ops: {} }, world.data.roots), chooseClaim);
  world.attachArchives(replacement);
  assert.equal(store.getWallet(world, 'me'), before.wallet);
  assert.equal(store.getCatalog(world).has('cold'), false);
});

