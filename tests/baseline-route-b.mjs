import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { resolve } from 'node:path';
import { performance } from 'node:perf_hooks';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { parseArgs } from 'node:util';
import { gzipSync } from 'node:zlib';

const { values } = parseArgs({
  options: {
    checkpoint: { type: 'string' },
    'repo-root': { type: 'string' },
    fish: { type: 'string' },
    steps: { type: 'string' },
    warmup: { type: 'string' },
    quick: { type: 'boolean', default: false },
    help: { type: 'boolean', default: false }
  }
});

if (values.help) {
  console.log('用法：node tests/baseline-route-b.mjs [--repo-root=源码目录] [--quick] [--fish=5006 | --checkpoint=备份.json] [--steps=12] [--warmup=4]');
  process.exit(0);
}

const quick = values.quick;
const fishCount = Number(values.fish ?? (quick ? 2000 : 5006));
const steps = Number(values.steps ?? (quick ? 8 : 20));
const warmup = Number(values.warmup ?? (quick ? 3 : 6));
assert(Number.isSafeInteger(fishCount) && fishCount > 0 && fishCount <= 5500, '--fish 必须在 1..5500 之间');
assert(Number.isSafeInteger(steps) && steps > 0, '--steps 必须为正整数');
assert(Number.isSafeInteger(warmup) && warmup >= 0, '--warmup 必须为非负整数');

const repoRoot = resolve(values['repo-root'] ?? fileURLToPath(new URL('..', import.meta.url)));
const wwwDir = resolve(repoRoot, 'www');
const sha = (() => {
  try {
    return execFileSync('git', ['rev-parse', 'HEAD'], { cwd: repoRoot, encoding: 'utf8' }).trim();
  } catch {
    return 'unknown';
  }
})();
const gitDirty = execFileSync('git', ['status', '--porcelain'], { cwd: repoRoot, encoding: 'utf8' }).trim().length > 0;

function stats(samples) {
  const sorted = [...samples].sort((a, b) => a - b);
  const at = p => {
    if (!sorted.length) return 0;
    const idx = Math.min(sorted.length - 1, Math.max(0, Math.ceil(sorted.length * p) - 1));
    return Math.round(sorted[idx] * 100) / 100;
  };
  return {
    samples: sorted.length,
    p50Ms: at(0.5),
    p95Ms: at(0.95),
    p99Ms: at(0.99),
    maxMs: at(1)
  };
}

let checkpoint = null;
if (values.checkpoint) {
  const raw = JSON.parse(await readFile(values.checkpoint, 'utf8'));
  const world = raw.checkpoint?.world ?? raw.world ?? raw;
  assert(world?.protocol === 1 && Number.isFinite(world.tick) && world.fishes && world.chars, '备份文件格式无效');
  const archiveChunks = Object.fromEntries(Object.keys(world.archives?.chunks || {}).map(id => [id, raw.archiveChunks?.[id]]));
  checkpoint = { world, archiveChunks, lastOnlineAt: raw.checkpoint?.lastOnlineAt ?? raw.lastOnlineAt ?? world.tick };
}

// Segment 1 & 2 (Node direct engine + hour-crossing + broadcast delta encode/gzip)
const { World, CONFIG } = await import(pathToFileURL(resolve(wwwDir, 'engine.js')));
const { WorldBroadcast } = await import(pathToFileURL(resolve(wwwDir, 'world-broadcast.js')));
const { ArchiveStore } = await import(pathToFileURL(resolve(wwwDir, 'archive.js')));
const { restoreCheckpoint } = await import(pathToFileURL(resolve(wwwDir, 'lifecycle.js')));
const { loadReplicaArchives } = await import(pathToFileURL(resolve(wwwDir, 'replica.js')));
const { makeFishWorld } = await import(new URL('./capacity-fish.mjs', import.meta.url));

