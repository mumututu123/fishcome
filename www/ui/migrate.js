const FORMAT = 'tide-checkpoint-pages-1';
const worldTables = new Set(['roots', 'participants', 'fishes', 'chars', 'scenes',
  'ops', 'breeding', 'contacts', 'travel', 'chats', 'chatSources', 'bubbles', 'rocks']);

function readCheckpoint(store, head, resolve, reject) {
  if (head?.format !== FORMAT) { resolve(head); return; }
  const checkpoint = head.checkpoint;
  const invalid = () => reject(new Error('本地存档的记录页不完整'));
  if (!checkpoint?.world || !head.lengths || typeof head.lengths !== 'object' || Array.isArray(head.lengths)) { invalid(); return; }
  const counts = {};
  for (const [field, length] of Object.entries(head.lengths)) {
    const table = checkpoint.world[field];
    if (!worldTables.has(field) || !table || typeof table !== 'object' || Array.isArray(table) ||
        !Number.isSafeInteger(length) || length < 0) { invalid(); return; }
    counts[field] = 0;
  }
  const request = store.openCursor(IDBKeyRange.bound(['checkpoint-page'], ['checkpoint-page', []]));
  request.onerror = () => reject(request.error);
  request.onsuccess = () => {
    const cursor = request.result;
    if (cursor) {
      const [, field, number] = cursor.key;
      const rows = cursor.value;
      if (!Object.hasOwn(counts, field) || number !== counts[field]++ || !Array.isArray(rows)) { invalid(); return; }
      for (const row of rows) {
        if (!Array.isArray(row) || row.length !== 2 || typeof row[0] !== 'string' ||
            Object.hasOwn(checkpoint.world[field], row[0])) { invalid(); return; }
        const [id, value] = row;
        Object.defineProperty(checkpoint.world[field], id, { value, enumerable: true, writable: true, configurable: true });
      }
      cursor.continue();
    } else if (Object.entries(counts).some(([field, count]) => count !== head.lengths[field])) reject(new Error('本地存档缺少记录页'));
    else resolve(checkpoint);
  };
}

const DB = 'tide-world-v1';
const META = ['identity', 'histories', 'known'];

function openDatabase(idb) {
  return new Promise((resolve, reject) => {
    const request = idb.open(DB);
    // A missing database is not a migration source. Abort the version-change
    // transaction rather than creating or changing any browser storage.
    request.onupgradeneeded = () => request.transaction.abort();
    request.onerror = () => reject(request.error);
    request.onsuccess = () => resolve(request.result);
  });
}

