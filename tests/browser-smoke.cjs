const assert = require('node:assert/strict');
const fs = require('node:fs');
const { withNativeLaunchers, ready, connect, chat, draw, observePoses, pause, firefox } = require('./native-browser.cjs');
const { zipEntry } = require('./zip-entry.cjs');

async function until(check, message, timeout = 35000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) { if (await check()) return; await pause(200); }
  assert.fail(message);
}
const state = page => page.evaluate(() => ({ actor: tide.identity.actor, roots: Object.keys(tide.world.data.roots).sort(), balance: tide.balance(),
  fish: Object.keys(tide.world.data.fishes).sort(), scenes: Object.keys(tide.world.data.scenes).sort() }));
async function feed(page, { underwater = false } = {}) {
  await page.locator('#surface').click();
  const before = await page.evaluate(() => tide.balance());
  await page.locator('#feed').click(); await page.locator('#foodGlyphInput').fill('粮'); await page.locator('#foodColorInput').fill('#ff9933');
  await page.locator('#placeFood').click();
  const point = await page.evaluate(() => {
    const { camera, scale } = tide.view, size = 18 * scale;
    return { x: innerWidth / 2 + 8.5 * size, y: innerHeight / 2 + (.5 - camera.y) * size };
  });
  if (underwater) {
    await page.mouse.click(point.x, point.y + 100); await pause(700);
    assert.equal(await page.evaluate(() => tide.balance()), before, 'underwater feed must not charge');
  }
  await page.mouse.click(point.x, point.y); await page.keyboard.press('Escape');
  await page.waitForFunction(before => tide.balance() === before - 1, before);
}
const requireFirefox = process.env.TIDE_REQUIRE_FIREFOX === '1';
const skipFirefox = Boolean(process.env.TIDE_SKIP_FIREFOX);
const firefoxInstalled = !skipFirefox && fs.existsSync(firefox.executablePath());
if (requireFirefox) {
  assert(process.env.TIDE_SKIP_FIREFOX === undefined, 'TIDE_REQUIRE_FIREFOX=1 conflicts with TIDE_SKIP_FIREFOX');
  assert(firefoxInstalled, 'TIDE_REQUIRE_FIREFOX=1 requires an installed Firefox executable');
}
withNativeLaunchers(async ({ launch, browser }) => {
  const aNode = await launch(), bNode = await launch(), cNode = await launch();
  const first = await browser(), second = await browser(), errors = [];
  async function open(node, nick, instance = first) {
    const p = await instance.newPage({ viewport: { width: 1440, height: 900 } });
    p.on('pageerror', e => errors.push(e.message));
    p.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    p.on('worker', worker => errors.push('Unexpected worker: ' + worker.url()));
    p.on('request', request => {
      if (/^\/(storage|network|simulation-worker)\.js$/.test(new URL(request.url()).pathname)) errors.push('Legacy module requested: ' + request.url());
    });
    observePoses(p);
    await ready(p, node, nick); return { p, node };
  }
  const a = await open(aNode, '浏览器甲'), b = await open(bNode, '浏览器乙', second);
  const fishA = await draw(a.p, 'fish', '鱼口>', '甲鱼'), fishB = await draw(b.p, 'fish', 'o=', '乙鱼');
  assert.equal((await state(a.p)).balance, 17); assert.equal((await state(b.p)).balance, 18);
  // Use an identical, legal position in both independent worlds so the merge
  // has to resolve a real collision rather than merely combine disjoint scenery.
  const scene = { kind: 'scene', x: 385, y: 20, cells: Array.from('木木', (ch, x) => ({ x, y: 0, ch, color: '#79b8ff' })), cost: 2 };
  while (!(await aNode.command('preview', scene)).valid || !(await bNode.command('preview', scene)).valid) {
    assert(++scene.x < 400, 'no shared free scenery position');
  }
  const sa = await draw(a.p, 'scene', '木木', undefined, { x: scene.x, y: scene.y });
  const sb = await draw(b.p, 'scene', '木木', undefined, { x: scene.x, y: scene.y });
  const sceneCells = (page, id) => page.evaluate(id => {
    const d = tide.world.data, s = d.scenes[id];
    return Object.values(d.chars).filter(c => c.entity === id).map(c => [s.x + c.x, s.y + c.y]).sort();
  }, id);
  assert.deepEqual(await sceneCells(a.p, sa), await sceneCells(b.p, sb), 'independent scenery must actually collide');
  assert.equal((await state(a.p)).balance, 15); assert.equal((await state(b.p)).balance, 16);
  await connect(b.p, aNode);
  let entries = [a, b];
  async function merged(roots, ids) {
    await Promise.all(entries.map(e => e.p.waitForFunction(({ roots, ids }) => Object.keys(tide.world.data.roots).length === roots && ids.every(id => tide.world.data.fishes[id]), { roots, ids })));
  }
  await merged(2, [fishA, fishB]);
  await b.p.waitForFunction(() => tide.network.peers.length >= 1, null, { timeout: 5000 });
  const message = '你好，中文鱼元世界 <script>不会执行</script>';
  await chat(b.p, a.p, message);
  const line = a.p.locator('#chatMessages .message').filter({ hasText: message });
  assert.equal(await line.locator('.name').textContent(), '浏览器乙');
  assert.equal(await line.locator('script').count(), 0);
  for (const { p } of entries) await p.waitForFunction(([sa, sb]) => {
    const d = tide.world.data, cells = Object.values(d.chars).filter(c => c.kind === 'scene' && [sa, sb].includes(c.entity));
    return cells.length === 4 && new Set(cells.map(c => `${d.scenes[c.entity].x + c.x},${d.scenes[c.entity].y + c.y}`)).size === 4;
  }, [sa, sb]);
  await feed(a.p, { underwater: true });
  await b.p.waitForFunction(() => Object.values(tide.world.data.chars).some(c => c.kind === 'food' && c.ch === '粮' && c.color === '#ff9933' && c.y <= 2));
  const c = await open(cNode, '第三个同事'), fishC = await draw(c.p, 'fish', '水。', '丙鱼');
  let pair;
  await until(async () => {
    pair = await Promise.all([aNode.query('peers'), bNode.query('peers')]);
    return pair[0].leaderId && pair[0].leaderId === pair[1].leaderId && pair.some(p => p.leaderId === p.nodeId);
  }, 'two TCP nodes did not elect a common leader');
  const nonLeader = pair[0].nodeId === pair[0].leaderId ? bNode : aNode;
  await connect(c.p, nonLeader);
  entries.push(c); const ids = [fishA, fishB, fishC]; await merged(3, ids);
  let peers;
  await until(async () => {
    peers = await Promise.all(entries.map(e => e.node.query('peers')));
    return peers.every(p => p.leaderId && p.leaderId === peers[0].leaderId) && peers.some(p => p.nodeId === p.leaderId);
  }, 'three TCP nodes did not elect a common leader');
  const leader = peers[0].leaderId, departed = entries[peers.findIndex(p => p.nodeId === leader)];
  const original = await state(departed.p);
  await departed.p.goto('about:blank'); await departed.node.stop();
  entries = entries.filter(e => e !== departed);
  await until(async () => {
    const next = await Promise.all(entries.map(e => e.node.query('peers')));
    return next.every(p => p.leaderId && p.leaderId !== leader && p.leaderId === next[0].leaderId);
  }, 'leader process exit did not trigger TCP failover');
  await chat(entries[0].p, entries[1].p, '协调者离开，海仍继续');
  await feed(entries[1].p);
  await departed.node.start(); await ready(departed.p, departed.node);
  entries.push(departed); await merged(3, ids);
  assert.deepEqual((await state(departed.p)).roots, original.roots);
  assert.equal((await state(departed.p)).actor, original.actor);
  assert.equal((await state(departed.p)).balance, original.balance);
  await until(async () => (await departed.node.query('peers')).peers.length > 0, 'restarted leader did not rejoin');
  await chat(entries[0].p, departed.p, '回来的同事仍能收到聊天');
  const zip = await fetch(departed.node.base + '/download.zip'); assert.equal(zip.status, 200);
  const bytes = Buffer.from(await zip.arrayBuffer()); assert.equal(bytes.readUInt32LE(0), 0x04034b50);
  assert(zipEntry(bytes, 'www/index.html').length > 0);
  assert(zipEntry(bytes, process.platform === 'win32' ? '鱼来.exe' : 'fishcome').length > 0);
  assert.match(JSON.parse(zipEntry(bytes, 'join.json').toString('utf8')).invite, /^YL1\./);
  let ff = skipFirefox ? 'skipped by test configuration' : 'not installed';
  if (firefoxInstalled) {
    const f = await browser(firefox), fp = await open(await launch(), '火狐同事', f);
    ids.push(await draw(fp.p, 'fish', '火口', '火鱼'));
    await connect(fp.p, entries[0].node); entries.push(fp); await merged(4, ids);
    await chat(fp.p, departed.p, '火狐接入中文海'); ff = 'passed';
  }
  if (requireFirefox) assert.equal(ff, 'passed', 'Required Firefox smoke test did not pass');
  const retained = await state(departed.p);
  for (const e of entries) { await e.p.goto('about:blank'); await e.node.stop(); }
  await pause(1000); await departed.node.start(); await ready(departed.p, departed.node);
  assert.deepEqual(await state(departed.p), retained, 'short offline restart must retain actor, roots, fish, scenery, wallet');
  assert.deepEqual(errors, []);
  console.log(JSON.stringify({ chromium: 'passed', firefox: ff, checks: ['creation/billing', 'TCP mesh', 'world merge', 'full nickname/safe chat', 'scenery collision repair', 'surface-only food', 'non-leader third join', 'process failover/rejoin', 'short offline restart', 'portable ZIP'], errors }));
}).catch(error => { console.error(error); process.exitCode = 1; });
