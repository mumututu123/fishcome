const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { withNativeLaunchers, place, observePoses, pause, chromium } = require('./native-browser.cjs');
const { controlSwim, inspectSwim, checkSwimPixels } = require('./frame-rate-probe.cjs');

// Observe actual presentations, not requestAnimationFrame callbacks that can
// fire even when the renderer skips a frame.
function observeDraws(SeaRenderHost, targetFishId, stepMs) {
  const draw = SeaRenderHost.prototype.draw;
  globalThis.drawSamples = [];
  SeaRenderHost.prototype.draw = function (world, ...args) {
    const now = args[0] ?? performance.now();
    const previous = this.lastFrame, result = draw.apply(this, [world, ...args]);
    if (this.lastFrame && this.lastFrame !== previous) {
      let offset;
      const grid = this.webgl?.hitGrid;
      const frame = grid ? grid.frames[(grid.next + grid.maxFrames - 1) % grid.maxFrames] : null;
      const owners = frame ? frame.owners : this.cpu?.paintedFishOwners;
      const cells = frame ? frame.cells : this.cpu?.paintedFish;
      const coords = frame ? frame.coordinates : this.cpu?.paintedCoordinates;
      const stride = frame ? 4 : 2;
      const count = frame ? frame.count : owners?.length ?? 0;
      if (owners && coords && world?.data) {
        for (let i = 0; i < count; i++) {
          const ownerId = owners[i];
          if (ownerId !== targetFishId) continue;
          const cellId = typeof cells[i] === 'string' ? cells[i] : cells[i]?.id;
          const cell = world.data.chars[cellId], fish = world.data.fishes[ownerId];
          if (cell && fish) {
            const end = this.screen(fish.x + fish.facing * cell.x, fish.y + cell.y);
            const size = this.lastFrame.size;
            offset = { x: (coords[i * stride] - end.x) / size, y: (coords[i * stride + 1] - end.y) / size };
            break;
          }
        }
      }
      const fish = world.data.fishes[targetFishId];
      const pose = fish && { x: fish.x, y: fish.y, direction: this.swims?.get(targetFishId),
        phase: (now - this.swimStart) / stepMs };
      drawSamples.push({ ...this.lastFrame, offset, pose });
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
async function detectSoftwareWebGL(page) {
  return page.evaluate(() => {
    const canvas = document.createElement('canvas');
    const gl = canvas.getContext('webgl2');
    if (!gl) return false;
    const ext = gl.getExtension('WEBGL_debug_renderer_info');
    const renderer = String(ext ? gl.getParameter(ext.UNMASKED_RENDERER_WEBGL) : gl.getParameter(gl.RENDERER) || '');
    gl.getExtension('WEBGL_lose_context')?.loseContext();
    return /swiftshader|llvmpipe|software|mesa offscreen|basic render driver/i.test(renderer);
  });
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
async function measure(page, fps, motion, { softwareWebgl3d = false } = {}) {
  await page.evaluate(() => drawSamples.length = 0);
  await pause(softwareWebgl3d ? 2000 : 2500);
  const frames = await page.evaluate(() => drawSamples);
  assert(frames.length >= 4, 'actual frame samples');
  const measured = (frames.length - 1) * 1000 / (frames.at(-1).at - frames[0].at);
  if (fps === 2) {
    assert(measured >= 1.5 && measured <= 2.5, `default cadence ${measured}: ${JSON.stringify(frames.map(f => [f.tick, f.at]))}`);
    assert.equal(new Set(frames.map(f => f.tick)).size, frames.length, 'default draws once per pose');
    assert(frames.every(f => f.firstFishScreen?.atFishPosition === true), 'default presents confirmed fish positions');
    return measured.toFixed(1);
  }
  const minCadence = softwareWebgl3d ? 2.5 : fps * 26 / 30;
  const maxCadence = softwareWebgl3d ? fps * 38 / 30 : fps * 34 / 30;
  assert(measured >= minCadence && measured <= maxCadence, `${fps} fps actual cadence ${measured}: ${JSON.stringify(frames.map(f => [f.tick, f.at]))}`);
  const framesWithoutFishHits = frames.filter(f => !f.firstFishScreen).length;
  // Keep the rate measurement fixed. A busy GPU can yield endpoint-only frames
  // in that interval. Wait for input phases, never for a hit assertion to pass.
  let samples = frames;
  let report = inspectSwim(samples, motion, softwareWebgl3d);
  const deadline = performance.now() + 5000;
  while (!report.ready && !report.failure && performance.now() < deadline) {
    await pause(160);
    samples = await page.evaluate(() => drawSamples);
    report = inspectSwim(samples, motion, softwareWebgl3d);
  }
  if (framesWithoutFishHits || report.failure || !report.ready) {
    const recent = samples.slice(-8).map(({ tick, pose, offset }) => ({ tick, pose, offset }));
    assert.fail(`${fps} fps target motion: ${JSON.stringify({ anchor: motion.anchor, framesWithoutFishHits, ...report, recent })}`);
  }
  return measured.toFixed(1);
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
    cells: Array.from('o>', (ch, x) => ({ x, y: 0, ch, color: '#79b8ff' })), cost: 2 });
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
      const page = await context.newPage();
      page.on('pageerror', error => errors.push(error.message));
      const poses = observePoses(page);
      const motion = await controlSwim(page, fish.id);
      await page.route('**/render/index.js', async route => {
        const response = await route.fetch();
        await route.fulfill({ response, body: await response.text() + '\n(' + observeDraws.toString() + `)(SeaRenderHost, ${JSON.stringify(fish.id)}, WORLD_STEP);` });
      });
      await page.goto(node.base + '/welcome.html');
      await page.evaluate(() => { localStorage.removeItem('tide.frameRate'); localStorage.removeItem('tide.scene3d'); });
      await page.goto(node.base + (backend === 'cpu' ? '/?renderer=cpu' : '/'));
      await page.waitForFunction(() => window.tide && drawSamples.length > 0);
      assert.equal(await page.evaluate(() => tide.view.backend), backend);
      const softwareWebgl3d = backend === 'webgl2' && relief && await detectSoftwareWebGL(page);
      if (softwareWebgl3d) await page.setViewportSize({ width: 800, height: 600 });
      const toggle = page.locator('#scene3dToggle');
      if ((await toggle.getAttribute('aria-pressed') === 'true') !== relief) await toggle.click();
      await page.waitForFunction(relief => (drawSamples.at(-1)?.mode === '3d') === relief, relief);
      await centerOnFish(page, fish.id);
      const defaultFps = await measure(page, 2, motion);
      if (backend === 'webgl2' && !relief) await checkControls(page);
      // Pin the next socket poses before centering or operating the slider.
      // The live fish can otherwise swim outside the centered viewport.
      motion.anchor = await page.evaluate(id => {
        const { x, y } = tide.world.data.fishes[id];
        return { x, y, tick: tide.world.data.tick };
      }, fish.id);
      await page.waitForFunction(anchor => {
        const sample = drawSamples.at(-1), pose = sample?.pose;
        return sample?.tick > anchor.tick && pose?.y === anchor.y &&
          ((pose.direction === 3 && pose.x === anchor.x) || (pose.direction === 5 && pose.x === anchor.x + 1));
      }, motion.anchor);
      await centerOnFish(page, fish.id);
      let rates;
      if (softwareWebgl3d) {
        // Under software WebGL (e.g. SwiftShader/llvmpipe), 30/60fps 3D floods
        // the CPU GPU-command queue and starves Playwright UI interaction; verify
        // continuous interpolation at 6fps, then return to 2fps before UI steps.
        await setRateBySlider(page, 6);
        rates = [await measure(page, 6, motion, { softwareWebgl3d })];
        await rate(page, 2);
      } else {
        await rate(page, 30); rates = [await measure(page, 30, motion)];
        await centerOnFish(page, fish.id);
        await rate(page, 60); rates.push(await measure(page, 60, motion));
      }
      motion.anchor = null;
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
      assert((await changed.jsonValue()).at - mark.at < (softwareWebgl3d ? 800 : 350), 'camera pan wakes the canvas even at 1 fps');
      await page.locator('#zoomIn').click(); await page.waitForFunction(scale => tide.view.scale !== scale, before.scale);
      if (!softwareWebgl3d) await rate(page, 60);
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
    const pixelPage = await context.newPage();
    try {
      await pixelPage.setViewportSize({ width: 320, height: 200 });
      await pixelPage.goto(node.base + '/welcome.html');
      for (const backend of ['cpu', 'webgl2']) for (const mode of ['2d', '3d']) {
        await pixelPage.evaluate(checkSwimPixels, { backend, mode });
      }
      console.log('Target fish pixels interpolate in CPU and WebGL2 flat and relief modes');
    } finally { await pixelPage.close(); }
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