function read(request) {
  return new Promise((resolve, reject) => {
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

function readBranches(store) {
  return new Promise((resolve, reject) => {
    const branches = [];
    const request = store.openCursor(IDBKeyRange.bound(['checkpoint-old-version'], ['checkpoint-old-version', []]));
    request.onerror = () => reject(request.error);
    request.onsuccess = () => {
      const cursor = request.result;
      if (!cursor) { resolve(branches); return; }
      const [, id] = cursor.key;
      branches.push({ id, at: Number(id.split('-')[0]), bundle: cursor.value });
      cursor.continue();
    };
  });
}

function archiveReferences(checkpoint, histories, branches) {
  const refs = new Map();
  function owner(value) {
    for (const [id, manifest] of Object.entries(value?.archives?.chunks || {})) {
      if (id !== manifest.id || !Number.isSafeInteger(manifest.rawSize) || manifest.rawSize <= 0 ||
          (refs.has(id) && refs.get(id) !== manifest.rawSize)) throw new Error('Invalid archive manifest: ' + id);
      refs.set(id, manifest.rawSize);
    }
  }
  function bundle(checkpoint, histories) {
    owner(checkpoint?.world);
    for (const history of Object.values(histories || {})) owner(history);
  }
  bundle(checkpoint, histories);
  for (const branch of branches) bundle(branch.bundle.checkpoint, branch.bundle.histories);
  return refs;
}

async function readSource(db) {
  const tx = db.transaction('items', 'readonly');
  const completed = new Promise((resolve, reject) => {
    tx.oncomplete = resolve;
    tx.onabort = () => reject(tx.error || new Error('Migration read aborted'));
  });
  const store = tx.objectStore('items');
  try {
    const [head, oldCheckpoint, oldMeta, currentMeta, generation, legacyBranches] = await Promise.all([
      read(store.get('checkpoint-head')),
      read(store.get('checkpoint')),
      Promise.all(META.map(name => read(store.get(name)))),
      Promise.all(META.map(name => read(store.get(['checkpoint-meta', name])))),
      read(store.get('saveGeneration')),
      readBranches(store)
    ]);
    const [identity, histories = {}, known = []] = currentMeta.map((value, index) => value ?? oldMeta[index]);
    const checkpoint = await new Promise((resolve, reject) =>
      readCheckpoint(store, head ?? oldCheckpoint, resolve, reject));
    if (!checkpoint?.world || !identity?.actor) throw new Error('No complete IndexedDB save to migrate');
    const stamp = value => JSON.stringify([value.at, value.lastOnlineAt, value.world?.tick, Object.keys(value.world?.roots || {})]);
    if (head?.legacy && oldCheckpoint?.world &&
        (oldCheckpoint.pagedBase !== head.legacy.token || stamp(oldCheckpoint) !== head.legacy.stamp)) {
      legacyBranches.push({
        id: 'live', at: oldCheckpoint.at || 0,
        bundle: { format: 'tide-backup-1', checkpoint: oldCheckpoint,
          ...Object.fromEntries(META.map((name, index) => [name, oldMeta[index]])) }
      });
    }
    const chunks = await Promise.all([...archiveReferences(checkpoint, histories, legacyBranches)].map(async ([id, rawSize]) => {
      const encoded = await read(store.get('archive:' + id));
      if (typeof encoded !== 'string') throw new Error('Missing archive: ' + id);
      return { id, rawSize, encoded };
    }));
    await completed;
    return { identity, histories, known, checkpoint, saveGeneration: generation ?? 0, legacyBranches, chunks };
  } catch (error) {
    // Consume the transaction result before closing the database, even if a
    // page or archive was invalid. There are no writes to roll back.
    await completed.catch(() => {});
    throw error;
  }
}

export async function peekLegacyIndexedDBActor(idb = indexedDB) {
  let db;
  try { db = await openDatabase(idb); }
  catch { return null; }
  try {
    const tx = db.transaction('kv', 'readonly');
    const identity = await read(tx.objectStore('kv').get('identity'));
    const actor = identity?.actor;
    return typeof actor === 'string' && /^[0-9a-f]{64}$/.test(actor) ? actor : null;
  } catch {
    return null;
  } finally {
    db.close();
  }
}

export async function migrateIndexedDBToNative({
  baseUrl = '', token, profileId = 'default', onFreeze, fetchImpl = fetch, idb = indexedDB
} = {}) {
  const base = baseUrl.replace(/\/$/, '') + '/local/migrate/';
  const headers = { 'X-Fishcome-Token': token };
  async function request(path, body) {
    const response = await fetchImpl(base + path, body === undefined ? { headers } : {
      method: 'POST', headers: { ...headers, 'Content-Type': 'application/json' }, body: JSON.stringify(body)
    });
    const result = await response.json();
    if (!response.ok || !result.ok) throw new Error(result.error || 'Native migration failed');
    return result;
  }
  const status = await request('status?profile=' + encodeURIComponent(profileId));
  if (status.migrated) return { migrated: true, alreadyMigrated: true, status };

  await onFreeze?.();
  const db = await openDatabase(idb);
  let source;
  try { source = await readSource(db); }
  finally { db.close(); }
  const { chunks, ...save } = source;
  const seed = [save.identity.actor, save.saveGeneration, save.checkpoint.at || 0, save.checkpoint.world.tick || 0].join(':');
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(seed));
  const migrationId = Array.from(new Uint8Array(digest), n => n.toString(16).padStart(2, '0')).join('');
  for (const chunk of chunks) await request('chunk', { profileId, ...chunk });
  const commit = await request('commit', { profileId, migrationId, ...save });
  return { migrated: true, alreadyMigrated: !!commit.alreadyMigrated, commit };
}
