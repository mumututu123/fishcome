const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const net = require('node:net');
const { spawn, execFileSync } = require('node:child_process');
const { once } = require('node:events');
const { chromium } = require(process.env.TIDE_TEST_MODULES ? path.join(process.env.TIDE_TEST_MODULES, 'playwright') : 'playwright');

const root = path.resolve(__dirname, '..');
const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
async function freePort() {
  const server = net.createServer();
  await new Promise((resolve, reject) => server.once('error', reject).listen(0, '127.0.0.1', resolve));
  const port = server.address().port;
  await new Promise(resolve => server.close(resolve));
  return port;
}

async function main() {
  const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'fishcome-migrate-'));
  let child, browser, exited;
  try {
    const exe = path.join(temp, process.platform === 'win32' ? 'fishcome.exe' : 'fishcome');
    const dataDir = path.join(temp, 'data');
    if (process.env.TIDE_TEST_LAUNCHER) {
      fs.copyFileSync(process.env.TIDE_TEST_LAUNCHER, exe);
    } else {
      const env = { ...process.env, CGO_ENABLED: '0' };
      delete env.GOOS; delete env.GOARCH;
      execFileSync('go', ['build', '-o', exe, './launcher'], { cwd: root, env, stdio: 'inherit' });
    }
    fs.cpSync(path.join(root, 'www'), path.join(temp, 'www'), { recursive: true });
    const port = await freePort();
    const base = 'http://127.0.0.1:' + port;
    child = spawn(exe, ['--headless', '--loopback', '--port', String(port), '--data-dir', dataDir], {
      cwd: temp, stdio: ['ignore', 'inherit', 'inherit'], windowsHide: true
    });
    exited = once(child, 'exit');
    let meta;
    for (let i = 0; i < 100 && !meta; i++) {
      if (child.exitCode !== null) throw new Error('Launcher exited before ready');
      try { const res = await fetch(base + '/local/meta'); if (res.ok) meta = await res.json(); } catch {}
      if (!meta) await wait(100);
    }
    assert.ok(meta?.token, 'launcher ready');
    browser = await chromium.launch({ headless: true });
    const page = await browser.newPage();
    // Task 24 owns startup activation; exercise migration in isolation, with
    // the actual launcher origin and native module but no game background writes.
    await page.route('**/app.js', route => route.fulfill({ contentType: 'text/javascript', body: '' }));
    await page.goto(base + '/');
    const fixture = await page.evaluate(async () => {
      const { encodeArchive, ARCHIVE_FIELDS } = await import('/archive.js');
      const pair = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify']);
      const pub = await crypto.subtle.exportKey('jwk', pair.publicKey);
      const secret = await crypto.subtle.exportKey('jwk', pair.privateKey);
      const utf8 = new TextEncoder();
      const actor = Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', utf8.encode(`${pub.crv}:${pub.x}:${pub.y}`))), byte => byte.toString(16).padStart(2, '0')).join('');
      const identity = { actor, pub, secret, nick: 'Migration Fish', remainder: 3.25, serial: 12 };
      const root = crypto.randomUUID();
      const envelope = async (kind, body) => {
        const message = { kind, id: crypto.randomUUID(), actor, from: actor.slice(0, 16) + '-node', key: pub, body };
        const signature = await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, pair.privateKey, utf8.encode(JSON.stringify(message)));
        message.signature = btoa(String.fromCharCode(...new Uint8Array(signature)));
        return message;
      };
      const opBody = { id: crypto.randomUUID(), actor, kind: 'fish', nick: identity.nick, name: 'Fish <>&', t: 1234, roots: [root], cost: 2 };
      const op = { ...opBody, proof: await envelope('op', opBody) };
      const chat = await envelope('chat', { text: 'Hello', nick: identity.nick, t: 1234, roots: [root] });
      const movedChat = await envelope('chat', { text: 'Old hello <>&', nick: identity.nick, t: 1234, roots: [crypto.randomUUID()] });
      const records = Object.fromEntries(ARCHIVE_FIELDS.map(field => [field, {}]));
      const bytes = new Uint8Array(65536); crypto.getRandomValues(bytes);
      records.chars.archived = { text: btoa(String.fromCharCode(...bytes)) };
      const a = await encodeArchive(records, {});
      records.chars.archived = { text: 'legacy only' };
      const b = await encodeArchive(records, {});
      const archives = chunk => ({ version: 1, at: 100, chunks: { [chunk.manifest.id]: chunk.manifest } });
      const checkpoint = { at: 1700000000000, lastOnlineAt: 1700000000000,
        world: { tick: 1234, balance: 18, fishes: { f1: { id: 'f1', name: 'Fish' } },
          chars: { c1: { text: 'A'.repeat(80 * 1024) } }, ops: { [op.id]: op },
          chats: { [chat.id]: chat }, chatSources: { [movedChat.id]: movedChat }, roots: { [root]: 1 }, archives: archives(a) } };
      const histories = { history: { at: 100, archives: archives(a), fishCount: 1 } };
      const known = ['YL1.test.invite'];
      const head = { format: 'tide-checkpoint-pages-1', revision: 'test',
        legacy: { token: 'old-token', stamp: 'different' }, lengths: { fishes: 1, chars: 1, ops: 1, chats: 1, chatSources: 1 },
        checkpoint: { ...checkpoint, world: { ...checkpoint.world, fishes: {}, chars: {}, ops: {}, chats: {}, chatSources: {} } } };
      const legacy = { format: 'tide-backup-1', identity, known, histories: {},
        checkpoint: { at: 1699999999999, world: { tick: 12, archives: archives(b), fishes: {} } } };
      const entries = [
        ['checkpoint-head', head],
        ...['fishes', 'chars', 'ops', 'chats', 'chatSources'].map(field => [['checkpoint-page', field, 0], Object.entries(checkpoint.world[field])]),
        ['checkpoint', legacy.checkpoint], ['identity', identity], ['histories', {}], ['known', []],
        ['checkpoint-meta', 'unused'], // unrelated entry must remain intact
        [['checkpoint-meta', 'identity'], identity], [['checkpoint-meta', 'histories'], histories], [['checkpoint-meta', 'known'], known],
        ['saveGeneration', 7], [['checkpoint-old-version', '1700000000000-old'], legacy],
        ['archive:' + a.manifest.id, a.encoded], ['archive:' + b.manifest.id, b.encoded]
      ];
      const db = await new Promise((resolve, reject) => {
        const req = indexedDB.open('tide-world-v1', 1);
        req.onupgradeneeded = () => req.result.createObjectStore('items');
        req.onsuccess = () => resolve(req.result); req.onerror = () => reject(req.error);
      });
      await new Promise((resolve, reject) => {
        const tx = db.transaction('items', 'readwrite');
        for (const [key, value] of entries) tx.objectStore('items').put(value, key);
        tx.oncomplete = resolve; tx.onabort = () => reject(tx.error);
      });
      db.close();
      return { identity, checkpoint, histories, known, legacy, archives: [a, b] };
    });
    const dump = () => page.evaluate(async () => {
      const db = await new Promise((resolve, reject) => {
        const req = indexedDB.open('tide-world-v1');
        req.onsuccess = () => resolve(req.result); req.onerror = () => reject(req.error);
      });
      try {
        return await new Promise((resolve, reject) => {
          const tx = db.transaction('items', 'readonly'), entries = [];
          const req = tx.objectStore('items').openCursor();
          req.onsuccess = () => { const c = req.result; if (c) { entries.push([c.key, c.value]); c.continue(); } };
          tx.oncomplete = () => resolve(entries); tx.onabort = () => reject(tx.error);
        });
      } finally { db.close(); }
    });
    const before = await dump();
    const migrate = mode => page.evaluate(async ({ token, mode }) => {
      const { migrateIndexedDBToNative } = await import('/ui/migrate.js');
      let frozen = false;
      try {
        const result = await migrateIndexedDBToNative({ token, onFreeze: () => { frozen = true; },
          ...(mode === 'already' ? { idb: { open() { throw new Error('Already migrated must not open IDB'); } } } : {}),
          fetchImpl: async (url, opts) => {
            if (url.endsWith('/commit') && mode === 'interrupt') throw new Error('Interrupted before commit');
            if (url.endsWith('/commit') && mode.startsWith('tamper-')) {
              const body = JSON.parse(opts.body);
              const world = body.checkpoint.world;
              const op = Object.values(world.ops)[0];
              if (mode === 'tamper-proof') op.proof.body.cost = 999;
              if (mode === 'tamper-op') op.cost = 999;
              if (mode === 'tamper-chat-source') Object.values(world.chatSources)[0].body.text = 'tampered';
              opts = { ...opts, body: JSON.stringify(body) };
            }
            return fetch(url, opts);
          } });
        return { result, frozen };
      } catch (error) { return { error: error.message, frozen }; }
    }, { token: meta.token, mode });
    const profile = path.join(dataDir, 'profiles', 'default');
    const interrupted = await migrate('interrupt');
    assert.match(interrupted.error, /Interrupted before commit/);
    assert.equal(interrupted.frozen, true);
    assert.equal(fs.existsSync(path.join(profile, 'migration.json')), false);
    const chunkStats = new Map();
    for (const { manifest, encoded } of fixture.archives) {
      const file = path.join(profile, 'archives', manifest.id + '.gz');
      assert.deepEqual(fs.readFileSync(file), Buffer.from(encoded, 'base64'));
      chunkStats.set(file, fs.statSync(file).mtimeMs);
    }
    assert.deepEqual(await dump(), before);
    await page.reload();
    for (const [mode, pattern] of [
      ['tamper-proof', /invalid operation proof/],
      ['tamper-op', /operation proof body mismatch/],
      ['tamper-chat-source', /invalid signed chat envelope/]
    ]) {
      const tampered = await migrate(mode);
      assert.match(tampered.error, pattern);
      assert.equal(fs.existsSync(path.join(profile, 'identity.json')), false);
      assert.equal(fs.existsSync(path.join(profile, 'migration.json')), false);
    }
    const first = await migrate('normal');
    assert.equal(first.result?.migrated, true, JSON.stringify(first));
    assert.equal(first.result.alreadyMigrated, false);
    assert.equal(first.result.commit.fishCount, 1);
    assert.equal(first.result.commit.saveGeneration, 7);
    assert.equal(first.result.commit.commitSeq, 1);
    const state = JSON.parse(fs.readFileSync(path.join(profile, 'identity.json'), 'utf8'));
    assert.deepEqual(state.identity, fixture.identity);
    assert.deepEqual(state.checkpoint, fixture.checkpoint);
    assert.deepEqual(state.histories, fixture.histories);
    assert.deepEqual(state.known, fixture.known);
    const branches = JSON.parse(fs.readFileSync(path.join(profile, 'legacy-branches.json'), 'utf8'));
    assert.equal(branches.length, 2);
    assert.deepEqual(branches.find(x => x.id === '1700000000000-old').bundle, fixture.legacy);
    assert.deepEqual(branches.find(x => x.id === 'live').bundle.checkpoint, fixture.legacy.checkpoint);
    for (const { manifest, encoded } of fixture.archives) {
      assert.deepEqual(fs.readFileSync(path.join(profile, 'archives', manifest.id + '.gz')), Buffer.from(encoded, 'base64'));
    }
    for (const [file, mtime] of chunkStats) assert.equal(fs.statSync(file).mtimeMs, mtime);
    const snapshot = fs.readFileSync(path.join(profile, 'snapshot.bin'));
    assert.equal(snapshot.readBigUInt64BE(8), 1n);
    const committed = JSON.parse(snapshot.subarray(24));
    assert.deepEqual(committed.checkpoint, fixture.checkpoint);
    assert.deepEqual(committed.migration, {
      migrationId: first.result.commit.migrationId, actor: fixture.identity.actor, saveGeneration: 7,
      fishCount: 1, migratedAt: first.result.commit.migratedAt, legacyBranches: 2
    });
    const marker = fs.readFileSync(path.join(profile, 'migration.json'));
    const files = fs.readdirSync(profile).sort();
    await page.reload();
    const again = await migrate('already');
    assert.equal(again.result?.alreadyMigrated, true, JSON.stringify(again));
    assert.equal(again.frozen, false);
    assert.equal(again.result.status.commitSeq, 1);
    assert.deepEqual(fs.readdirSync(profile).sort(), files);
    assert.deepEqual(fs.readFileSync(path.join(profile, 'snapshot.bin')), snapshot);
    assert.deepEqual(fs.readFileSync(path.join(profile, 'migration.json')), marker);
    assert.deepEqual(await dump(), before);
    console.log('Native migration: interrupted upload resumed, tampered operation proof/body and chat source rejected, exact state and gzip bytes preserved, retry idempotent, original IndexedDB intact.');
  } finally {
    if (browser) await browser.close();
    if (child && child.exitCode === null) { child.kill(); await exited; }
    fs.rmSync(temp, { recursive: true });
  }
}
main().catch(error => { console.error(error); process.exitCode = 1; });