const glyphPool = ['鱼', '来', '潮', '生', '𠮷', '龘', '鬱', '🌊', '🐠', '👨‍👩‍👧‍👦', '👩‍🚀', 'e\u0301'];
function buildSyntheticWorld(count, startAt) {
  // Keep the same compact body footprint, with an eye and rotated glyphs
  // across fish so all twelve glyphs participate in the default benchmark.
  const body = fish => Array.from({ length: 9 }, (_, i) => ({
    x: i % 3,
    y: Math.floor(i / 3),
    ch: i === 0 ? 'o' : glyphPool[(fish * 8 + i - 1) % glyphPool.length],
    color: i % 2 ? '#8be7df' : '#ffd166'
  }));
  // Position startAt 2 steps before an exact Shanghai hour boundary to capture crossing-hour cost.
  const world = makeFishWorld(World, count, CONFIG.width, {
    now: startAt,
    body,
    spacingX: 4,
    spacingY: 3,
    rows: 23,
    mixedGenders: true
  });
  return world;
}

const initial = checkpoint ?? { world: buildSyntheticWorld(fishCount, Date.parse('2026-11-28T19:59:59+08:00')).data, archiveChunks: {} };
const browserInitial = structuredClone(initial);
const archives = new ArchiveStore();
await loadReplicaArchives(initial.world, archives, id => initial.archiveChunks[id]);
const simWorld = restoreCheckpoint(initial, initial.world.tick).world;
simWorld.attachArchives(archives);
const initialFish = Object.keys(simWorld.data.fishes).length;
const initialChars = Object.keys(simWorld.data.chars).length;
const initialGlyphs = [...new Set(Object.values(simWorld.data.chars).filter(c => c.kind === 'fish').map(c => c.ch))].sort();

const directSimMs = [];
let hourStepMs = null;
let tick = simWorld.data.tick;
for (let i = 0; i < warmup + steps; i++) {
  tick += CONFIG.step;
  const beforeHour = Math.floor((tick - CONFIG.step) / 3600000);
  const afterHour = Math.floor(tick / 3600000);
  const t0 = performance.now();
  simWorld.step(tick);
  const dt = performance.now() - t0;
  if (afterHour > beforeHour && hourStepMs === null) hourStepMs = Math.round(dt * 100) / 100;
  if (i >= warmup) directSimMs.push(dt);
}

const broadcaster = new WorldBroadcast();
const mockNetwork = { live: () => [1], broadcast: (_kind, body) => body };
const tBase0 = performance.now();
const fullPayload = await broadcaster.send(mockNetwork, simWorld.data, tick);
const fullJson = JSON.stringify(fullPayload);
const fullGzip = gzipSync(Buffer.from(fullJson));
const fullEncodeMs = Math.round((performance.now() - tBase0) * 100) / 100;

tick += CONFIG.step;
simWorld.step(tick);
const tDelta0 = performance.now();
const deltaPayload = await broadcaster.send(mockNetwork, simWorld.data, tick);
const deltaJson = JSON.stringify(deltaPayload);
const deltaGzip = gzipSync(Buffer.from(deltaJson));
const deltaEncodeMs = Math.round((performance.now() - tDelta0) * 100) / 100;

// Segment 3 & 4 (Playwright Chromium: Worker sim + CPU Canvas draw + rAF intervals, not confirmed compositor presentation).
const require = createRequire(import.meta.url);
const { chromium } = require(process.env.TIDE_TEST_MODULES ? resolve(process.env.TIDE_TEST_MODULES, 'playwright') : 'playwright');

const server = createServer(async (req, res) => {
  if (req.url === '/') {
    res.setHeader('content-type', 'text/html; charset=utf-8').end(
      '<!doctype html><meta charset="utf-8"><title>baseline</title><body style="margin:0;background:#071923"><canvas id="c" style="width:100vw;height:100vh;display:block"></canvas></body>'
    );
    return;
  }
  const asset = /^\/(?:[a-z0-9-]+\/)*[a-z0-9-]+\.js$/.test(req.url) ? resolve(wwwDir, req.url.slice(1)) : null;
  if (!asset) {
    res.writeHead(404).end();
    return;
  }
  try {
    res.setHeader('content-type', 'text/javascript; charset=utf-8').end(await readFile(asset));
  } catch {
    res.writeHead(404).end();
  }
});

