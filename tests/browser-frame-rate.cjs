const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { setTimeout: pause } = require('node:timers/promises');
const { chromium } = require('playwright');

const www = path.resolve(__dirname, '../www');
const types = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };

// Record geometry after the actual game canvas has drawn, in its owning thread.
function observeDraws(Renderer) {
  const draw = Renderer.prototype.draw;
  globalThis.drawSamples = [];
  Renderer.prototype.draw = function (world, ...args) {
    const result = draw.call(this, world, ...args);
    const cell = this.paintedFish[0], fish = cell && world.data.fishes[this.paintedFishOwners[0]];
    const end = fish && this.screen(fish.x + fish.facing * cell.x, fish.y + cell.y);
    drawSamples.push({ tick: world.data.tick, at: performance.timeOrigin + performance.now(),
      left: this.paintedLeft, top: this.paintedTop, size: this.paintedSize, relief: Boolean(this.scene3d),
      atFishPosition: end && Math.hypot(end.x - this.paintedCoordinates[0], end.y - this.paintedCoordinates[1]) < 0.001 });
    globalThis.nextDraw?.(drawSamples.at(-1));
    return result;
  };
}

const server = http.createServer((req, res) => {
  const route = new URL(req.url, 'http://localhost').pathname;
  if (route === '/local/events') {
    res.writeHead(200, { 'Content-Type': 'text/event-stream' });
    res.write(': ready\n\n');
    return;
  }
  if (route.startsWith('/local/')) {
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify(route === '/local/meta' ? { token: 'test', url: origin } : { ok: true, clients: [], hints: [] }));
    return;
  }
  const file = path.resolve(www, '.' + (route === '/' ? '/index.html' : route));
  if (!file.startsWith(www + path.sep) || !fs.existsSync(file)) return res.writeHead(404).end();
  res.setHeader('Content-Type', types[path.extname(file)] || 'application/octet-stream');
  let content = fs.readFileSync(file);
  if (route === '/engine.js' && stepMs !== 500) {
    const source = content.toString('utf8');
    assert(source.includes('step: 500,'));
    content = source.replace('step: 500,', 'step: ' + stepMs + ',');
  }
  res.write(content);
  if (route === '/renderer.js') res.write('\n(' + observeDraws.toString() + ')(Renderer);');
  res.end();
});

let origin, stepMs = 500;
async function seed(page) {
  await page.goto(origin + '/welcome.html');
  await page.evaluate(async () => {
    const { newIdentity, signer, set } = await import('./storage.js');
    const { World } = await import('./engine.js');
    const { Network } = await import('./network.js');
    const identity = await newIdentity('帧率验收'), now = Date.now();
    const world = new World(now, undefined, { populate: false, ambient: false });
    const sender = new Network(identity, {}, () => {}, () => {});
    sender.sign = await signer(identity);
    // The ID determines the fish's personality and swim pattern. Keep the
    // fish moving within the initial viewport during the cadence measurement.
    const op = { id: '00000000-0000-4000-8000-000000000000', actor: identity.actor, nick: identity.nick, roots: [world.id],
      t: now, kind: 'fish', name: '蓝鱼', gender: 'male', x: 379, y: 23,
      cells: Array.from('>o<', (ch, x) => ({ x, y: 0, ch, color: '#79b8ff' })), cost: 3 };
    const applied = world.apply({ ...op, proof: await sender.makeEnvelope('op', op) });
    if (!applied.ok) throw Error(applied.error);
    await set('checkpoint', { world: world.serialize(), lastOnlineAt: now });
  });
}

async function checkDefault(realm, count) {
  const first = await realm.evaluate(() => drawSamples.at(-1)?.tick || 0);
  let ticks = [];
  const deadline = Date.now() + (count + 16) * 500;
  while (Date.now() < deadline) {
    const samples = await realm.evaluate(first => drawSamples.filter(row => row.tick > first), first);
    ticks = [...new Set(samples.map(frame => frame.tick))];
    assert.equal(samples.length, ticks.length, '静止观看应在每个已确认的鱼群结算步只画一帧');
    if (ticks.length > count) {
      assert(samples.some(frame => frame.atFishPosition), '可见鱼群应实际绘制');
      assert(samples.every(frame => frame.atFishPosition !== false), '默认绘制应落在该步已确认的鱼位');
      break;
    }
    await pause(60);
  }
  assert(ticks.length > count, '未观察到足够多的完整结算步');
  for (let i = 1; i <= count; i++) assert.equal(ticks[i] - ticks[i - 1], 500, '结算步之间没有漏画');
}

