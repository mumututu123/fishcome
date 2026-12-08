const assert = require('node:assert/strict');
const { createHash } = require('node:crypto');
const { gzipSync } = require('node:zlib');
const { withNativeLaunchers, ready, place, observePoses, pause } = require('./native-browser.cjs');

withNativeLaunchers(async ({ launch, browser }) => {
  const node = await launch();
  await node.command('nick', { nick: '记忆验收' });
  const scene = await place(node, { kind: 'scene', x: 380, y: 20, cost: 2,
    cells: [{ x: 0, y: 0, ch: '木', color: '#79b8ff' }, { x: 1, y: 0, ch: '木', color: '#79b8ff' }] });
  await node.command('op', { kind: 'sceneDelete', scene: scene.id, cost: 0 });
  await node.command('chat', { text: '归档聊天', nick: '记忆验收' });
  const backup = await node.query('backup'), world = backup.checkpoint.world;
  const [chatId, record] = Object.entries(world.chats).find(([, c]) => c.body.text === '归档聊天');
  // Archive a genuine signed, native record rather than editing the browser
  // simulation. The native import verifies and hydrates the immutable chunk.
  const records = { ops: { [scene.id]: world.ops[scene.id] }, chars: {}, breeding: {}, travel: {}, chats: { [chatId]: record }, chatSources: {}, fishes: {}, scenes: {} };
  const raw = Buffer.from(JSON.stringify({ version: 1, roots: world.roots, records }));
  const id = createHash('sha256').update(raw).digest('hex'), encoded = gzipSync(raw).toString('base64');
  world.archives = { version: 1, at: Date.now(), chunks: { [id]: { id, version: 1, rawSize: raw.length, counts: Object.fromEntries(Object.entries(records).map(([field, rows]) => [field, Object.keys(rows).length])), chatMin: record.body.t, chatMax: record.body.t } } };
  backup.archiveChunks = { [id]: encoded };
  delete world.chats[chatId];
  delete world.ops[scene.id];
  await node.command('backup/import', backup);
  assert.equal((await node.query('archive?id=' + id)).encoded, encoded);
  const chromium = await browser(), page = await chromium.newPage(), errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const poses = observePoses(page);
  await ready(page, node);
  await page.waitForFunction(() => window.tide);
  const before = poses.length, tick = (await node.query('snapshot')).tick;
  await page.locator('#myFish').click();
  const requested = page.waitForResponse(response => new URL(response.url()).pathname === '/local/world/archive' && new URL(response.url()).searchParams.get('id') === id && response.ok());
  await page.locator('#openArchives').click();
  await requested;
  await page.locator('#archiveDialog').waitFor();
  await page.locator('#archiveWorks .archiveWork').filter({ hasText: '一处造景' }).waitFor();
  await page.locator('#archiveLedger').filter({ hasText: '造景' }).waitFor();
  await pause(2500);
  assert((await node.query('snapshot')).tick >= tick + 1500);
  assert(poses.length >= before + 3, 'pose frames continue with archive viewer open');
  const during = poses.slice(Math.max(0, before - 1));
  assert(during.slice(1).every((at, i) => at - during[i] < 1250), 'no pose-stream interruption during archive viewing');
  assert.equal(page.workers().length, 0);
  await page.locator('#closeArchive').click();
  assert.equal((await node.query('archive?id=' + id)).encoded, encoded);
  assert.deepEqual(errors, []);
  console.log('Native archive: signed archive bytes round-trip, archive viewer and uninterrupted live poses, no workers.');
}).catch(error => { console.error(error); process.exitCode = 1; });
