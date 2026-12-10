const assert = require('node:assert/strict');
const { createServer } = require('node:http');
const fs = require('node:fs');
const { readFile } = require('node:fs/promises');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const { spawn, execFileSync } = require('node:child_process');
const { once } = require('node:events');
const { createGunzip } = require('node:zlib');
const { createInterface } = require('node:readline');
const { chromium } = require(process.env.TIDE_TEST_MODULES ? path.join(process.env.TIDE_TEST_MODULES, 'playwright') : 'playwright');

const root = path.resolve(__dirname, '..');
async function freePort() {
  const server = net.createServer();
  await new Promise((resolve, reject) => server.once('error', reject).listen(0, '127.0.0.1', resolve));
  const port = server.address().port;
  await new Promise(resolve => server.close(resolve));
  return port;
}

// Keep the visible frame stable between Playwright sampling it and delivering
// a trusted pointer event. Native updates and the production hit test stay live.
function observeClickFrame(SeaRenderHost) {
  const draw = SeaRenderHost.prototype.draw;
  SeaRenderHost.prototype.draw = function (world, now = performance.now()) {
    const target = window.clickTarget;
    if (target?.point) return;
    const previous = this.lastFrame;
    draw.call(this, world, now);
    const frame = this.lastFrame;
    if (!target || !frame || frame === previous || frame.mode !== target.mode || frame.backend !== target.backend) return;
    const { kind, id } = target;
    const object = kind === 'fish' ? this.fishPose(world, id, now) : world.data.scenes[id];
    const cell = Object.values(world.data.chars).find(c => c.kind === kind && c.entity === id);
    if (!object || !cell) throw new Error('Missing click fixture ' + id);
    // Derive the expected position independently of the renderer’s hit grid.
    const p = this.screen(object.x + (object.facing ?? 1) * cell.x, object.y + cell.y);
    target.point = { x: p.x + frame.size / 2, y: p.y + frame.size / 2, tick: frame.tick };
  };
}

