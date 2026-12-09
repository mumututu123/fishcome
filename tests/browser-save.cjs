const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { withNativeLaunchers, ready, draw, chat, observePoses } = require('./native-browser.cjs');

withNativeLaunchers(async ({ launch, browser }) => {
  const node = await launch(), chromium = await browser();
  const page = await chromium.newPage({ viewport: { width: 1440, height: 900 } }), errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const poses = observePoses(page);
  await ready(page, node, '自动存档测试');
  const fish = await draw(page, 'fish', '鱼口', '存鱼');
  const scene = await draw(page, 'scene', '木木');
  await chat(page, page, '保存的聊天');
  const read = () => page.evaluate(({ fish, scene }) => {
    const d = tide.world.data;
    const cells = id => Object.values(d.chars).filter(c => c.entity === id).sort((a, b) => a.id.localeCompare(b.id));
    const { id, name, actor, nick, gender, created } = d.fishes[fish];
    return { actor: tide.identity.actor, roots: Object.keys(d.roots).sort(), balance: tide.balance(),
      fish: { id, name, actor, nick, gender, created, cells: cells(fish) },
      scene: { ...d.scenes[scene], cells: cells(scene) }, chats: Object.values(d.chats).sort((a, b) => a.id.localeCompare(b.id)) };
  }, { fish, scene });
  const before = await read();
  assert.equal(before.balance, 16);
  assert.ok(before.chats.some(c => c.body.text === '保存的聊天'));
  assert.equal(await page.evaluate(async () => (await indexedDB.databases()).some(db => db.name === 'tide-world-v1')), false);
  assert.equal(page.workers().length, 0);
  assert.ok(poses.length > 0);
  const profile = path.join(node.dataDir, 'profiles', 'default');
  assert(fs.statSync(path.join(profile, 'snapshot.bin')).size > 0);
  assert(fs.readdirSync(profile).some(name => /^wal-\d+\.log$/.test(name) && fs.statSync(path.join(profile, name)).size > 0));
  await page.goto('about:blank'); await node.stop(); await node.start();
  await ready(page, node);
  assert.deepEqual(await read(), before);
  const snapshot = await node.query('snapshot');
  assert.ok(snapshot.fishes[fish] && snapshot.scenes[scene]);
  assert.equal(await page.evaluate(async () => (await indexedDB.databases()).some(db => db.name === 'tide-world-v1')), false);
  assert.deepEqual(errors, []);
  console.log('Native restart recovered exact actor, roots, fish, scenery, chat and balance; no IndexedDB or workers.');
}).catch(error => { console.error(error); process.exitCode = 1; });
