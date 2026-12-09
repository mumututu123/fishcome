const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { withNativeLaunchers, place, observePoses, pause, chromium } = require('./native-browser.cjs');

// Observe actual presentations, not requestAnimationFrame callbacks that can
// fire even when the renderer skips a frame.
function observeDraws(SeaRenderHost, targetFishId) {
  const draw = SeaRenderHost.prototype.draw;
  globalThis.drawSamples = [];
  SeaRenderHost.prototype.draw = function (world, ...args) {
    const previous = this.lastFrame, result = draw.apply(this, [world, ...args]);
    if (this.lastFrame && this.lastFrame !== previous) {
      let anyInterpolated = false, anyVisibleSwim = false;
      const grid = this.webgl?.hitGrid;
      const frame = grid ? grid.frames[(grid.next + grid.maxFrames - 1) % grid.maxFrames] : null;
      const owners = frame ? frame.owners : this.cpu?.paintedFishOwners;
      const cells = frame ? frame.cells : this.cpu?.paintedFish;
      const coords = frame ? frame.coordinates : this.cpu?.paintedCoordinates;
      const stride = frame ? 4 : 2;
      const count = frame ? frame.count : owners?.length ?? 0;
      if (owners && coords && world?.data) {
        const seen = new Set();
        for (let i = 0; i < count; i++) {
          const ownerId = owners[i];
          if (!ownerId || seen.has(ownerId)) continue;
          seen.add(ownerId);
          if (this.swims?.has(ownerId)) anyVisibleSwim = true;
          const cellId = typeof cells[i] === 'string' ? cells[i] : cells[i]?.id;
          const cell = world.data.chars[cellId], fish = world.data.fishes[ownerId];
          if (cell && fish) {
            const end = this.screen(fish.x + fish.facing * cell.x, fish.y + cell.y);
            if (Math.hypot(end.x - coords[i * stride], end.y - coords[i * stride + 1]) >= .001) { anyInterpolated = true; break; }
          }
        }
      }
      drawSamples.push({ ...this.lastFrame, anyInterpolated, anyVisibleSwim });
    }
    return result;
  };
}
async function centerOnFish(page, fishId) {
  await page.locator('#myFish').click();
  await page.locator(`.fishCard[data-fish="${fishId}"]`).click();
  await page.locator('#closeInspector').click();
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
}
async function centerOnMovingFish(page, fallbackId) {
  // Prefer an owned fish with sustained horizontal motion (not just a transient
  // crowding nudge or vertical alignment to light depth) and plenty of time left
  // before its next 12-second wander phase boundary.
  const movingId = await page.evaluate(async fallback => {
    const start = performance.now();
    while (performance.now() - start < 5000) {
      const data = tide.world.data;
      const before = Object.fromEntries(Object.values(data.fishes).map(f => [f.id, { x: f.x, y: f.y }]));
      await new Promise(r => setTimeout(r, 600));
      const nowData = tide.world.data;
      const tick = nowData.tick ?? 0;
      const mine = Object.values(nowData.fishes).filter(f => f.actor === tide.identity.actor);
      const horizontal = [];
      const anyMoved = [];
      for (const f of mine) {
        const prev = before[f.id];
        if (!prev) continue;
        const dx = f.x !== prev.x, dy = f.y !== prev.y;
        if (!dx && !dy) continue;
        const created = Number.isFinite(f.created) ? f.created : tick;
        const phaseElapsed = ((tick - created) % 12000 + 12000) % 12000;
        const candidate = { id: f.id, phaseElapsed };
        if (dx) horizontal.push(candidate);
        else anyMoved.push(candidate);
      }
      const pool = horizontal.length ? horizontal : anyMoved;
      if (pool.length) {
        pool.sort((a, b) => a.phaseElapsed - b.phaseElapsed);
        return pool[0].id;
      }
    }
    return fallback;
  }, fallbackId);
  await centerOnFish(page, movingId);
}
async function rate(page, fps) {
  await page.locator('#frameRateButton').click();
  await page.locator(`#frameRatePanel [data-fps="${fps}"]`).click();
  assert.equal(Number((await page.locator('#frameRateValue').textContent()).match(/\d+/)[0]), fps);
  await page.keyboard.press('Escape');
}
async function setRateBySlider(page, fps) {
  await page.locator('#frameRateButton').click();
  const slider = page.locator('#frameRateSlider');
  await slider.press('Home');
  for (let value = 1; value < fps; value++) await slider.press('ArrowRight');
  assert.equal(await slider.inputValue(), String(fps));
  assert.equal(Number((await page.locator('#frameRateValue').textContent()).match(/\d+/)[0]), fps);
  await page.keyboard.press('Escape');
  await page.locator('#frameRatePanel').waitFor({ state: 'hidden' });
}
async function measure(page, fps, { software3dCI = false, recenterOnMoving = null } = {}) {
  for (let attempt = 0; attempt < 3; attempt++) {
    await page.evaluate(() => drawSamples.length = 0);
    await pause(software3dCI ? 2000 : 2500);
    const frames = await page.evaluate(() => drawSamples);
    assert(frames.length >= 4, 'actual frame samples');
    const measured = (frames.length - 1) * 1000 / (frames.at(-1).at - frames[0].at);
    if (fps === 2) {
      assert(measured >= 1.5 && measured <= 2.5, `default cadence ${measured}: ${JSON.stringify(frames.map(f => [f.tick, f.at]))}`);
      assert.equal(new Set(frames.map(f => f.tick)).size, frames.length, 'default draws once per pose');
      assert(frames.every(f => f.firstFishScreen?.atFishPosition === true), 'default presents confirmed fish positions');
      return measured.toFixed(1);
    }
    const minCadence = software3dCI ? 2.5 : fps * 26 / 30;
    const maxCadence = software3dCI ? fps * 38 / 30 : fps * 34 / 30;
    assert(measured >= minCadence && measured <= maxCadence, `${fps} fps actual cadence ${measured}: ${JSON.stringify(frames.map(f => [f.tick, f.at]))}`);
    assert(frames.every(f => f.firstFishScreen != null), `${fps} fps frames must actually draw fish`);
    const visibleSwimFrames = frames.filter(f => f.anyVisibleSwim).length;
    if (visibleSwimFrames === 0 && recenterOnMoving && attempt < 2) {
      // Every visible fish entered a stationary wander/quiet pause during this
      // window; re-center on an actively moving fish rather than masking an
      // interpolation defect.
      await recenterOnMoving();
      continue;
    }
    assert(visibleSwimFrames > 0, `${fps} fps measurement saw no moving visible fish across ${frames.length} frames`);
    assert(frames.some(f => f.anyInterpolated), `${fps} fps must interpolate fish positions between ticks (frames=${frames.length}, visibleSwimFrames=${visibleSwimFrames}, ticks=${frames[0].tick}..${frames.at(-1).tick})`);
    return measured.toFixed(1);
  }
}

async function checkControls(page, touch = false) {
  const button = page.locator('#frameRateButton'), panel = page.locator('#frameRatePanel');
  const toggle = () => touch ? button.tap() : button.click();
  await toggle();
  async function layout() {
    const rects = await page.evaluate(() => {
      const get = id => document.getElementById(id).getBoundingClientRect().toJSON();
      return { button: get('frameRateButton'), mode: get('scene3dToggle'), panel: get('frameRatePanel'),
        chat: document.querySelector('.chat').getBoundingClientRect().toJSON(), width: innerWidth };
    });
    assert(rects.button.left >= rects.mode.right - 1 && rects.button.right <= rects.width);
    assert(rects.panel.bottom <= rects.button.top + 1 && rects.panel.left >= 0 && rects.panel.right <= rects.width);
    assert(rects.chat.left >= rects.panel.right || rects.chat.bottom <= rects.panel.top);
  }
  await layout();
  if (touch) {
    const viewport = page.viewportSize();
    await page.setViewportSize({ ...viewport, width: 320 }); await layout(); await page.setViewportSize(viewport);
  }
  const camera = await page.evaluate(() => tide.view.camera);
  for (const fps of [2, 15, 30, 60, 120, 240]) {
    const control = panel.locator(`[data-fps="${fps}"]`);
    if (touch) await control.tap(); else await control.click();
    assert.equal(Number((await page.locator('#frameRateValue').textContent()).match(/\d+/)[0]), fps);
  }
  const slider = page.locator('#frameRateSlider');
  await slider.focus(); await page.keyboard.press('Home');
  assert.equal(await slider.inputValue(), '1');
  await page.keyboard.press('ArrowRight'); assert.equal(await slider.inputValue(), '2');
  assert.deepEqual(await page.evaluate(() => tide.view.camera), camera, 'controls must not pan the sea');
  await page.locator('#frameRateReset').click(); assert.equal(await page.locator('#frameRateReset').isVisible(), false);
  await page.keyboard.press('Escape'); await panel.waitFor({ state: 'hidden' });
  await toggle(); await toggle(); await panel.waitFor({ state: 'hidden' });
  await page.locator('#feed').click(); await page.locator('#placeFood').click();
  await toggle(); await page.keyboard.press('Escape'); await panel.waitFor({ state: 'hidden' });
  assert(await page.locator('#modeBanner').isVisible(), 'closing frame panel does not cancel food placement');
  await page.keyboard.press('Escape'); await page.locator('#modeBanner').waitFor({ state: 'hidden' });
}
withNativeLaunchers(async ({ launch }) => {
  const node = await launch();
  await node.command('nick', { nick: '帧率验收' });
  const fish = await place(node, { kind: 'fish', name: '蓝鱼', gender: 'male', x: 379, y: 23,
    cells: Array.from('>o<', (ch, x) => ({ x, y: 0, ch, color: '#79b8ff' })), cost: 3 });
  // Place companion fast fish spaced around the viewport so at least one visible
  // fish keeps swimming even if others have the "quiet" trait or enter a 12-second
  // stationary wander epoch (total cost: 3 + 6 * 2 = 15, leaving 5 for feeding UI).
  for (const [i, [x, y]] of [[369, 17], [389, 17], [369, 27], [389, 27], [379, 15], [379, 29]].entries()) {
    await place(node, { kind: 'fish', name: '伴' + i, gender: i % 2 ? 'female' : 'male', x, y,
      cells: Array.from('o>', (ch, cx) => ({ x: cx, y: 0, ch, color: '#8be7df' })), cost: 2 });
  }
  // Default CDP context, without Playwright's focus emulation, exercises actual
  // visibilitychange when switching tabs in an isolated Chromium.
  const instance = await chromium.launchServer({ channel: 'chromium', args: ['--remote-debugging-port=0', '--enable-unsafe-swiftshader'] });
  try {
    const profile = instance.process().spawnargs.find(arg => arg.startsWith('--user-data-dir=')).slice('--user-data-dir='.length);
    let port;
    for (let i = 0; i < 100 && !port; i++) {
      try { [port] = fs.readFileSync(path.join(profile, 'DevToolsActivePort'), 'utf8').split('\n'); }
      catch (error) { if (!['EBUSY', 'ENOENT'].includes(error.code)) throw error; }
      if (!port) await pause(20);
    }
    assert(Number(port) > 0);
    const browser = await chromium.connectOverCDP('http://127.0.0.1:' + port, { noDefaults: true });
    const context = browser.contexts()[0], errors = [];
    for (const backend of ['webgl2', 'cpu']) for (const relief of [false, true]) {
      const software3dCI = Boolean(process.env.CI) && relief;
      const page = await context.newPage();
      if (software3dCI) await page.setViewportSize({ width: 800, height: 600 });
      page.on('pageerror', error => errors.push(error.message));
      const poses = observePoses(page);
      await page.route('**/render/index.js', async route => {
        const response = await route.fetch();
        await route.fulfill({ response, body: await response.text() + '\n(' + observeDraws.toString() + `)(SeaRenderHost, ${JSON.stringify(fish.id)});` });
      });
      await page.goto(node.base + '/welcome.html');
      await page.evaluate(() => { localStorage.removeItem('tide.frameRate'); localStorage.removeItem('tide.scene3d'); });
      await page.goto(node.base + (backend === 'cpu' ? '/?renderer=cpu' : '/'));
      await page.waitForFunction(() => window.tide && drawSamples.length > 0);
      assert.equal(await page.evaluate(() => tide.view.backend), backend);
      const toggle = page.locator('#scene3dToggle');
      if ((await toggle.getAttribute('aria-pressed') === 'true') !== relief) await toggle.click();
      await page.waitForFunction(relief => (drawSamples.at(-1)?.mode === '3d') === relief, relief);
      await centerOnFish(page, fish.id);
      const defaultFps = await measure(page, 2);
      if (backend === 'webgl2' && !relief) await checkControls(page);
      const recenterOnMoving = () => centerOnMovingFish(page, fish.id);
      await recenterOnMoving();
      let rates;
      if (software3dCI) {
        // Under headless CI SwiftShader software WebGL, 30/60fps 3D floods the
        // CPU GPU-command queue and starves Playwright UI interaction; verify
        // continuous interpolation at 6fps, then return to 2fps before UI steps.
        await setRateBySlider(page, 6);
        rates = [await measure(page, 6, { software3dCI, recenterOnMoving })];
        await rate(page, 2);
      } else {
        await rate(page, 30); rates = [await measure(page, 30, { recenterOnMoving })];
        await recenterOnMoving();
        await rate(page, 60); rates.push(await measure(page, 60, { recenterOnMoving }));
      }
      if (backend === 'webgl2' && !relief) {
        await page.reload(); await page.waitForFunction(() => window.tide && drawSamples.length);
        await page.locator('#frameRateButton').click();
        assert.equal(await page.locator('#frameRateSlider').inputValue(), '60', 'custom rate persists after reload');
        await page.keyboard.press('Escape');
      }
      await page.locator('#frameRateButton').click(); await page.locator('#frameRateSlider').focus();
      await page.keyboard.press('Home'); await page.keyboard.press('Escape');
      const before = await page.evaluate(() => tide.view);
      const point = await page.evaluate(() => {
        for (let y = 160; y < innerHeight - 150; y += 40) for (let x = 160; x < innerWidth - 180; x += 40) {
          if (document.elementFromPoint(x, y)?.id === 'sea') return { x, y };
        }
        throw Error('No unobstructed sea canvas');
      });
      const mark = await page.evaluate(() => ({ frame: drawSamples.at(-1), at: performance.timeOrigin + performance.now() }));
      await page.mouse.move(point.x, point.y); await page.mouse.down(); await page.mouse.move(point.x + 36, point.y + 5, { steps: 3 }); await page.mouse.up();
      await page.waitForFunction(x => tide.view.camera.x !== x, before.camera.x);
      const changed = await page.waitForFunction(({ frame, at }) => drawSamples.find(f => f.at >= at && f.left !== frame.left), mark);
      assert((await changed.jsonValue()).at - mark.at < (software3dCI ? 800 : 350), 'camera pan wakes the canvas even at 1 fps');
      await page.locator('#zoomIn').click(); await page.waitForFunction(scale => tide.view.scale !== scale, before.scale);
      if (!software3dCI) await rate(page, 60);
      await page.locator('#myFish').click(); await page.locator(`.fishCard[data-fish="${fish.id}"]`).click();
      await page.locator('#followFish').click();
      await page.waitForFunction(id => tide.view.followingFish === id, fish.id);
      const other = await context.newPage();
      await other.bringToFront();
      await page.waitForFunction(() => document.hidden, null, { polling: 100 });
      const hiddenTick = (await node.query('snapshot')).tick, beforePoses = poses.length;
      await pause(2200);
      const resumedTick = (await node.query('snapshot')).tick;
      assert(resumedTick >= hiddenTick + 1500, 'daemon advances while tab hidden');
      await page.evaluate(() => drawSamples.length = 0);
      await page.bringToFront();
      await page.waitForFunction(() => !document.hidden && drawSamples.length > 0);
      const firstReturned = await page.evaluate(() => drawSamples[0]);
      assert(firstReturned.tick >= resumedTick, `returned foreground replayed stale tick ${firstReturned.tick} < ${resumedTick}`);
      assert(poses.length > beforePoses, 'live /ws resumes');
      assert.equal(page.workers().length, 0);
      await other.close(); await page.close();
      console.log(`${backend} ${relief ? '3D' : '2D'}: ${[defaultFps, ...rates].join('/')} fps, camera/follow/visibility passed`);
    }
    const mobile = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
    try {
      const page = await mobile.newPage();
      page.on('pageerror', error => errors.push(error.message));
      await page.goto(node.base + '/?renderer=cpu');
      await page.locator('#nickInput').fill('手机帧率');
      await page.locator('#welcomeForm .primary').click();
      await page.waitForFunction(() => window.tide);
      await checkControls(page, true);
      console.log('Desktop and mobile frame controls passed');
    } finally { await mobile.close(); }
    assert.deepEqual(errors, []);
  } finally { await instance.close(); }
}).catch(error => { console.error(error); process.exitCode = 1; });