async function verifyApp(browser) {
  const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'fishcome-webgl2-'));
  let launcher, exited, context;
  try {
    const exe = path.join(temp, process.platform === 'win32' ? 'fishcome.exe' : 'fishcome');
    if (process.env.TIDE_TEST_LAUNCHER) {
      fs.copyFileSync(process.env.TIDE_TEST_LAUNCHER, exe);
    } else {
      const env = { ...process.env, CGO_ENABLED: '0' };
      delete env.GOOS; delete env.GOARCH;
      execFileSync('go', ['build', '-o', exe, './launcher'], { cwd: root, env, stdio: 'inherit' });
    }
    fs.cpSync(path.join(root, 'www'), path.join(temp, 'www'), { recursive: true });
    const port = await freePort(), origin = 'http://127.0.0.1:' + port;
    launcher = spawn(exe, ['--headless', '--loopback', '--port', String(port), '--data-dir', path.join(temp, 'data')], {
      cwd: temp, windowsHide: true, stdio: ['ignore', 'inherit', 'inherit']
    });
    exited = once(launcher, 'exit');
    let meta;
    for (let i = 0; i < 100 && !meta; i++) {
      if (launcher.exitCode !== null) throw new Error('Launcher exited before ready');
      try { const response = await fetch(origin + '/local/meta'); if (response.ok) meta = await response.json(); } catch {}
      if (!meta) await new Promise(resolve => setTimeout(resolve, 100));
    }
    assert.ok(meta?.token, 'native launcher ready');
    const command = async (name, body) => {
      const response = await fetch(origin + '/local/world/' + name, { method: 'POST',
        headers: { 'X-Fishcome-Token': meta.token, 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      const result = await response.json();
      assert(response.ok && result.ok, name + ': ' + JSON.stringify(result));
      return result.result;
    };
    context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await context.newPage(), errors = [], requested = [];
    page.on('pageerror', error => errors.push(error.message));
    let expectCpu3DFailure = false;
    page.on('console', message => {
      if (message.type() !== 'error') return;
      // The final test deliberately aborts this one module's request.
      if (expectCpu3DFailure && new URL(message.location().url, origin).pathname === '/scene-3d.js' &&
          message.text().startsWith('Failed to load resource: net::ERR_FAILED')) return;
      errors.push(message.text());
    });
    page.on('request', request => requested.push(new URL(request.url()).pathname));
    const workers = [];
    let poseFrames = 0;
    const sockets = [];
    page.on('websocket', socket => {
      const pathname = new URL(socket.url()).pathname;
      sockets.push(pathname);
      if (pathname === '/ws') socket.on('framereceived', ({ payload }) => {
        if (Buffer.isBuffer(payload) && payload.subarray(0, 4).toString() === 'FCP1') poseFrames++;
      });
    });
    page.on('worker', worker => workers.push(new URL(worker.url()).pathname));
    // Exercise the actual welcome form on an untouched native profile before
    // preparing the original rendering fixtures through the local HTTP API.
    await page.goto(origin + '/?renderer=cpu');
    await page.locator('#nickInput').fill('Render smoke');
    await page.locator('#welcomeForm button').click();
    await page.waitForFunction(() => window.tide?.identity.nick === 'Render smoke');
    assert(await page.locator('#welcomeDialog').isHidden());
    await command('nick', { nick: 'Render host' });
    async function place(body) {
      // Genesis has a random root; keep fixtures near the original camera without
      // assuming the native ocean happens to be empty at the chosen coordinates.
      for (let offset = 0; offset < 10; offset++) {
        const candidate = { ...body, x: body.x + offset };
        if ((await command('preview', candidate)).valid) return (await command('op', candidate)).id;
      }
      assert.fail('No free placement for ' + body.kind);
    }
    const ids = {
      fish: await place({ kind: 'fish', name: 'Bob', gender: 'male', x: 375, y: 23,
        cells: Array.from('>o<', (ch, x) => ({ x, y: 0, ch, color: '#79b8ff' })), cost: 3 }),
      scene: await place({ kind: 'scene', x: 385, y: 26,
        cells: Array.from('AB', (ch, x) => ({ x, y: 0, ch, color: '#a5dc86' })), cost: 2 })
    };
    await page.route('**/render/index.js', async route => {
      const response = await route.fetch();
      await route.fulfill({ response, body: await response.text() + '\n(' + observeClickFrame.toString() + ')(SeaRenderHost);' });
    });
    const toggle = page.locator('#scene3dToggle');
    async function mode(enabled) {
      if ((await toggle.getAttribute('aria-pressed') === 'true') !== enabled) await toggle.click();
      await page.waitForFunction(enabled => document.querySelector('#scene3dToggle').getAttribute('aria-pressed') === String(enabled), enabled);
    }
    async function click(kind, backend, mode) {
      const id = ids[kind];
      await page.evaluate(target => { window.clickTarget = target; }, { kind, id, backend, mode });
      try {
        const sample = await page.waitForFunction(() => window.clickTarget.point, null, { timeout: 4000 });
        const point = await sample.jsonValue();
        const surface = await page.evaluate(({ x, y }) => document.elementFromPoint(x, y)?.id, point);
        const context = JSON.stringify({ kind, id, backend, mode, point, surface });
        assert.equal(surface, 'sea', 'Click must reach the visible canvas: ' + context);
        if (kind === 'fish' && backend === 'webgl2' && mode === '3d') {
          // Advance both inputs while the previous picture is still on screen.
          await page.waitForFunction(tick => tide.world.data.tick > tick, point.tick, { timeout: 4000 });
          const cameraX = await page.evaluate(() => tide.view.camera.x);
          await page.mouse.move(point.x, point.y);
          await page.mouse.down();
          await page.mouse.move(point.x + 90, point.y);
          await page.mouse.up();
          assert.notEqual(await page.evaluate(() => tide.view.camera.x), cameraX, 'Drag must move the camera');
        }
        await page.mouse.click(point.x, point.y);
        // Pointer-up updates selection synchronously. Report the actual hit on a miss.
        assert.equal(await page.evaluate(() => tide.view.selected?.id), id, 'Wrong selection: ' + context);
      } finally {
        await page.evaluate(() => { window.clickTarget = null; });
      }
      await page.locator('#closeInspector').click();
    }
    async function exercise(backend, enabled) {
      await mode(enabled);
      assert.equal(await page.evaluate(() => tide.view.backend), backend);
      assert(!page.workers().some(worker => worker.url().endsWith('/render-owner.js')));
      for (const kind of ['fish', 'scene']) await click(kind, backend, enabled ? '3d' : '2d');
    }
    const previousSockets = sockets.length;
    await page.goto(origin + '/index.html');
    await page.waitForFunction(() => window.tide);
    assert(sockets.slice(previousSockets).includes('/ws'), 'App must connect to the native WebSocket');
    assert(await page.evaluate(({ fish, scene }) => Boolean(tide.world.data.fishes[fish] && tide.world.data.scenes[scene]), ids),
      'The first native state must include the seeded fish and scene');
    const initialTick = await page.evaluate(() => tide.world.data.tick);
    await page.waitForFunction(tick => tide.world.data.tick > tick, initialTick);
    assert(poseFrames > 0, 'App must receive native binary pose frames');
    assert.equal(await page.evaluate(() => tide.view.backend), 'webgl2');
    await exercise('webgl2', false); await exercise('webgl2', true);
    assert(!requested.includes('/scene-3d.js'), 'WebGL2 must not load the CPU 3D scene');
    await page.locator('canvas[aria-hidden="true"]').evaluate(canvas => {
      const event = new Event('webglcontextlost', { cancelable: true }); canvas.dispatchEvent(event);
      if (!event.defaultPrevented) throw Error('Context loss not handled');
    });
    await page.waitForFunction(() => tide.view.backend === 'cpu');
    await exercise('cpu', true); await exercise('cpu', false);
    assert(requested.includes('/scene-3d.js'), 'CPU relief must load the CPU 3D scene');
    assert.equal(await page.locator('#sea').evaluate(canvas => canvas.style.opacity), '');
    await page.goto(origin + '/?renderer=cpu'); await page.waitForFunction(() => window.tide);
    await exercise('cpu', false); await exercise('cpu', true);
    await mode(false);
    expectCpu3DFailure = true;
    await page.route('**/scene-3d.js', route => route.abort());
    await page.reload(); await page.waitForFunction(() => window.tide);
    await toggle.click();
    await page.waitForFunction(() => !document.querySelector('#scene3dToggle').hasAttribute('aria-busy'));
    assert.equal(await toggle.getAttribute('aria-pressed'), 'false');
    assert.equal(await page.locator('#toast').textContent(), '立体海景加载失败，当前使用平面海景');
    assert(await page.locator('#toast').isVisible());
    await page.unroute('**/scene-3d.js');

    // Native user-facing commands must survive the binary-feed cutover too.
    await page.locator('#chatInput').fill('Render smoke chat');
    await page.locator('#chatForm button').click();
    await page.waitForFunction(() => Object.values(tide.world.data.chats).some(chat => chat.body.text === 'Render smoke chat'));
    assert.match(await page.locator('#chatMessages').innerText(), /Render smoke chat/);
    const balance = await page.evaluate(() => tide.balance());
    async function previewAt(x, y, kind) {
      const target = await page.evaluate(({ x, y }) => ({ id: document.elementFromPoint(x, y)?.id,
        banner: document.querySelector('#modeBanner').hidden ? null : document.querySelector('#modeBanner').textContent }), { x, y });
      assert.equal(target.id, 'sea', 'Placement pointer must be on the sea: ' + JSON.stringify(target));
      const response = page.waitForResponse(response => new URL(response.url()).pathname === '/local/world/preview' &&
        response.request().postDataJSON().kind === kind, { timeout: 5000 });
      await page.mouse.move(x, y);
      try { return (await (await response).json()).result; }
      catch (error) {
        await page.keyboard.press('Control+Shift+D');
        const diagnostics = await page.locator('#diagLogs').textContent();
        throw new Error('Preview ' + kind + ': ' + JSON.stringify({ target, errors, diagnostics, requested: requested.slice(-12) }), { cause: error });
      }
    }
    await page.locator('#makeFish').click();
    await page.locator('#gridCellInput').focus();
    await page.keyboard.insertText('鱼');
    await page.keyboard.press('ArrowRight');
    await page.keyboard.insertText('o');
    await page.locator('#fishNameInput').fill('试鱼');
    await page.locator('#placeDrawing').click();
    let placed = false;
    for (const x of [640, 700, 760]) {
      if (!(await previewAt(x, 280, 'fish')).valid) continue;
      await page.mouse.click(x, 280); placed = true; break;
    }
    assert(placed, 'A preview-confirmed empty water cell for the UI-created fish');
    await page.waitForFunction(() => Object.values(tide.world.data.fishes).some(fish => fish.name === '试鱼'));
    assert.equal(await page.evaluate(() => tide.balance()), balance - 2);
    await page.locator('#feed').click();
    await page.locator('#foodGlyphInput').fill('粮');
    await page.locator('#foodColorInput').fill('#123456');
    await page.locator('#placeFood').click();
    assert.equal((await previewAt(640, 216, 'food')).valid, true);
    await page.mouse.click(640, 216);
    await page.waitForFunction(() => Object.values(tide.world.data.chars).some(cell => cell.kind === 'food' && cell.ch === '粮' && cell.color === '#123456'));
    assert.equal(await page.evaluate(() => tide.balance()), balance - 3);
    await page.keyboard.press('Escape');
    await page.locator('#connect').click();
    const download = page.waitForEvent('download');
    await page.locator('#backup').click();
    const backup = await download;
    const backupBytes = await readFile(await backup.path());
    const saved = JSON.parse(backupBytes.toString());
    assert.equal(saved.format, 'tide-backup-1');
    assert.equal(saved.identity.actor, await page.evaluate(() => tide.identity.actor));
    assert(saved.checkpoint.world.fishes[ids.fish] && saved.checkpoint.world.scenes[ids.scene]);
    await page.locator('#importBackup').setInputFiles({ name: 'smoke.json', mimeType: 'application/json', buffer: backupBytes });
    await page.waitForFunction(() => window.tide && !document.querySelector('#connectionDialog').open);
    assert.equal(await page.evaluate(() => tide.identity.nick), 'Render host');
    assert(await page.evaluate(({ fish, scene }) => Boolean(tide.world.data.fishes[fish] && tide.world.data.scenes[scene]), ids));
    assert(!workers.includes('/render-owner.js'), 'App must never launch render-owner.js');
    assert.deepEqual(errors, []);
    console.log('PASS: live app WebGL2, context loss fallback and explicit CPU in 2D/3D; native welcome, chat, preview/placement and backup round trip');
  } finally {
    await context?.close();
    if (launcher && launcher.exitCode === null && launcher.signalCode === null) { launcher.kill(); await exited; }
    const resolved = fs.realpathSync(temp), parent = fs.realpathSync(os.tmpdir());
    assert.equal(path.dirname(resolved), parent);
    assert(path.basename(resolved).startsWith('fishcome-webgl2-'));
    fs.rmSync(resolved, { recursive: true });
  }
}

// The legacy World.step no longer ships. Replay actual historical dense-engine
// poses for isolated renderer interpolation/revision measurements. Live native
// FCP1 and real launcher state transitions are exercised by verifyApp above.
async function denseRenderReplay() {
  const source = fs.createReadStream(path.join(root, 'internal/sim/testdata/shadow-full.json.gz'));
  const gunzip = createGunzip();
  const lines = createInterface({ input: source.pipe(gunzip), crlfDelay: Infinity });
  let initial, previous, frames = [];
  try {
    for await (const line of lines) {
      const row = JSON.parse(line);
      if (row.name === '5006') {
        initial = row.initial;
        previous = initial.fishes;
        continue;
      }
      if (!initial) continue;
      const { expected } = row;
      assert.equal(Object.keys(expected.fishes).length, 5006);
      assert.deepEqual(expected.cells, initial.cells, 'dense pose fixture must preserve static bodies');
      const swims = [];
      for (const [id, fish] of Object.entries(expected.fishes)) {
        const prior = previous[id];
        const dx = ((fish.x - prior.x + 500) % 1000 + 1000) % 1000 - 500, dy = fish.y - prior.y;
        if ((dx || dy) && Number.isInteger(dx) && Number.isInteger(dy) && Math.abs(dx) <= 1 && Math.abs(dy) <= 1) {
          swims.push([id, (dy + 1) * 3 + dx + 1]);
        }
      }
      frames.push({ tick: expected.tick, poses: Object.values(expected.fishes).map(({ id, x, y, facing, cx, cy }) => [id, x, y, facing, cx, cy]), swims });
      previous = expected.fishes;
      if (frames.length === 16) break;
    }
  } finally {
    lines.close();
    source.destroy();
    gunzip.destroy();
  }
  assert(initial && frames.length === 16);
  const { cells, ...data } = initial;
  data.chars = Object.fromEntries(cells.map(cell => [cell.id, cell]));
  return { data, frames };
}

async function main() {
  const functional = process.argv.includes('--mode=functional');
  const { World, CONFIG } = await import('../www/engine.js');
  const { makeFishWorld } = await import('./capacity-fish.mjs');
  const pool = ['鱼', '来', '潮', '生', '𠮷', '龘', '鬱', '🌊', '🐠', '👨‍👩‍👧‍👦', '👩‍🚀', 'e\u0301'];
  const data = makeFishWorld(World, 5006, CONFIG.width, {
    now: Date.parse('2026-11-28T19:59:59+08:00'), spacingX: 4, spacingY: 3, rows: 23,
    body: fish => Array.from({ length: 9 }, (_, i) => ({ x: i % 3, y: Math.floor(i / 3),
      ch: i === 0 ? 'o' : pool[(fish * 8 + i - 1) % pool.length], color: i % 2 ? '#8be7df' : '#ffd166' })),
  }).data;
  assert.equal(Object.keys(data.fishes).length, 5006);
  assert.equal(Object.keys(data.chars).length, 45054);
  const server = createServer(async (request, response) => {
    const route = new URL(request.url, 'http://localhost').pathname;
    if (route === '/harness') return response.setHeader('Content-Type', 'text/html; charset=utf-8').end('<!doctype html><title>WebGL2 regression tests</title>');
    if (route === '/dense-replay') {
      try { return response.setHeader('Content-Type', 'application/json').end(JSON.stringify(await denseRenderReplay())); }
      catch (error) { return response.writeHead(500).end(String(error)); }
    }
    const www = path.resolve(__dirname, '../www'), file = path.resolve(www, '.' + (route === '/' ? '/index.html' : route));
    if (!file.startsWith(www + path.sep)) return response.writeHead(404).end();
    try {
      const types = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.css': 'text/css', '.svg': 'image/svg+xml' };
      response.setHeader('Content-Type', types[path.extname(file)] || 'application/octet-stream').end(await readFile(file));
    } catch { response.writeHead(404).end(); }
  });
  let browser;
  try {
    await new Promise((resolve, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', resolve); });
    browser = await chromium.launch({ headless: true, args: ['--enable-unsafe-swiftshader'],
      ...(process.env.TIDE_TEST_BROWSER ? { executablePath: process.env.TIDE_TEST_BROWSER } : {}) });
    await verifyApp(browser);
    const page = await browser.newPage({ viewport: { width: 1920, height: 1080 }, deviceScaleFactor: 1.5 });
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.goto(`http://127.0.0.1:${server.address().port}/harness`);
    const report = await page.evaluate(async ({ payload, isCI, functional }) => {
      const data = JSON.parse(payload);
      const staticP50BudgetMs = isCI ? 12 : 2;
      const staticP95BudgetMs = isCI ? 15 : 2;
      const totalFrames = functional ? 4 : 80, warmup = functional ? 1 : 30;
      const steadyTotal = functional ? 4 : 40, steadyWarmup = functional ? 1 : 8;
      const liveTotal = functional ? 3 : 8;
      const { World, CONFIG } = await import('/engine.js');
      const { WebGL2Renderer } = await import('/render/webgl2-renderer.js');
      const { GlyphAtlasRGBA } = await import('/render/glyph-atlas-rgba.js');
      const adapter = await import('/render/view-adapter.js');
      const check = (ok, description) => { if (!ok) throw new Error(description); };
      const results = [], timings = [], dynamicTimings = [];
      const run = async (name, fn) => {
        try { const detail = await fn(); results.push({ name, pass: true, ...detail }); }
        catch (error) { results.push({ name, pass: false, error: error.message }); }
      };
      const view = { width: 320, height: 160, camera: { x: 10, y: 20 }, cell: 20, scale: 1, dpr: 1, monument: null };
      const renderer = options => new WebGL2Renderer(document.createElement('canvas'), options);
      const sample = new Uint8Array(4);
      // A synchronous read from the rendered framebuffer drains preceding draws.
      // Chromium implements WebGL finish() as a flush, so it cannot isolate frames.
      const readPixel = (gl, x = 0, y = 0) => {
        gl.readPixels(x, y, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, sample);
        return sample;
      };
      const pixel = (r, x, y) => [...readPixel(r.gl, x, r.canvas.height - 1 - y)];
      const summarize = samples => {
        check(samples.length > 0 && samples.every(Number.isFinite), 'Invalid timing samples');
        const sorted = [...samples].sort((a, b) => a - b);
        const percentile = fraction => sorted[Math.ceil(sorted.length * fraction) - 1];
        return { samples: sorted.length, p50Ms: percentile(.5), p95Ms: percentile(.95), maxMs: sorted.at(-1),
          meanMs: sorted.reduce((a, b) => a + b) / sorted.length };
      };
      const summarizeFrames = frames => Object.fromEntries(Object.keys(frames[0]).map(key => [key, summarize(frames.map(frame => frame[key]))]));
      const rendererInfo = gl => {
        const info = gl.getExtension('WEBGL_debug_renderer_info');
        const renderer = info ? gl.getParameter(info.UNMASKED_RENDERER_WEBGL) : gl.getParameter(gl.RENDERER);
        return { renderer, swiftShader: /SwiftShader/i.test(renderer) };
      };
      const observedFps = times => {
        check(times.length >= 2 && times.at(-1) > times[0], 'Invalid frame sampling window');
        return (times.length - 1) * 1000 / (times.at(-1) - times[0]);
      };
      const noError = gl => check(gl.getError() === gl.NO_ERROR, 'WebGL2 reported an error');
      const solidCanvas = () => {
        // Real texture upload and filtering, with deterministic, edge-to-edge
        // colored glyph coverage to expose even one pixel of neighboring slots.
        const c = document.createElement('canvas'), ctx = c.getContext('2d');
        ctx.fillText = () => ctx.fillRect(0, 0, c.width, c.height);
        return c;
      };
      await run('6000x606 panoramic image uses a CPU canvas regardless of the active backend', async () => {
        const { SeaRenderHost } = await import('/render/index.js');
        const world = new World(Date.now(), 'snapshot-regression', { populate: false, ambient: false });
        const input = document.createElement('canvas'); document.body.append(input);
        const host = new SeaRenderHost(input);
        try {
          check(host.backend === 'webgl2', 'Snapshot fixture did not initialize WebGL2');
          await host.setMode('3d');
          const image = new Image(); image.src = host.snapshot(world); await image.decode();
          check(image.naturalWidth === 6000 && image.naturalHeight === 606, 'Wrong WebGL host panorama dimensions');
          host.fallbackToCpu('test'); await host.setMode('3d');
          image.src = await host.snapshotAsync(world); await image.decode();
          check(image.naturalWidth === 6000 && image.naturalHeight === 606, 'Wrong CPU host panorama dimensions');
        } finally { host.dispose(); input.remove(); }
      });
      await run('Hanzi, supplementary, combining and ZWJ glyphs render colored pixels', () => {
        const r = renderer();
        try {
          const chars = ['鱼', '𠮷', 'e\u0301', '👨‍👩‍👧‍👦', '👩‍🚀'];
          r.draw({ ...view, cell: 40, camera: { x: 4, y: 20 }, sceneCells: chars.map((ch, i) => ({ id: i, entity: 's', x: i + 1, y: 19, ch, color: '#ff643c' })) });
          for (let i = 0; i < chars.length; i++) {
            const pixels = new Uint8Array(40 * 40 * 4);
            r.gl.readPixels(40 + i * 40, 80, 40, 40, r.gl.RGBA, r.gl.UNSIGNED_BYTE, pixels);
            check(pixels.some((v, n) => n % 4 === 0 && v > 100 && (v > pixels[n + 1] + 15 || pixels[n + 1] > 130)), `No colored pixels for ${chars[i]}`);
          }
          noError(r.gl);
        } finally { r.dispose(); }
      });
      await run('atlas repartition and adjacent slots have zero linear-filter bleed', () => {
        const canvas = document.createElement('canvas'); canvas.width = canvas.height = 1;
        const gl = canvas.getContext('webgl2');
        const atlas = new GlyphAtlasRGBA(gl, { pageSize: 128, maxPages: 1, createCanvas: solidCanvas });
        const program = gl.createProgram(), shaders = [];
        try {
          for (const [type, source] of [[gl.VERTEX_SHADER, '#version 300 es\nvoid main(){gl_Position=vec4(float(gl_VertexID==1)*4.-1.,float(gl_VertexID==2)*4.-1.,0.,1.);}'],
            [gl.FRAGMENT_SHADER, '#version 300 es\nprecision highp float;uniform sampler2D atlas;uniform vec2 uv;out vec4 color;void main(){color=texture(atlas,uv);}']]) {
            const shader = gl.createShader(type); shaders.push(shader); gl.shaderSource(shader, source); gl.compileShader(shader);
            check(gl.getShaderParameter(shader, gl.COMPILE_STATUS), gl.getShaderInfoLog(shader)); gl.attachShader(program, shader);
          }
          gl.linkProgram(program); check(gl.getProgramParameter(program, gl.LINK_STATUS), gl.getProgramInfoLog(program)); gl.useProgram(program);
          atlas.beginFrame(); atlas.acquire('old', '#0000ff', 20); atlas.beginFrame();
          const green = atlas.acquire('green', '#00ff00', 32), red = atlas.acquire('red', '#ff0000', 32);
          check(green.slotSize > 32 && red.u0 > green.u0, 'Expected adjacent repartitioned slots');
          gl.viewport(0, 0, 1, 1); gl.activeTexture(gl.TEXTURE0); gl.bindTexture(gl.TEXTURE_2D, atlas.pages[0].texture);
          const p = new Uint8Array(4);
          for (const [entry, u, rgb] of [[green, green.u1, [0, 255, 0]], [red, red.u0, [255, 0, 0]]]) {
            gl.uniform2f(gl.getUniformLocation(program, 'uv'), u, (entry.v0 + entry.v1) / 2);
            gl.drawArrays(gl.TRIANGLES, 0, 3); gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, p);
            check(rgb.every((v, i) => Math.abs(v - p[i]) <= 1), `Adjacent slot bleed: ${p}`);
          }
          noError(gl);
        } finally { atlas.dispose(); gl.useProgram(null); gl.deleteProgram(program); shaders.forEach(s => gl.deleteShader(s)); }
      });
      await run('observed border overlays its glyph and preview fill overlays scene', () => {
        const r = renderer({ atlas: { createCanvas: solidCanvas } });
        try {
          r.draw(view);
          const background = pixel(r, 170, 90);
          const base = { ...view, observedFish: 'f', fishes: [{ id: 'f', x: 8, y: 20, facing: 1,
            cells: [{ id: 'f0', x: 0, y: 0, ch: '鱼', color: '#000000' }] }],
            sceneCells: [{ id: 's0', entity: 's', x: 10, y: 20, ch: '景', color: '#ff0000' }] };
          r.draw(base);
          const edge = pixel(r, 120, 90), inside = pixel(r, 130, 90), scene = pixel(r, 170, 90);
          check(edge[1] > inside[1] + 50, `Observed border hidden: ${edge} vs ${inside}`);
          r.draw({ ...base, preview: { x: 10, y: 20, ch: ' ', color: '#ffffff' } });
          const covered = pixel(r, 170, 90);
          check(covered[1] > scene[1] + 10, `Preview fill did not cover scene: ${covered} vs ${scene}`);
          r.draw({ ...base, preview: { x: 10, y: 20, ch: '预', color: '#0000ff' } });
          const over = pixel(r, 170, 90); check(over[2] > covered[2] + 100, `Preview glyph hidden: ${over}`);
          r.draw(view);
          check(pixel(r, 170, 90).every((v, i) => v === background[i]), 'Opaque background did not replace a previously painted glyph');
          // A partially visible first or last band must cover the previous
          // framebuffer just as completely as a full-screen opaque base.
          const gl = r.gl;
          for (const y of [-25, -.375, 7.625, 35]) {
            const state = { ...view, width: 83, height: 65, dpr: 1.5, cell: 7.5, worldDepth: 7, camera: { x: 10, y } };
            r.resize(state);
            const drawOver = (red, green, blue) => {
              gl.clearColor(red, green, blue, 1);
              gl.clear(gl.COLOR_BUFFER_BIT);
              r.draw(state);
              const pixels = new Uint8Array(gl.drawingBufferWidth * gl.drawingBufferHeight * 4);
              gl.readPixels(0, 0, gl.drawingBufferWidth, gl.drawingBufferHeight, gl.RGBA, gl.UNSIGNED_BYTE, pixels);
              return pixels;
            };
            const reference = drawOver(4 / 255, 18 / 255, 31 / 255);
            check(drawOver(1, 0, 1).every((v, i) => v === reference[i]), `Background left an uncovered pixel at y=${y}`);
          }
          noError(r.gl);
        } finally { r.dispose(); }
      });
      await run('eight atlas pages interleave in one glyph draw and sample the correct texture', () => {
        const r = renderer({ atlas: { pageSize: 32, maxPages: 8, createCanvas: solidCanvas } });
        try {
          const colors = ['#ff0000', '#00ff00', '#0000ff', '#ffff00', '#00ffff', '#ff00ff', '#ffffff', '#b34567'];
          const order = [...Array.from({ length: 8 }, (_, i) => i), ...Array.from({ length: 8 }, (_, i) => 7 - i)];
          const sceneCells = order.map((i, index) => ({ id: index, entity: 's', x: 2 + index, y: 18, ch: String(i), color: colors[i] }));
          r.draw(view);
          const backgrounds = sceneCells.map((_, i) => pixel(r, i * 20 + 10, 50));
          r.draw({ ...view, sceneCells });
          check(r.stats().atlas.pages === 8 && r.stats().glyphs === 16, JSON.stringify(r.stats()));
          check(r.stats().drawCalls === 2, `Expected one rect and one glyph draw: ${JSON.stringify(r.stats())}`);
          for (let i = 0; i < order.length; i++) {
            const rgb = colors[order[i]].slice(1).match(/../g).map(c => parseInt(c, 16));
            const actual = pixel(r, i * 20 + 10, 50);
            check(rgb.every((value, j) => Math.abs(value * .85 + backgrounds[i][j] * .15 - actual[j]) <= 2), `Incorrect atlas page at glyph ${i}: ${actual}`);
          }
          noError(r.gl);
          return { pages: r.stats().atlas.pages, glyphs: r.stats().glyphs, drawCalls: r.stats().drawCalls };
        } finally { r.dispose(); }
      });
      await run('hand-built snapshots require an explicit live target validator', () => {
        const r = renderer();
        try {
          r.draw({ ...view, fishes: [{ id: 'f', x: 10, y: 20, facing: 1, cells: [{ id: 'a', x: 0, y: 0, ch: '鱼' }] }] }, 10);
          let error;
          try { r.hit(165, 85); } catch (caught) { error = caught; }
          check(error instanceof TypeError && error.message === 'WebGL2Renderer.hit requires a live validate function', 'A missing live validator should throw TypeError');
          check(r.hit(165, 85, { validate: () => true })?.id === 'f', 'Explicit live validator rejected');
          r.draw({ ...view, validateTarget: () => true }, 11);
          error = undefined;
          try { r.hit(165, 85); } catch (caught) { error = caught; }
          check(error instanceof TypeError, 'Snapshot validator must be ignored');
          error = undefined;
          try { r.setTargetValidator(true); } catch (caught) { error = caught; }
          check(error instanceof TypeError, 'Invalid bound validator should throw TypeError');
          noError(r.gl);
        } finally { r.dispose(); }
      });
      await run('historical 2fps hit rejects dead, reassigned and deleted entities between draws', () => {
        const r = renderer();
        try {
          const worldData = {
            tick: 1000,
            terrain: { depths: new Uint8Array(1000).fill(90) },
            fishes: Object.fromEntries(['survivor', 'old', 'dead'].map(id => [id, { id, x: 10, y: 20, facing: 1 }])),
            scenes: { scene: { id: 'scene', x: 10, y: 20 } },
            chars: Object.fromEntries(['survivor', 'old', 'dead', 'scene'].map(id => [id, { id, entity: id, kind: id === 'scene' ? 'scene' : 'fish', x: 0, y: 0, ch: '鱼', color: '#fff' }])),
            rocks: { rock: { id: 'rock', x: 10, y: 20 } },
          };
          const validate = adapter.createLiveTargetValidator(worldData, () => 1000);
          r.draw(structuredClone(adapter.extractViewSnapshot(worldData, view)), 10);
          check(r.hit(165, 85, { at: 10, validate })?.id === 'dead', 'Explicit live validator rejected');
          r.setTargetValidator(validate);
          check(r.hit(165, 85, { at: 10 })?.id === 'dead', 'Initial hit wrong');
          delete worldData.fishes.dead;
          check(r.hit(165, 85, { at: 110 })?.id === 'old', 'Dead fish remained clickable before redraw');
          worldData.fishes.new = { id: 'new', x: 11, y: 20, facing: 1 };
          worldData.chars.old.entity = 'new';
          check(r.hit(165, 85, { at: 210 })?.id === 'survivor', 'Reassigned fish cell remained clickable before redraw');
          check(r.hit(165, 85, { at: 210, validate: target => target.kind !== 'fish' })?.id === 'scene', 'Caller validation ignored');
          delete worldData.fishes.survivor;
          check(r.hit(165, 85, { at: 310 })?.id === 'scene', 'Hit did not fall through to scene');
          delete worldData.scenes.scene;
          check(r.hit(165, 85, { at: 410 })?.id === 'rock', 'Deleted scene remained clickable before redraw');
          delete worldData.rocks.rock;
          check(r.hit(165, 85, { at: 509 }) === null, 'Removed ecosystem target remained clickable before redraw');
          r.draw(adapter.extractViewSnapshot(worldData, view), 510);
          check(r.hit(165, 85, { at: 10 }) === null, 'Historical hit ignored current live state');
          noError(r.gl);
        } finally { r.dispose(); }
      });
      await run('5006 unique visible glyphs in one frame allocate and recycle real atlas pages', () => {
        const r = renderer({ atlas: { pageSize: 1024, maxPages: 8 } });
        let destroyed = false;
        try {
          const state = { ...view, width: 1920, height: 1080, cell: 18, dpr: 1.5, camera: { x: 60, y: 30 } };
          const columns = 106, count = 5006;
          const sceneCells = Array.from({ length: count }, (_, i) => ({ id: String(i), entity: 'stress',
            x: 7 + i % columns, y: 1 + Math.floor(i / columns), ch: String.fromCodePoint(0x4e00 + i),
            color: '#' + (0xc00000 + i * 31).toString(16).padStart(6, '0') }));
          check(new Set(sceneCells.map(c => `${c.ch}:${c.color}`)).size === count, 'Fixture styles are not unique');
          check(sceneCells.every(c => {
            const x = (c.x - state.camera.x) * state.cell + state.width / 2;
            const y = (c.y - state.camera.y) * state.cell + state.height / 2;
            return x >= 0 && y >= 0 && x + state.cell <= state.width && y + state.cell <= state.height;
          }), 'Fixture glyphs are not simultaneously visible');
          r.draw(state);
          const { gl } = r, w = r.canvas.width, h = r.canvas.height;
          const before = new Uint8Array(w * h * 4), after = new Uint8Array(before.length);
          gl.readPixels(0, 0, w, h, gl.RGBA, gl.UNSIGNED_BYTE, before);
          const start = performance.now();
          r.draw({ ...state, sceneCells });
          const submitted = performance.now();
          readPixel(gl);
          const completed = performance.now();
          const stats = r.stats();
          check(stats.glyphs === count, `Not all unique glyphs submitted: ${JSON.stringify(stats)}`);
          check(stats.atlas.pages === 8 && stats.atlas.flushes > 0 && stats.atlas.evictions > 0, `No mid-frame recycle: ${JSON.stringify(stats)}`);
          gl.readPixels(0, 0, w, h, gl.RGBA, gl.UNSIGNED_BYTE, after);
          let changedPixels = 0;
          for (let i = 0; i < after.length; i += 4) if (after[i] !== before[i] || after[i + 1] !== before[i + 1] || after[i + 2] !== before[i + 2]) changedPixels++;
          let paintedCells = 0;
          for (const c of sceneCells) {
            const left = Math.round(((c.x - state.camera.x) * state.cell + state.width / 2) * state.dpr);
            const top = Math.round(((c.y - state.camera.y) * state.cell + state.height / 2) * state.dpr);
            const size = state.cell * state.dpr;
            let painted = false;
            for (let y = top; y < top + size && !painted; y++) for (let x = left; x < left + size; x++) {
              const i = ((h - 1 - y) * w + x) * 4;
              if (after[i] !== before[i] || after[i + 1] !== before[i + 1] || after[i + 2] !== before[i + 2]) { painted = true; break; }
            }
            if (painted) paintedCells++;
          }
          check(changedPixels > count && paintedCells === count, `Missing visible pixels: ${paintedCells}/${count} cells, ${changedPixels} pixels`);
          noError(gl);
          const textures = r.atlas.pages.map(p => p.texture);
          const batches = [r.rects, r.glyphs].map(b => ({ program: b.program, buffer: b.buffer, vao: b.vao }));
          r.dispose(); destroyed = true;
          check(textures.every(texture => !gl.isTexture(texture)) && batches.every(b => !gl.isProgram(b.program) && !gl.isBuffer(b.buffer) && !gl.isVertexArray(b.vao)), 'GPU resources survived dispose');
          check(r.stats().atlas.pages === 0 && r.stats().atlas.entries === 0 && r.stats().frames === 0, 'Renderer retained disposed atlas or hit frames');
          noError(gl);
          return { uniqueVisibleGlyphs: count, paintedCells, changedPixels, ...stats, ...rendererInfo(gl),
            submitMs: submitted - start, gpuCompletedMs: completed - start, finishWaitMs: completed - submitted, disposed: true };
        } finally { if (!destroyed) r.dispose(); }
      });
      for (const [dpr, scale] of [[1.5, 1], [1.5, .4], [2, .4]]) {
        await run(`5006 fish at DPR ${dpr}, zoom ${scale}`, async () => {
          const cache = new adapter.ViewSnapshotCache(), r = renderer();
          try {
            const state = { width: 1920, height: 1080, camera: { x: 60, y: 24 }, cell: 18, dpr, scale };
            const samples = [], finishWait = [], frameTimes = [], calls = [];
            for (let i = 0; i < totalFrames; i++) {
              // Measure the synchronous CPU work of a normal frame, without
              // turning consecutive draw calls into an artificial GPU backlog.
              const at = await new Promise(resolve => requestAnimationFrame(resolve));
              const t = performance.now();
              const snapshot = cache.extract(data, { ...state, now: data.tick + i * 4 }, { revision: data.tick });
              r.draw(snapshot, i * 4);
              const submitted = performance.now();
              readPixel(r.gl);
              const completed = performance.now();
              if (i >= warmup) {
                samples.push(submitted - t); finishWait.push(completed - submitted); frameTimes.push(at); calls.push(r.stats().drawCalls);
              }
            }
            const submitMs = summarize(samples);
            const timing = { fish: 5006, chars: 45054, width: 1920, height: 1080, dpr, scale, ...rendererInfo(r.gl),
              ...submitMs, submitMs, finishWaitMs: summarize(finishWait), observedFps: observedFps(frameTimes),
              maxDrawCalls: Math.max(...calls), glyphs: r.stats().glyphs, atlasPages: r.stats().atlas.pages };
            timings.push(timing); noError(r.gl);
            if (!functional) check(timing.p50Ms < staticP50BudgetMs && timing.meanMs < staticP50BudgetMs && timing.p95Ms < staticP95BudgetMs, `Frame time exceeds ${staticP50BudgetMs}/${staticP95BudgetMs} ms: ${JSON.stringify(timing)}`);
            check(timing.maxDrawCalls <= 8, `Excess draw calls: ${timing.maxDrawCalls}`);
          } finally { r.dispose(); }
        });
      }
      await run('3D water and terrain, reduced motion, jelly entities and resource reuse', () => {
        const r = renderer();
        const gl = r.gl, objects = [r.rects, r.glyphs].flatMap(b => [['Program', b.program], ['Buffer', b.buffer], ['VertexArray', b.vao]]);
        for (const kind of ['Buffer', 'Program', 'VertexArray', 'Texture', 'Shader']) {
          const create = gl['create' + kind].bind(gl);
          gl['create' + kind] = (...args) => { const object = create(...args); if (object) objects.push([kind, object]); return object; };
        }
        try {
          const v = { ...view, width: 640, height: 480, cell: 8, camera: { x: 12, y: 33 }, mode: '3d', reducedMotion: true };
          const read = () => { const b = new Uint8Array(r.canvas.width * r.canvas.height * 4); gl.readPixels(0, 0, r.canvas.width, r.canvas.height, gl.RGBA, gl.UNSIGNED_BYTE, b); return b; };
          r.draw(v, 0);
          check(r.scene3d?.terrainBuildCount === 1, '3D terrain was not constructed');
          const before = read();
          r.draw(v, 5000);
          check(read().every((value, i) => value === before[i]), 'Reduced motion changes pixels');
          const colors = new Set();
          for (let i = 0; i < before.length; i += 64) colors.add(before.slice(i, i + 3).join(','));
          check(colors.size > 100, '3D backdrop lacks color variation');
          r.draw({ ...v, reducedMotion: false }, 0);
          const animated = read();
          r.draw({ ...v, reducedMotion: false }, 5000);
          check(read().some((value, i) => value !== animated[i]), 'Water light does not animate');
          r.draw({ ...v, camera: { x: 999, y: 75 }, scale: .4 }, 0);
          check(r.scene3d.terrainBuildCount === 1, 'Terrain rebuilt during pan/zoom');
          const fishes = Array.from({ length: 620 }, (_, i) => ({ id: String(i), x: -25 + i % 62, y: 10 + Math.floor(i / 62), facing: 1,
            cells: [{ id: 'cell' + i, x: 0, y: 0, ch: '鱼', color: '#' + (0x280000 + i * 9973).toString(16).padStart(6, '0') }] }));
          fishes.push({ id: 'linked', x: 12, y: 33, facing: 1, cells: [{ id: 'a', x: 0, y: 0, ch: 'o', color: '#ff6622' }, { id: 'b', x: 1, y: 0, ch: '鱼', color: '#ff6622' }] });
          const entities = { ...v, fishes, observedFish: 'linked',
            sceneCells: [{ id: 'scene', entity: 's', x: 15, y: 33, ch: '👩‍🚀', color: '#ff6633' }],
            seaweedCells: [{ x: 16, y: 33, ch: '草', color: '#00ff00' }],
            monument: { x: 17, y: 33, w: 1, h: 1, rows: ['𠮷'] },
            preview: { x: 18, y: 33, kind: 'fishPreview', ch: '鱼', color: '#ffcc00' } };
          r.draw(structuredClone(entities), 0);
          const stillEntities = read();
          r.draw(entities, 5000);
          check(read().every((value, i) => value === stillEntities[i]), 'Reduced motion changes jelly or scenery pixels');
          check(r.hit(324, 244, { validate: () => true })?.id === 'linked', '3D fish hit wrong');
          check(r.hit(348, 244, { validate: () => true })?.id === 's', '3D scenery hit wrong');
          const distinct = new Set(fishes.slice(0, 620).map(f => {
            const dx = ((f.x - v.camera.x + 500) % 1000 + 1000) % 1000 - 500;
            return pixel(r, Math.round(320 + dx * 8 + 2), Math.round(240 + (f.y - 33) * 8 + 2)).slice(0, 3).join(',');
          }));
          check(distinct.size > 200, 'Jelly colors collapsed into a fallback');
          r.draw({ ...entities, preview: { ...entities.preview, kind: 'beadPreview' } }, 5000);
          const scene = r.scene3d, entities3d = r.entities3d;
          gl.enable(gl.SCISSOR_TEST); gl.scissor(2, 3, 40, 50);
          scene.drawWaterLight(adapter.normalizeViewSnapshot(v), 1000);
          check(gl.isEnabled(gl.SCISSOR_TEST) && [...gl.getParameter(gl.SCISSOR_BOX)].join(',') === '2,3,40,50', 'Water pass leaked scissor state');
          gl.disable(gl.SCISSOR_TEST);
          gl.activeTexture(gl.TEXTURE3);
          r.draw(entities, 0);
          check(gl.getParameter(gl.ACTIVE_TEXTURE) === gl.TEXTURE3, '3D renderer leaked active texture state');
          gl.activeTexture(gl.TEXTURE0);
          r.draw({ ...v, mode: '2d' }); // warm both modes
          const allocations = objects.length;
          for (let i = 0; i < 20; i++) r.draw({ ...v, mode: i % 2 ? '3d' : '2d' }, i * 16);
          check(r.scene3d === scene && r.entities3d === entities3d && objects.length === allocations, 'Mode toggle recreated GPU resources');
          noError(gl);
          r.dispose(); r.dispose();
          check(objects.every(([kind, object]) => !gl['is' + kind](object)), '3D GPU resources leaked');
          noError(gl);
          return { colors: colors.size, distinctJellyColors: distinct.size, resources: objects.length };
        } finally { r.dispose(); }
      });
      await run('5006 fish 3D interpolated submission at 1080p and DPR 1.5', async () => {
        const r = renderer(), cache = new adapter.ViewSnapshotCache();
        try {
          const state = { width: 1920, height: 1080, camera: { x: 60, y: 24 }, cell: 18, dpr: 1.5, scale: .4, mode: '3d' };
          const swims = new Map(Object.keys(data.fishes).map(id => [id, 5]));
          const submit = [], finish = [], frameTimes = [], calls = [];
          for (let i = 0; i < totalFrames; i++) {
            const at = await new Promise(resolve => requestAnimationFrame(resolve));
            const snapshot = cache.extract(data, { ...state, swims, swimProgress: i / totalFrames, revision: data.tick, now: data.tick + i * 16 });
            const start = performance.now();
            r.draw(snapshot, i * 16);
            const submitted = performance.now();
            readPixel(r.gl);
            if (i >= warmup) { submit.push(submitted - start); finish.push(performance.now() - start); frameTimes.push(at); calls.push(r.stats().drawCalls); }
          }
          const timing = { fish: 5006, width: 1920, height: 1080, dpr: 1.5, scale: .4, ...rendererInfo(r.gl),
            submitMs: summarize(submit), gpuCompletedMs: summarize(finish),
            finishWaitMs: summarize(finish.map((ms, i) => ms - submit[i])), observedFps: observedFps(frameTimes),
            maxDrawCalls: Math.max(...calls), glyphs: r.stats().glyphs };
          noError(r.gl);
          check(r.scene3d?.terrainBuildCount === 1, '3D scene was not retained');
          if (!functional) check(timing.submitMs.p50Ms < staticP50BudgetMs && timing.submitMs.p95Ms < staticP95BudgetMs, JSON.stringify(timing));
          return timing;
        } finally { r.dispose(); }
      });
      // Load the larger dynamic replay only after the static latency gates.
      const response = await fetch('/dense-replay');
      check(response.ok, 'Dense historical replay could not be loaded');
      const replay = await response.json();
      for (const dpr of [1.5, 2]) {
        await run(`5006 fish dynamic interpolation and historical pose/revision rebuild at DPR ${dpr}`, async () => {
          const world = new World(replay.data.tick, Object.keys(replay.data.roots)[0], { populate: false });
          world.data = structuredClone(replay.data);
          const cache = new adapter.ViewSnapshotCache(), r = renderer();
          try {
            const state = { width: 1920, height: 1080, camera: { x: 60, y: 24 }, cell: 18, dpr, scale: .4 };
            let revision = 0, swims = new Map();
            const step = () => {
              const frame = replay.frames[revision++];
              check(frame.tick === world.data.tick + CONFIG.step, 'Replay tick did not advance');
              world.data.tick = frame.tick;
              for (const [id, x, y, facing, cx, cy] of frame.poses) Object.assign(world.data.fishes[id], { x, y, facing, cx, cy });
              return frame.swims;
            };
            const swimMap = rows => new Map(rows);
            const extract = progress => cache.extract(world.data, { ...state, now: world.data.tick + CONFIG.step * progress,
              revision, swims, swimProgress: progress });
            // The interpolation uses actual paths emitted by the simulation, not an artificial direction for every fish.
            for (let i = 0; i < 8 && !swims.size; i++) swims = swimMap(step());
            check(swims.size > 0, 'No real swim paths in the frozen historical replay');
            const tracked = [...swims.keys()][0];
            const oldPose = extract(0).fishes.find(f => f.id === tracked);
            const newPose = extract(1).fishes.find(f => f.id === tracked);
            check(oldPose && newPose && (oldPose.x !== newPose.x || oldPose.y !== newPose.y), 'Swim path did not interpolate a fish pose');
            const interpolated = [], liveSteps = [], steadyTimes = [], liveTimes = [], steadySwimmers = swims.size;
            const frame = async progress => {
              const at = await new Promise(resolve => requestAnimationFrame(resolve));
              const start = performance.now(), snapshot = extract(progress), rebuilt = performance.now();
              r.draw(snapshot);
              const submitted = performance.now();
              readPixel(r.gl);
              const completed = performance.now();
              return { at, snapshot, timing: { cacheExtractionMs: rebuilt - start, drawSubmitMs: submitted - rebuilt,
                frameSubmitMs: submitted - start, finishWaitMs: completed - submitted, gpuCompletedMs: completed - start } };
            };
            // Warm glyph/pose caches and GPU first, then advance progress on every measured frame.
            for (let i = 0; i < steadyTotal; i++) {
              const result = await frame((i + 1) / steadyTotal);
              if (i >= steadyWarmup) { interpolated.push(result.timing); steadyTimes.push(result.at); }
            }
            const steadyStats = r.stats();
            let previousStatics = extract(1).fishGlyphPalette;
            const liveSwimmers = [], liveGlyphs = [];
            for (let i = 0; i < liveTotal; i++) {
              liveTimes.push(await new Promise(resolve => requestAnimationFrame(resolve)));
              const start = performance.now(), buckets = step(), stepped = performance.now();
              swims = swimMap(buckets);
              const rebuildStart = performance.now(), snapshot = extract(.5), rebuilt = performance.now();
              r.draw(snapshot);
              const submitted = performance.now();
              readPixel(r.gl);
              const completed = performance.now();
              check(previousStatics !== snapshot.fishGlyphPalette, 'Simulation revision reused stale static structures');
              previousStatics = snapshot.fishGlyphPalette;
              liveSwimmers.push(swims.size); liveGlyphs.push(r.stats().glyphs);
              liveSteps.push({ poseReplayApplyMs: stepped - start, swimMapPreparationMs: rebuildStart - stepped,
                revisionRebuildMs: rebuilt - rebuildStart, drawSubmitMs: submitted - rebuilt,
                frameSubmitMs: submitted - rebuildStart, finishWaitMs: completed - submitted,
                gpuCompletedMs: completed - rebuildStart, totalReplayToGpuCompletedMs: completed - start });
            }
            check(liveSwimmers.some(count => count > 0), 'Live simulation frames did not contain real swim paths');
            check(Object.keys(world.data.fishes).length === 5006, 'Fish count changed during the benchmark');
            noError(r.gl);
            const timing = { fish: Object.keys(world.data.fishes).length, initialChars: Object.keys(replay.data.chars).length,
              finalChars: Object.keys(world.data.chars).length, ...state, ...rendererInfo(r.gl),
              steadyInterpolated: { swimPaths: steadySwimmers, visibleGlyphs: steadyStats.glyphs, drawCalls: steadyStats.drawCalls,
                observedFps: observedFps(steadyTimes), ...summarizeFrames(interpolated) },
              poseReplayFrames: { revisions: revision, swimPaths: liveSwimmers, visibleGlyphs: liveGlyphs,
                observedFps: observedFps(liveTimes), ...summarizeFrames(liveSteps) } };
            dynamicTimings.push(timing);
          } finally { r.dispose(); }
        });
      }
      return { mode: functional ? 'functional' : 'full',
        measurement: 'Static 2D submitMs includes extraction and draw submission. 3D submitMs measures draw submission. finishWaitMs includes waiting for the rendered framebuffer and synchronously reading one pixel. gpuCompletedMs is elapsed time through that readback. Dynamic frames also report pose replay, swim map preparation and revision rebuild. observedFps measures requestAnimationFrame sampling cadence. Go step timing is measured separately. No metric includes compositor presentation.',
        results, timings, dynamicTimings };
    }, { payload: JSON.stringify(data), isCI: Boolean(process.env.CI), functional });
    console.log(JSON.stringify(report, null, 2));
    assert.deepEqual(errors, []);
    const failures = report.results.filter(result => !result.pass);
    if (failures.length) assert.fail(failures.map(result => `${result.name} — ${result.error}`).join('\n'));
    console.log('PASS: Chromium WebGL2 glyph, bleed, draw order, multi-page, hit and frame-time verification');
  } finally {
    await browser?.close();
    server.closeAllConnections();
    await new Promise(resolve => server.close(resolve));
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });

