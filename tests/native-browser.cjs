const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawn, execFileSync } = require('node:child_process');
const { once } = require('node:events');
const { availablePort, waitForHealth, printVersion } = require('./release-fixtures.cjs');
const { cleanupReleaseFixtures } = require('./release-cleanup.cjs');
const { chromium, firefox } = require(process.env.TIDE_TEST_MODULES ? path.join(process.env.TIDE_TEST_MODULES, 'playwright') : 'playwright');
const project = path.resolve(__dirname, '..');
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));

async function withNativeLaunchers(run) {
  const parent = fs.realpathSync(os.tmpdir());
  const root = fs.mkdtempSync(path.join(parent, 'fishcome-e2e-'));
  const browsers = [], children = [];
  const launcherName = process.platform === 'win32' ? 'fishcome.exe' : 'fishcome';
  try {
    const exe = path.join(root, launcherName);
    if (process.env.TIDE_TEST_LAUNCHER) {
      fs.copyFileSync(process.env.TIDE_TEST_LAUNCHER, exe);
    } else {
      const env = { ...process.env, CGO_ENABLED: '0' };
      delete env.GOOS; delete env.GOARCH;
      execFileSync('go', ['build', '-o', exe, './launcher'], { cwd: project, env, stdio: 'inherit' });
    }
    fs.cpSync(path.join(project, 'www'), path.join(root, 'www'), { recursive: true });
    const { version } = printVersion(exe);
    async function launch() {
      const port = await availablePort(), base = `http://127.0.0.1:${port}`;
      const dataDir = path.join(root, `data-${port}`);
      let child, exited, token;
      const node = { port, base, dataDir, start, stop, query, command };
      async function start() {
        assert(!child, 'launcher already started');
        child = spawn(exe, ['--headless', '--loopback', '--port', String(port), '--data-dir', dataDir], {
          cwd: root, windowsHide: true, stdio: ['ignore', 'ignore', 'inherit']
        });
        children.push(child);
        exited = once(child, 'exit');
        await waitForHealth(port, version);
        token = (await (await fetch(base + '/local/meta')).json()).token;
        assert(token, 'native launcher token');
      }
      async function stop() {
        if (!child) return;
        if (child.exitCode === null && child.signalCode === null) { child.kill(); await exited; }
        child = undefined;
      }
      async function request(route, body) {
        const res = await fetch(base + '/local/world/' + route, {
          headers: { 'X-Fishcome-Token': token, 'Content-Type': 'application/json' },
          ...(body === undefined ? {} : { method: 'POST', body: JSON.stringify(body) }), signal: AbortSignal.timeout(30000)
        });
        const value = await res.json();
        assert(res.ok && value.ok !== false, `${route}: ${JSON.stringify(value)}`);
        return value;
      }
      async function query(route) { return request(route); }
      async function command(route, body = {}) { return (await request(route, body)).result; }
      await start();
      return node;
    }
    async function browser(type = chromium, options = {}) {
      const instance = await type.launch({ headless: true, ...options });
      browsers.push(instance);
      return instance;
    }
    await run({ launch, browser, root });
  } finally {
    try { for (const browser of browsers) await browser.close(); }
    finally { await cleanupReleaseFixtures({ root, parent, children, launches: new Map(), launcherName }); }
  }
}