async function waitForDraw(realm) {
  return realm.evaluate(() => new Promise((resolve, reject) => {
    const timeout = setTimeout(() => { delete globalThis.nextDraw; reject(Error('等待实际画布绘制超时')); }, 3500);
    globalThis.nextDraw = frame => { clearTimeout(timeout); delete globalThis.nextDraw; resolve(frame); };
  }));
}

async function choose(page, fps, touch = false) {
  const tick = page.locator('#frameRatePanel [data-fps="' + fps + '"]');
  if (touch) await tick.tap(); else await tick.click();
  await page.waitForFunction(value => Number(document.querySelector('#frameRateValue').textContent.match(/\d+/)?.[0]) === value, fps);
}

const readRate = page => page.locator('#frameRateValue').evaluate(output => Number(output.textContent.match(/\d+/)?.[0]));

async function measureCustom(realm) {
  const first = await waitForDraw(realm);
  await pause(2300);
  const frames = await realm.evaluate(since => drawSamples.filter(row => row.at >= since), first.at);
  const fps = 1000 * (frames.length - 1) / (frames.at(-1).at - frames[0].at);
  assert(fps >= 26 && fps <= 34, '30 帧设置的实际绘制频率为 ' + fps.toFixed(1));
  assert(frames.some(frame => frame.atFishPosition === false),
    '调至30帧后应看见结算步之间的鱼位，采集到可见鱼的帧数 ' + frames.filter(frame => frame.atFishPosition !== undefined).length);
}

// Move a real pointer through the range control. Searching the track by its
// visible readout works for either linear or piecewise scales and includes the detents.
async function dragTo(page, target, touch) {
  const slider = page.locator('#frameRateSlider');
  const box = await slider.boundingBox();
  const y = box.y + box.height / 2;
  let low = box.x + 1, high = box.x + box.width - 1;
  const cdp = touch && await page.context().newCDPSession(page);
  const finger = (type, x) => cdp.send('Input.dispatchTouchEvent', { type, touchPoints: x === undefined ? [] : [{ x, y }] });
  try {
    if (touch) await finger('touchStart', low);
    else { await page.mouse.move(low, y); await page.mouse.down(); }
    for (let i = 0; i < 16; i++) {
      const x = (low + high) / 2;
      if (touch) await finger('touchMove', x); else await page.mouse.move(x, y);
      const fps = await readRate(page);
      if (fps === target) return;
      if (fps < target) low = x; else high = x;
    }
    assert.fail('拖动无法停在 ' + target + ' 帧');
  } finally {
    if (touch) { await finger('touchEnd'); await cdp.detach(); } else await page.mouse.up();
  }
}

async function checkLayout(page) {
  const bounds = await page.evaluate(() => {
    const get = id => document.getElementById(id).getBoundingClientRect().toJSON();
    return { button: get('frameRateButton'), scene: get('scene3dToggle'), panel: get('frameRatePanel'),
      chat: document.querySelector('.chat').getBoundingClientRect().toJSON(), width: innerWidth };
  });
  assert(bounds.button.left >= bounds.scene.right - 1 && bounds.button.top < bounds.scene.bottom && bounds.button.right <= bounds.width,
    '帧率按钮应在可见视口内，紧靠3D右侧');
  assert(bounds.panel.bottom <= bounds.button.top + 1 && bounds.panel.left >= 0 && bounds.panel.right <= bounds.width,
    '面板应向上展开且在视口内');
  assert(bounds.chat.left >= bounds.panel.right || bounds.chat.bottom <= bounds.panel.top, '展开后的帧率面板不能遮住聊天室');
  if (process.env.TIDE_FRAME_RATE_SCREENSHOTS)
    await page.screenshot({ path: path.join(process.env.TIDE_FRAME_RATE_SCREENSHOTS, 'sea-' + bounds.width + '.png') });
}

async function checkControls(page, touch) {
  const button = page.locator('#frameRateButton'), panel = page.locator('#frameRatePanel');
  const toggle = () => touch ? button.tap() : button.click();
  await toggle();
  await checkLayout(page);
  if (touch) {
    const viewport = page.viewportSize();
    await page.setViewportSize({ ...viewport, width: 320 });
    await checkLayout(page);
    await page.setViewportSize(viewport);
  }
  assert.equal(await page.locator('#frameRateReset').isVisible(), false);
  const camera = await page.evaluate(() => tide.view);
  for (const fps of [2, 15, 30, 60, 120, 240]) await choose(page, fps, touch);
  for (const fps of [31, 29]) await dragTo(page, fps, touch);
  const slider = page.locator('#frameRateSlider');
  await slider.focus();
  await page.keyboard.press('ArrowRight');
  assert.equal(await readRate(page), 30);
  assert.deepEqual(await page.evaluate(() => tide.view), camera, '操作面板不应同时移动海景');
  await page.keyboard.press('Escape');
  await panel.waitFor({ state: 'hidden' });
  await toggle();
  await toggle();
  await panel.waitFor({ state: 'hidden' });
  await toggle();
  const { width, height } = page.viewportSize();
  if (touch) await page.touchscreen.tap(width / 2, height / 2);
  else await page.mouse.click(width / 2, height / 2);
  await panel.waitFor({ state: 'hidden' });
}

async function checkCamera(page, realm, action, kind) {
  const before = await waitForDraw(realm);
  // Count actual screen refresh opportunities after the input. This remains
  // meaningful on both slow CI displays and 160 Hz developer monitors.
  await page.evaluate(() => {
    const events = ['click', 'wheel', 'pointermove'];
    const mark = event => {
      if (event.type === 'pointermove' && !event.buttons) return;
      for (const name of events) document.removeEventListener(name, mark, true);
      window.cameraDeadline = new Promise(resolve => {
        requestAnimationFrame(() => requestAnimationFrame(() => requestAnimationFrame(() =>
          resolve(performance.timeOrigin + performance.now()))));
      });
    };
    window.cameraDeadline = undefined;
    for (const name of events) document.addEventListener(name, mark, true);
  });
  await action();
  const displayDeadline = await page.evaluate(() => window.cameraDeadline);
  assert(Number.isFinite(displayDeadline), '应观察到真实镜头输入事件');
  const deadline = Date.now() + 350;
  while (Date.now() < deadline) {
    const frame = await realm.evaluate(({ at, left, top, size }) =>
      drawSamples.find(row => row.at > at && (row.left !== left || row.top !== top || row.size !== size)), before);
    if (frame) {
      assert(frame.at - before.at < 350, kind + '应在下次常规绘制前更新画布');
      assert(frame.at <= displayDeadline, kind + '应在收到输入后的屏幕刷新时显示，不能等待低帧率定时器');
      return;
    }
    await pause(8);
  }
  assert.fail(kind + '后画布仍使用旧镜头');
}

async function checkEscWhilePlacing(page) {
  await page.locator('#feed').click();
  await page.locator('#placeFood').click();
  const banner = page.locator('#modeBanner');
  await banner.waitFor({ state: 'visible' });
  await page.locator('#frameRateButton').click();
  await page.keyboard.press('Escape');
  await page.locator('#frameRatePanel').waitFor({ state: 'hidden' });
  assert(await banner.isVisible(), '收起帧率面板时不能同时取消原有投放');
  await page.keyboard.press('Escape');
  await banner.waitFor({ state: 'hidden' });
}

async function cameraInputs(page, realm) {
  const viewport = page.viewportSize(), x = viewport.width / 2, y = viewport.height / 2;
  await checkCamera(page, realm, async () => {
    await page.mouse.move(x, y); await page.mouse.down(); await page.mouse.move(x + 36, y + 5); await page.mouse.up();
  }, '拖动');
  await checkCamera(page, realm, async () => {
    await page.mouse.move(x, y); await page.mouse.wheel(0, -60);
  }, '滚轮缩放');
  for (const id of ['zoomIn', 'zoomOut', 'seabed', 'surface']) {
    await checkCamera(page, realm, () => page.locator('#' + id).click(), id);
  }
}