let browser;
let browserReport;
try {
  await new Promise(done => server.listen(0, '127.0.0.1', done));
  browser = await chromium.launch({
    headless: true,
    ...(process.env.TIDE_TEST_BROWSER ? { executablePath: process.env.TIDE_TEST_BROWSER } : {})
  });
  const context = await browser.newContext({ viewport: { width: 1280, height: 720 }, deviceScaleFactor: 1.5 });
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', err => pageErrors.push(err.message));
  await page.goto(`http://127.0.0.1:${server.address().port}/`);

  browserReport = await page.evaluate(async ({ initial, steps, warmup }) => {
    const { CONFIG } = await import('/engine.js');
    const { SimulationClient } = await import('/simulation-client.js');
    const { Renderer } = await import('/renderer.js');
    const { Scene3D } = await import('/scene-3d.js');
    const { restoreCheckpoint } = await import('/lifecycle.js');
    const { ArchiveStore } = await import('/archive.js');
    const { loadReplicaArchives } = await import('/replica.js');
    const archives = new ArchiveStore();
    await loadReplicaArchives(initial.world, archives, id => initial.archiveChunks[id]);
    const world = restoreCheckpoint(initial, initial.world.tick).world;
    world.attachArchives(archives);
    const fish = Object.keys(world.data.fishes).length;
    const chars = Object.keys(world.data.chars).length;
    const glyphs = [...new Set(Object.values(world.data.chars).filter(c => c.kind === 'fish').map(c => c.ch))].sort();

    const sim = new SimulationClient();
    const workerSteps = [];
    let tick = world.data.tick;
    for (let i = 0; i < warmup + steps; i++) {
      tick += CONFIG.step;
      const t0 = performance.now();
      await sim.advance(world, tick);
      const dt = performance.now() - t0;
      if (i >= warmup) workerSteps.push(dt);
    }
    sim.close();

    const canvas = document.getElementById('c');
    const renderer = new Renderer(canvas);
    renderer.resize();
    renderer.camera = { x: 60, y: 24 };
    const draw2dMs = [];
    const frameIntervals = [];
    let previousFrame;
    const drawFrames = Math.min(10, Math.max(4, steps));
    for (let i = 0; i < drawFrames; i++) {
      const frame = await new Promise(r => requestAnimationFrame(r));
      const t0 = performance.now();
      renderer.draw(world, t0);
      const tDraw = performance.now();
      if (i >= 2) {
        draw2dMs.push(tDraw - t0);
        frameIntervals.push(frame - previousFrame);
      }
      previousFrame = frame;
    }

    renderer.scene3d = new Scene3D();
    const draw3dMs = [];
    for (let i = 0; i < Math.min(6, drawFrames); i++) {
      const t0 = performance.now();
      renderer.draw(world, t0);
      const dt = performance.now() - t0;
      if (i >= 1) draw3dMs.push(dt);
    }

    return {
      dpr: window.devicePixelRatio,
      fish, chars, glyphs,
      workerSteps,
      draw2dMs,
      draw3dMs,
      frameIntervals
    };
  }, { initial: browserInitial, steps, warmup });

  assert.equal(pageErrors.length, 0, `页面报错: ${pageErrors.join('; ')}`);
} finally {
  await browser?.close();
  server.close();
}

const report = {
  sha,
  gitDirty,
  recordedAt: new Date().toISOString(),
  mode: quick ? 'quick' : 'full',
  source: values.checkpoint ? 'checkpoint' : 'synthetic',
  fish: initialFish,
  chars: initialChars,
  glyphs: initialGlyphs,
  browserFish: browserReport.fish,
  browserChars: browserReport.chars,
  browserGlyphs: browserReport.glyphs,
  metricNotes: {
    encodeGzipOnly: 'Broadcast payload generation, JSON encoding and gzip; excludes wire transfer and IndexedDB persistence.',
    rafFrameIntervalMs: 'Frame-to-frame requestAnimationFrame intervals during 2D drawing; not compositor presentation confirmation.'
  },
  segments: {
    simDirectNode: stats(directSimMs),
    simHourCrossingMs: hourStepMs,
    simWorkerChromium: stats(browserReport.workerSteps),
    encodeGzipOnly: {
      fullJsonBytes: Buffer.byteLength(fullJson),
      fullGzipBytes: fullGzip.length,
      fullEncodeMs,
      deltaJsonBytes: Buffer.byteLength(deltaJson),
      deltaGzipBytes: deltaGzip.length,
      deltaEncodeMs
    },
    renderCpu2dDpr15: stats(browserReport.draw2dMs),
    renderCpu3dDpr15: stats(browserReport.draw3dMs),
    rafFrameIntervalMs: stats(browserReport.frameIntervals)
  }
};

console.log(JSON.stringify(report, null, 2));