async function ready(page, node, nick) {
  await page.goto(node.base);
  if (nick) {
    await page.locator('#nickInput').fill(nick);
    await page.locator('#welcomeForm .primary').click();
  }
  await page.waitForFunction(() => window.tide);
}
async function connect(page, node) {
  await page.locator('#connect').click();
  await page.locator('#peerUrl').fill(node.base);
  await page.locator('#connectionForm .primary').click();
  await page.locator('#connectionDialog').waitFor({ state: 'hidden', timeout: 35000 });
}
const lastChat = new WeakMap();
async function chat(from, to, text) {
  // The real form throttles repeated sends from the same tab for 1.5 seconds.
  const previous = lastChat.get(from);
  if (previous !== undefined) {
    const remaining = 1550 - (Date.now() - previous);
    if (remaining > 0) await pause(remaining);
  }
  await from.locator('#chatInput').fill(text);
  await from.locator('#chatForm button').click();
  // The cooldown starts when the native command succeeds, not at the click.
  await from.waitForFunction(() => document.getElementById('chatInput').value === '');
  lastChat.set(from, Date.now());
  await to.locator('#chatMessages .message').filter({ hasText: text }).waitFor();
}
async function place(node, body) {
  for (let offset = 0; offset < 50; offset++) {
    const candidate = { ...body, x: body.x + offset };
    if ((await node.command('preview', candidate)).valid) return node.command('op', candidate);
  }
  assert.fail('No free placement for ' + body.kind);
}
async function draw(page, kind, glyphs, name, position) {
  const before = await page.evaluate(kind => Object.keys(tide.world.data[kind === 'fish' ? 'fishes' : 'scenes']), kind);
  await page.locator(kind === 'fish' ? '#makeFish' : '#makeScene').click();
  await page.locator('#glyphInput').fill(glyphs);
  await page.locator('#prepareBeads').click();
  const grid = await page.locator('#gridCanvas').boundingBox(), size = kind === 'fish' ? 15 : 20;
  for (let i = 0; i < [...glyphs].length; i++) {
    await page.locator('[data-bead-id]').first().click();
    await page.mouse.click(grid.x + (5.5 + i) * grid.width / size, grid.y + 5.5 * grid.height / size);
  }
  if (name) await page.locator('#fishNameInput').fill(name);
  await page.locator('#placeDrawing').click();
  const point = await page.evaluate(position => {
    const data = tide.world.data, { camera, scale } = tide.view, size = 18 * scale;
    if (position) return { x: innerWidth / 2 + (position.x - camera.x + .5) * size, y: innerHeight / 2 + (position.y - camera.y + .5) * size };
    for (let dy = -5; dy <= 8; dy++) for (let dx = -12; dx <= 12; dx++) {
      const x = ((Math.floor(camera.x + dx) % 1000) + 1000) % 1000, y = Math.floor(camera.y + dy);
      if (y < 4 || y >= data.terrain.depths[x] - 5) continue;
      const blocked = Object.values(data.chars).some(c => {
        const e = data.fishes[c.entity] || data.scenes[c.entity];
        return e && Math.abs(e.x - x) < 8 && Math.abs(e.y - y) < 8;
      });
      if (!blocked) return { x: innerWidth / 2 + (x - camera.x + .5) * size, y: innerHeight / 2 + (y - camera.y + .5) * size };
    }
    throw Error('No free placement visible');
  }, position);
  await page.mouse.move(point.x, point.y); await page.mouse.click(point.x, point.y);
  await page.waitForFunction(({ kind, before }) => Object.values(tide.world.data[kind === 'fish' ? 'fishes' : 'scenes']).some(f => !before.includes(f.id) && f.actor === tide.identity.actor), { kind, before });
  return page.evaluate(({ kind, before }) => Object.values(tide.world.data[kind === 'fish' ? 'fishes' : 'scenes']).find(f => !before.includes(f.id) && f.actor === tide.identity.actor).id, { kind, before });
}
async function downloadJSON(page, selector) {
  const pending = page.waitForEvent('download');
  await page.locator(selector).click();
  const download = await pending;
  return JSON.parse(fs.readFileSync(await download.path(), 'utf8'));
}
function observePoses(page) {
  const ticks = [];
  page.on('websocket', socket => {
    if (new URL(socket.url()).pathname === '/ws') socket.on('framereceived', ({ payload }) => {
      if (Buffer.isBuffer(payload) && payload.subarray(0, 4).toString() === 'FCP1') ticks.push(Date.now());
    });
  });
  return ticks;
}
module.exports = { withNativeLaunchers, ready, connect, chat, place, draw, downloadJSON, observePoses, pause, chromium, firefox };