async function enterSea(page, surface) {
  await page.goto(origin);
  await page.waitForFunction(() => window.tide);
  if (surface === 'relief') {
    const toggle = page.locator('#scene3dToggle');
    if (await toggle.getAttribute('aria-pressed') !== 'true') await toggle.click();
    await page.waitForFunction(() => drawSamples.at(-1)?.relief);
    return page;
  }
  if (surface === 'page') {
    await page.waitForFunction(() => drawSamples.at(-1)?.atFishPosition !== undefined);
    assert.equal(await page.locator('#sea').evaluate(canvas => canvas.style.opacity), '');
    return page;
  }
  await page.waitForFunction(() => document.querySelector('#sea').style.opacity === '0');
  const owner = page.workers().find(worker => new URL(worker.url()).pathname === '/render-owner.js');
  assert(owner, '独立画布应由绘制线程持有');
  return owner;
}

async function exercise(browser, surface, touch = false) {
  const context = await browser.newContext({ viewport: touch ? { width: 390, height: 844 } : { width: 1024, height: 768 },
    hasTouch: touch, isMobile: touch });
  const errors = [];
  try {
    if (surface === 'page') await context.addInitScript(() => {
      Object.defineProperty(HTMLCanvasElement.prototype, 'transferControlToOffscreen', { value: undefined });
    });
    const page = await context.newPage();
    page.setDefaultTimeout(7000);
    page.on('pageerror', error => { errors.push(error.message); console.error(error); });
    await seed(page);
    let realm = await enterSea(page, surface);
    await checkDefault(realm, surface === 'worker' ? 20 : 3);
    await checkControls(page, touch);
    realm = await enterSea(page, surface);
    await page.locator('#frameRateButton').click();
    assert.equal(await readRate(page), 30);
    await measureCustom(realm);
    await page.locator('#frameRateReset').click();
    await page.locator('#frameRateButton').click();
    await cameraInputs(page, realm);
    await page.locator('#frameRateButton').click();
    await page.locator('#frameRateSlider').focus();
    await page.keyboard.press('Home');
    assert.equal(await readRate(page), 1);
    await page.locator('#frameRateButton').click();
    await cameraInputs(page, realm);
    const settled = await waitForDraw(realm);
    const next = await waitForDraw(realm);
    assert(next.at - settled.at > 750, '停止操作后应恢复每秒一帧');
    await checkEscWhilePlacing(page);
    if (surface === 'worker') {
      await page.locator('#frameRateButton').click();
      await choose(page, 2);
      stepMs = 250;
      await enterSea(page, surface);
      await page.locator('#frameRateButton').click();
      assert.equal(await readRate(page), 2);
      await page.locator('#frameRateReset').click();
      assert.equal(await readRate(page), 4);
      await enterSea(page, surface);
      await page.locator('#frameRateButton').click();
      assert.equal(await readRate(page), 4);
    }
    assert.deepEqual(errors, []);
    console.log('通过', surface, touch ? '触屏' : '桌面');
  } finally { stepMs = 500; await context.close(); }
}

