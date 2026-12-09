const assert = require('node:assert/strict');
const { generateKeyPairSync, createHash, sign, randomUUID } = require('node:crypto');
const { withNativeLaunchers, ready, observePoses, pause } = require('./native-browser.cjs');
const count = Number(process.argv[2] || 1000), duration = Number(process.argv[3] || 15);
assert(Number.isSafeInteger(count) && count > 0 && count <= 2600 && duration >= 5 && duration <= 180);

// Generate a real backup with independent fixture authors, signed creation
// records and two cells per fish; no browser simulation or extra player debit.
function capacityBackup(backup) {
  const world = backup.checkpoint.world, now = world.tick, roots = Object.keys(world.roots);
  for (const id of Object.keys(world.fishes)) delete world.ops[id];
  world.fishes = {}; world.travel = {};
  for (const [id, cell] of Object.entries(world.chars)) if (cell.kind === 'fish') delete world.chars[id];
  world.ops ||= {}; world.participants ||= {};
  let author;
  for (let i = 0; i < count; i++) {
    if (i % 10 === 0) {
      const { publicKey, privateKey } = generateKeyPairSync('ec', { namedCurve: 'P-256' });
      const key = publicKey.export({ format: 'jwk' });
      const actor = createHash('sha256').update(`${key.crv}:${key.x}:${key.y}`).digest('hex');
      author = { key, actor, privateKey, from: actor.slice(0, 16) + '-' + randomUUID(), nick: '容量鱼' };
      world.participants[actor] = author.nick;
    }
    const id = randomUUID(), x = i % 166 * 6, y = 3 + Math.floor(i / 166) * 4;
    const cells = [{ x: 0, y: 0, ch: 'o', color: '#8be7df' }, { x: 1, y: 0, ch: '鱼', color: '#8be7df' }];
    const body = { id, actor: author.actor, nick: author.nick, name: '容量', gender: 'male', t: now, roots, kind: 'fish', x, y, cells, cost: 2, registeredAt: 0 };
    const envelope = { id: randomUUID(), kind: 'op', from: author.from, actor: author.actor, key: author.key, body };
    const signature = sign('sha256', Buffer.from(JSON.stringify(envelope)), { key: author.privateKey, dsaEncoding: 'ieee-p1363' }).toString('base64');
    world.ops[id] = { ...body, proof: { ...envelope, signature } };
    world.fishes[id] = { id, actor: author.actor, nick: author.nick, name: body.name, gender: body.gender, x, y, facing: 1, created: now, lastFed: now, hungerAt: now + 86400000, cx: 0, cy: 0, posAt: now };
    world.travel[id] = { since: now, days: {} };
    cells.forEach((cell, j) => { const key = `${id}:${j}`; world.chars[key] = { ...cell, id: key, payer: author.actor, kind: 'fish', entity: id, path: [], created: now }; });
  }
  return backup;
}
function observeDraws(SeaRenderHost) {
  const draw = SeaRenderHost.prototype.draw;
  window.capacityFrames = [];
  SeaRenderHost.prototype.draw = function (...args) {
    const started = performance.now(), previous = this.lastFrame, value = draw.apply(this, args);
    if (this.lastFrame && this.lastFrame !== previous) capacityFrames.push({ ...this.lastFrame, drawMs: performance.now() - started });
    return value;
  };
}
withNativeLaunchers(async ({ launch, browser }) => {
  const node = await launch(); await node.command('nick', { nick: '浏览器容量测试' });
  await node.command('backup/import', capacityBackup(await node.query('backup')));
  const report = await node.query('diagnostics');
  assert.equal(report.fishCount, count); assert.deepEqual(report.invalidOrigins, []);
  const chromium = await browser(), page = await chromium.newPage({ viewport: { width: 1280, height: 720 } });
  const errors = [], poses = observePoses(page);
  page.on('pageerror', error => errors.push(error.message));
  await page.route('**/render/index.js', async route => {
    const response = await route.fetch();
    await route.fulfill({ response, body: await response.text() + '\n(' + observeDraws.toString() + ')(SeaRenderHost);' });
  });
  await ready(page, node);
  await page.waitForFunction(count => tide.world.counts.fish === count && capacityFrames.some(f => f.firstFishScreen), count);
  await page.locator('#frameRateButton').click(); await page.locator('#frameRatePanel [data-fps="30"]').click(); await page.keyboard.press('Escape');
  await page.locator('#surface').click();
  const beforeBalance = await page.evaluate(() => tide.balance());
  await page.locator('#feed').click(); await page.locator('#placeFood').click();
  const point = await page.evaluate(() => {
    const { camera, scale } = tide.view, size = 18 * scale;
    return { x: innerWidth / 2 + 8.5 * size, y: innerHeight / 2 + (.5 - camera.y) * size };
  });
  await page.mouse.click(point.x, point.y); await page.keyboard.press('Escape');
  await page.waitForFunction(balance => tide.balance() === balance - 1, beforeBalance);
  assert(Object.values((await node.query('snapshot')).ops).some(op => op.kind === 'food' && op.cost === 1 && op.proof));
  const start = Date.now(), poseStart = poses.length, initial = await page.evaluate(() => tide.view);
  await page.evaluate(() => capacityFrames.length = 0);
  while (Date.now() - start < duration * 1000) {
    await page.mouse.move(550, 350); await page.mouse.down(); await page.mouse.move(580, 357, { steps: 2 }); await page.mouse.up();
    await page.mouse.wheel(0, 60); await pause(500); await page.mouse.wheel(0, -60); await pause(500);
  }
  const end = await page.evaluate(() => ({ view: tide.view, frames: capacityFrames }));
  assert.notEqual(end.view.camera.x, initial.camera.x);
  assert(new Set(end.frames.map(f => f.size)).size > 1, 'zoom changed painted geometry');
  assert(end.frames.some(f => f.firstFishScreen), 'visible fish painted');
  const fps = end.frames.length / ((Date.now() - start) / 1000);
  assert(fps >= 15, `capacity draw cadence ${fps.toFixed(1)} fps`);
  assert(poses.length - poseStart >= Math.floor(duration), 'native pose stream stays live during input');
  assert.equal(page.workers().length, 0); assert.deepEqual(errors, []);
  const samples = end.frames.map(f => f.drawMs).sort((a, b) => a - b);
  console.log(JSON.stringify({ count, duration, fps: fps.toFixed(1), frames: end.frames.length, p95DrawMs: samples[Math.floor(samples.length * .95)], poses: poses.length - poseStart, balance: beforeBalance - 1, errors }));
}).catch(error => { console.error(error); process.exitCode = 1; });