async function checkTabReturn(context, surface, rate, awayMs) {
  const page = await context.newPage();
  const other = await context.newPage();
  try {
    await page.bringToFront();
    if (surface === 'page') await page.addInitScript(() => {
      Object.defineProperty(HTMLCanvasElement.prototype, 'transferControlToOffscreen', { value: undefined });
    });
    await seed(page);
    await page.evaluate(rate => {
      localStorage.removeItem('tide.scene3d');
      if (rate) localStorage.setItem('tide.frameRate', String(rate));
      else localStorage.removeItem('tide.frameRate');
    }, rate);
    const realm = await enterSea(page, surface);
    const simulating = worker => worker.url().endsWith('/simulation-worker.js');
    const worker = page.workers().find(simulating) || await page.waitForEvent('worker', simulating);
    // Give each genuine simulation result its own display opportunity, as in a larger sea.
    await worker.evaluate(() => {
      const receive = self.onmessage;
      self.onmessage = async event => {
        if (event.data.kind === 'step') await new Promise(resolve => setTimeout(resolve, 35));
        return receive(event);
      };
    });
    const cdp = await context.newCDPSession(page);
    await page.evaluate(async () => {
      const { subscribeSimulationChanges } = await import('./simulation-changes.js');
      window.committedTicks = [];
      subscribeSimulationChanges((world, patch) => {
        if (patch?.values?.tick) committedTicks.push(world.data.tick);
      });
      document.addEventListener('visibilitychange', () => {
        if (document.hidden) {
          window.hiddenTick = committedTicks.at(-1);
          window.returnedAt = undefined;
        } else window.returnedAt = performance.timeOrigin + performance.now();
      });
    });
    await page.waitForFunction(() => committedTicks.length >= 2);
    if (surface === 'worker' && rate === null) {
      await other.bringToFront();
      // A hidden tab may keep running. Returning from that state should show
      // the step that was already available when the player came back.
      await page.waitForFunction(() => document.hidden && committedTicks.at(-1) >= hiddenTick + 1000, null, { polling: 100 });
      await page.bringToFront();
      const latest = await page.evaluate(() => committedTicks.at(-1));
      const next = await waitForDraw(realm);
      assert(next.tick >= latest, '后台正常运行时应接上已结算的最新鱼位');
    }
    await other.bringToFront();
    assert(await page.evaluate(() => document.hidden), '切到其他标签后，海景应处于后台');
    if (surface === 'page') {
      // A completed hidden step can already be in memory before the tab freezes.
      await page.waitForFunction(() => committedTicks.at(-1) > hiddenTick, null, { polling: 100 });
    }
    await cdp.send('Page.setWebLifecycleState', { state: 'frozen' });
    await pause(awayMs);
    await page.bringToFront();
    await page.waitForFunction(() => Number.isFinite(window.returnedAt));
    const { hiddenTick, returnedAt } = await page.evaluate(() => ({ hiddenTick, returnedAt }));
    if (surface === 'worker' && rate === null) {
      await page.waitForFunction(() => committedTicks.at(-1) > hiddenTick + 500 && committedTicks.at(-1) < returnedAt - 500);
      await other.bringToFront();
      await pause(120);
      await page.bringToFront();
    }
    await page.waitForFunction(() => committedTicks.at(-1) >= window.returnedAt);
    const ticks = await page.evaluate(() => committedTicks);
    for (let i = 1; i < ticks.length; i++) assert.equal(ticks[i] - ticks[i - 1], stepMs, '后台的鱼群结算必须完整保留');
    assert(returnedAt - hiddenTick > 4 * stepMs, '测试应产生多步需要补齐的进度');
    await waitForDraw(realm);
    const frames = await realm.evaluate(since => drawSamples.filter(row => row.at >= since), returnedAt);
    const obsolete = frames.filter(row => row.tick > hiddenTick && row.tick <= returnedAt - stepMs);
    assert.equal(obsolete.length, 0, '切回后画布不应播放离开期间的旧鱼位');
    assert(frames.some(row => row.tick >= returnedAt - stepMs && row.atFishPosition !== undefined), '切回后应能看到当前鱼群');
  } finally {
    await other.close();
    await page.close();
  }
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  origin = 'http://127.0.0.1:' + server.address().port;
  // Playwright normally emulates focus in every tab. Connect to the isolated
  // test browser's default context without overrides to exercise real tab switches.
  const instance = await chromium.launchServer({ channel: 'chromium', args: ['--remote-debugging-port=0'] });
  try {
    const prefix = '--user-data-dir=';
    const profile = instance.process().spawnargs.find(arg => arg.startsWith(prefix)).slice(prefix.length);
    const [port] = fs.readFileSync(path.join(profile, 'DevToolsActivePort'), 'utf8').split('\n');
    const browser = await chromium.connectOverCDP('http://127.0.0.1:' + port, { noDefaults: true });
    const context = browser.contexts()[0];
    await checkTabReturn(context, 'worker', null, 11400);
    await checkTabReturn(context, 'worker', 30, 4200);
    await checkTabReturn(context, 'page', 30, 4200);
    await checkTabReturn(context, 'relief', null, 4200);
    await exercise(browser, 'worker');
    await exercise(browser, 'page', true);
    await exercise(browser, 'relief');
  } finally { await instance.close(); }
}

main().catch(error => { console.error(error); process.exitCode = 1; }).finally(() => server.close());
