const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { once } = require('node:events');
const { readFileSync } = require('node:fs');
const { writeFile } = require('node:fs/promises');
const { createServer } = require('node:net');
const path = require('node:path');
const { setTimeout: pause } = require('node:timers/promises');
const { parseArgs } = require('node:util');
const { unpackZip, launcherName, withReleaseFixtures } = require('./release-fixtures.cjs');
const { recordDraw, fishPositionWitness, frameSummary, startTrace, readPresentations, bothDisplays, scheduledSteps, matchStepStarts, traceClockSkew, hasPaint,
  ownerFrameBatch, stepDraws, cadenceWithinBudget } = require('./browser-refresh-budget.cjs');

const { positionals, values } = parseArgs({ allowPositionals: true, options: {
  profile: { type: 'string' }, source: { type: 'string' }, seconds: { type: 'string', default: '10' },
  'full-updates': { type: 'string' }, drop: { type: 'boolean' }, 'drop-steps': { type: 'string' }, help: { type: 'boolean' },
  backup: { type: 'string' }, trace: { type: 'string' }, report: { type: 'string' }, 'refresh-budget': { type: 'boolean' }, 'commit-budget': { type: 'boolean' },
  'archive-rounds': { type: 'string', default: '0' }, 'plain-live': { type: 'string' },
  'forget-live-base': { type: 'boolean' }, 'switch-leader': { type: 'boolean' }, 'rebuild-viewport': { type: 'boolean' },
  'step-boundaries-only': { type: 'boolean' }, 'world-start': { type: 'string' },
  'headless-shell': { type: 'boolean' }, headed: { type: 'boolean' }, browsers: { type: 'string' },
  'trace-cpu': { type: 'boolean' }, 'fps-a': { type: 'string' }, 'fps-b': { type: 'string' }, mesh: { type: 'boolean' }
} });
if (values.help) {
  console.log('用法：node tests/browser-dense-peers.cjs [鱼数] [--seconds=35] [--full-updates=0|1] [--drop] [--profile=跟随端.cpuprofile]');
  console.log('默认使用仓库发行构建工具，临时构建两套启动器。也可用 TIDE_DENSE_LAUNCHER_A 和 TIDE_DENSE_LAUNCHER_B 指定两套隔离的启动器，另以 --source=对照工作区指定网页来源。');
  console.log('--drop 蓄意漏发一个已提交的半秒更新，检查后续能否继续同步。');
  console.log('--fps-a=default --fps-b=30 从两端的海景控件分别选择帧率，可取 default 或 1 至 240 的整数。');
  console.log('--mesh 使用三套独立浏览器身份，加载重叠鱼群并逐步核对鱼位，画面分别使用默认、1 和 30 帧。');
  console.log('--drop --drop-steps=3 连续漏发三步，检查下一次更新能否一起补全。');
  console.log('--backup=本地存档 使用真实存档和归档；--trace=本地跟踪文件 记录第一端呈现，第二端写入同名的 .B 文件；--report=汇总文件 保存验收数据；--refresh-budget 严格检查每次刷新不超过 20 毫秒（需 --trace）。');
  console.log('--commit-budget 各端从本地结算确认起，逐步检查 20 毫秒内的真实首次呈现（需 --trace）。');
  console.log('--archive-rounds=3 在观测期间连续生成并同步 3 个新归档包（需 --backup）。');
  console.log('--plain-live=A|B|both 模拟不支持紧凑发送的端；--forget-live-base 模拟跟随端遗失上一版本；--switch-leader 在观测后切换协调端。');
  console.log('--rebuild-viewport 用接收端旧的整表画面索引方式对照。');
  console.log('--step-boundaries-only 关闭各阶段的细分计时，保留请求、提交和呈现时间，用于对照观测开销。');
  console.log('--trace-cpu 配合 --trace 在两端记录生态线程的实际调用栈和每步的起止，用于定位慢步。');
  console.log('--world-start=含时区的日期 用同一鱼群复现指定的游戏时刻，浏览器动画、网络和性能计时照常运行。');
  console.log('默认使用完整版 Chromium 的无界面模式；--headless-shell 用精简无界面浏览器复现软件合成对照。');
  console.log('--headed 在同一块宽度至少为 2560 像素的屏幕并排打开两个窗口，记录实际画面呈现。');
  console.log('--headed --browsers=chrome,msedge 可用各自的独立临时资料打开本机浏览器。');
  process.exit(0);
}
const backup = values.backup && JSON.parse(readFileSync(values.backup, 'utf8'));
const worldStart = values['world-start'] && Date.parse(values['world-start']);
assert(worldStart === undefined || Number.isFinite(worldStart) && /(?:Z|[+-]\d{2}:\d{2})$/i.test(values['world-start']),
  '复现游戏时刻需要含时区的日期');
let clockShift = 0;
const observationNow = () => Date.now() + clockShift;
function shiftGameClock(offset) {
  const systemNow = Date.now;
  Date.now = () => systemNow() + offset;
  // Keep epoch-based probe timestamps comparable across the two processes.
  // Timers, animation frames, performance.now() and trace ticks run in real time.
  Object.defineProperty(performance, 'timeOrigin', { value: performance.timeOrigin + offset });
}
const count = backup ? Object.keys(backup.world.fishes).length : Number(positionals[0] || 120);
const seconds = Number(values.seconds);
assert(!values.mesh || (!backup && !values.drop && !values.trace && !values['switch-leader']), '--mesh 验证使用可重复生成的重叠鱼群');
assert(!values.headed || !values['headless-shell'] && !values.mesh, '--headed 用于两个独立的完整版 Chromium 窗口');
const channels = values.browsers?.split(',');
assert(!channels || values.headed && channels.length === 2 && channels.every(channel => ['chromium', 'chrome', 'msedge'].includes(channel)),
  '--browsers 需配合 --headed，并按两端顺序指定 chromium、chrome 或 msedge');
const checkRates = ['fps-a', 'fps-b'].some(key => values[key] !== undefined);
const rates = ['fps-a', 'fps-b'].map(key => {
  if (values[key] === undefined || values[key] === 'default') return null;
  const fps = Number(values[key]);
  assert(Number.isInteger(fps) && fps >= 1 && fps <= 240, key + ' 应为 default 或 1 至 240 的整数');
  return fps;
});
const expectedFull = values['full-updates'] === undefined ? undefined : Number(values['full-updates']);
const archiveRounds = Number(values['archive-rounds']);
const dropSteps = Number(values['drop-steps'] ?? 1);
assert(Number.isSafeInteger(dropSteps) && dropSteps >= 1 && dropSteps <= 3 && (!values['drop-steps'] || values.drop));
assert(positionals.length < 2 && Number.isSafeInteger(count) && count >= 2 && count <= 5500);
assert(Number.isSafeInteger(seconds) && seconds >= 6 && seconds <= 90);
assert(expectedFull === undefined || Number.isSafeInteger(expectedFull) && expectedFull >= 0);
assert(!backup || !positionals.length, '使用真实存档时，鱼数从存档读取');
const strictBudget = values['refresh-budget'] || values['commit-budget'];
assert(!strictBudget || values.trace, '严格验收需要记录浏览器呈现');
assert(!values['trace-cpu'] || values.trace, '采集生态线程调用栈需要指定 --trace');
assert(Number.isSafeInteger(archiveRounds) && archiveRounds >= 0 && archiveRounds <= seconds / 2 && (!archiveRounds || backup), '归档轮次须为非负整数，每轮至少预留两秒，写新归档需要真实存档');
assert(!values['plain-live'] || ['A', 'B', 'both'].includes(values['plain-live']), '--plain-live 应为 A、B 或 both');
assert(!values['forget-live-base'] || !values['plain-live'], '遗失基准测试需要两端支持紧凑发送');
const launchers = [process.env.TIDE_DENSE_LAUNCHER_A, process.env.TIDE_DENSE_LAUNCHER_B];
assert(!launchers.some(Boolean) || launchers.every(Boolean) && path.dirname(launchers[0]) !== path.dirname(launchers[1]), '请指定两个独立临时目录中的启动器');
assert(!values.source || launchers.every(Boolean), '--source 需要相同规则的显式启动器');
const { chromium } = require(process.env.TIDE_TEST_MODULES ? path.join(process.env.TIDE_TEST_MODULES, 'playwright') : 'playwright');
const www = values.source ? path.resolve(values.source, 'www') : path.resolve(__dirname, '../www');
const browsers = [], children = [], observed = [], errors = [];
const phaseModules = {
  '/archive.js': { compactKnown: '' },
  '/replica.js': { verifyReplica: 'args[3]?.context' },
  '/storage.js': { putMany: '' },
  '/simulation-delta.js': { expandSimulationPatch: 'args[1].values.tick' },
  '/checkpoint-pages.js': { beforeCheckpointPatch: 'args[1].values.tick', noteCheckpointChanges: 'args[1]?.values.tick' },
  '/world-broadcast.js': { captureStep: 'args[0].tick' },
  '/replica-row-delta.js': { encodeReplicaRowDelta: 'args[0].world.tick' }
};
const observeCommit = `
const reportApplied = simulationApplied;
simulationApplied = (world, patch) => {
  globalThis.denseCommitted?.(world, patch, performance.timeOrigin + performance.now());
  return reportApplied(world, patch);
};
`;
const observeReplicaPages = `
const sendLivePacket = ReplicaTransfers.prototype.sendLivePacket;
ReplicaTransfers.prototype.sendLivePacket = async function (peer, lane, body) {
  const startAt = Date.now(), start = performance.now();
  const id = await sendLivePacket.call(this, peer, lane, body);
  window.denseLiveTransfers.push({ tick: body.world.tick, fromTick: body.fromTick, compact: Boolean(body.rowBase), resent: !id, startAt,
    at: Date.now(), ms: performance.now() - start });
  return id;
};
const receivePage = ReplicaTransfers.prototype.receive;
ReplicaTransfers.prototype.receive = async function (message, peer) {
  if (message.kind === 'replicaFrame') {
    const sample = window.denseWireReceived?.get(message.id);
    if (sample) sample.verified = performance.timeOrigin + performance.now();
  }
  if (window.denseForgetArmed && (message.kind === 'replicaFrame' && message.body.rowBase ||
      message.body.kind === 'live' && message.body.index === 0 && message.body.text.split('\\n', 1)[0].includes('"rowBase":'))) {
    this.rowsReceived.delete(peer);
    window.denseForgetArmed = false;
  }
  const key = message.from + ':' + message.body.id;
  const state = this.incoming.get(key) ?? this.awaitingHead.get(key);
  const next = state?.next, end = state?.endIndex;
  try { return await receivePage.call(this, message, peer); }
  catch (error) {
    window.denseReplicaFailures.push({ kind: message.body.kind, index: message.body.index, last: message.body.last,
      next, end, error: error.message });
    throw error;
  }
};
`;
const observeFirstReplicaPage = `
const measuredPages = replicaPages;
replicaPages = function* (body, frame) {
  const pages = measuredPages(body, frame);
  const first = window.denseObserve('replicaFirstPage', pages.next, pages, [], body.world.tick);
  if (!first.done) yield first.value;
  yield* pages;
};
`;
const instrument = `
import { SimulationRows as DenseSimulationRows } from './simulation-rows.js';
const testData = { frames: [], steps: [], stepRequests: [], applied: [], sends: [], receives: [], merges: [], worldMerges: [], repairs: [], saves: [], liveBytes: [] };
const takePositionWitness = ${strictBudget ? '(' + fishPositionWitness.toString() + ')' : 'null'};
let currentPoseWitness;
if (takePositionWitness) testData.poseWitnesses = [];
const wireReceived = window.denseWireReceived = new Map(), wireSent = new Map(), wireIds = new TextDecoder();
const wireTime = () => performance.timeOrigin + performance.now();
const readWire = Network.prototype.receive;
Network.prototype.receive = function (peer, buffer) {
  if (buffer instanceof ArrayBuffer && buffer.byteLength > 44) {
    const header = new DataView(buffer), index = header.getUint32(40), total = header.getUint32(36);
    if (!index || index === total - 1) {
      const id = wireIds.decode(new Uint8Array(buffer, 0, 36));
      if (!index && (header.getUint8(44) === 2 || header.getUint8(44) === 3)) wireReceived.set(id, { first: wireTime() });
      const sample = wireReceived.get(id);
      if (sample && index === total - 1) sample.last = wireTime();
    }
  }
  return readWire.call(this, peer, buffer);
};
const stoppedSessions = [];
const workerLoads = [], activeWorkerLoad = new WeakMap();
let revisionChange;
const installedFields = new WeakMap(), originalInstall = ordered.installChecked;
const checkpointDifferences = new WeakMap(), originalOrderedReceive = ordered.receive;
ordered.receive = function (peer, body) {
  const session = this.current;
  if (session?.owner && session.cut && body?.action === 'history' && body.epoch === session.epoch) {
    const fields = Object.keys(session.cut.tableProofs || {}).filter(key => body.tableProofs?.[key] !== session.cut.tableProofs[key]);
    checkpointDifferences.set(session, { fields, exceptBondsEqual: body.exceptBonds === session.cut.exceptBonds,
      receivedBonds: !!body.bonds, ordered: !!session.expanded, at: Date.now() });
  }
  return originalOrderedReceive.call(this,peer,body);
};
ordered.installChecked = function (session, changes) {
  installedFields.set(session, Object.keys(changes));
  return originalInstall.call(this, session, changes);
};
subscribeSimulationChanges((target, patch, origin) => {
  if (patch || !ordered.current || ordered.current.executed) return;
  revisionChange = { at: Date.now(), revision: worldRevision(target), origin, stack: new Error().stack.split(String.fromCharCode(10)).slice(2,7) };
});
const originalWitness = SimulationClient.prototype.checkRetained;
SimulationClient.prototype.checkRetained = async function (world, valid) {
  if (this.hasSavedCharacters(world) || activeWorkerLoad.has(this)) return originalWitness.call(this, world, valid);
  const row = { stage: 'witness', at: Date.now(), tick: world.data.tick, oldWorker: !!this.worker,
    characters: 0, otherRows: 0, rowBatches: 0, rowMs: 0 };
  activeWorkerLoad.set(this,row); workerLoads.push(row);
  const start = performance.now();
  try { await originalWitness.call(this,world,valid); row.cached = this.savedCharacters?.size || 0; }
  finally { row.ms = Math.round(performance.now() - start); activeWorkerLoad.delete(this); }
};
const originalOpen = SimulationClient.prototype.open;
SimulationClient.prototype.open = async function (world, valid, cut, rebase) {
  const row = { at: Date.now(), tick: world.data.tick, oldWorker: !!this.worker, cached: this.savedCharacters?.size || 0,
    previousTick: this.tick, sameWorld: this.owner === world, previousRevision: this.revision, revision: worldRevision(world),
    rebased: !!rebase, orderedInputCount: ordered.current?.steps?.next?.inputs?.length,
    changedBeforeOpen: ordered.current && !ordered.current.executed ? revisionChange : undefined,
    checkpointOrderFields: ordered.current && installedFields.get(ordered.current),
    cutPages: cut?.hashes.length || 0, reused: 0, characters: 0, otherRows: 0, rowBatches: 0, rowMs: 0 };
  activeWorkerLoad.set(this,row); workerLoads.push(row);
  const start = performance.now();
  try { return row.ok = await originalOpen.call(this,world,valid,cut,rebase); }
  finally { row.ms = Math.round(performance.now() - start); activeWorkerLoad.delete(this); }
};
const originalStop = ordered.stop;
ordered.stop = function (reason, ...rest) {
  const s = this.current;
  if (s) stoppedSessions.push({ reason, at: Date.now(), base: s.base, tick: s.world.data.tick,
    ms: Math.round(performance.now() - s.began), waiting: !!s.waiting, checking: !!s.checking, cut: !!s.cut?.proof,
    history: !!s.reconciling, differences: checkpointDifferences.get(s), step: s.steps?.next?.tick, sealed: !!s.steps?.next?.sealed,
    local: !!s.localReady, remote: !!s.remoteReady, running: !!s.running, stack: new Error().stack.split(String.fromCharCode(10)).slice(2, 10) });
  return originalStop.call(this, reason, ...rest);
};
const stepRequests = new WeakMap();
let activeStepMark, markNumber = 0;
function markStep() {
  const marker = markNumber++, start = performance.now();
  if (${Boolean(values.trace)}) {
    const name = 'tide.request.' + window.densePage + '.' + marker;
    performance.mark(name);
    performance.clearMarks(name);
  }
  return { start, marker };
}
const originalAgreed = SimulationClient.prototype.advanceAgreed;
SimulationClient.prototype.advanceAgreed = function (...args) {
  activeStepMark = markStep();
  try { return originalAgreed.apply(this, args); }
  finally { activeStepMark = undefined; }
};
const originalRequest = SimulationClient.prototype.request;
SimulationClient.prototype.request = function (message) {
  const load = activeWorkerLoad.get(this);
  if (load && ['open','rows','ready','characterWitness'].includes(message.kind)) {
    const start = performance.now();
    if (message.kind === 'open') load.reused = message.characters?.filter(page => typeof page === 'number').length || 0;
    if (message.kind === 'rows') {
      load.rowBatches++;
      for (const row of message.rows) if (row[0] === 'chars') load.characters++; else load.otherRows++;
    }
    return originalRequest.call(this,message).then(result => {
      const ms = Math.round(performance.now() - start);
      if (message.kind === 'open' && message.characters && Array.isArray(result)) load.checkedById = message.characters.length - load.reused - result.length;
      if (message.kind === 'rows') load.rowMs += ms; else load[message.kind + 'Ms'] = ms;
      return result;
    });
  }
  if (message.kind !== 'step') return originalRequest.call(this, message);
  const sequence = testData.stepRequests.length;
  const { start, marker } = activeStepMark || markStep();
  const row = { sequence, marker, startAt: performance.timeOrigin + start, tick: message.base + CONFIG.step,
    ...(message.agreed && { agreed: true }) };
  stepRequests.set(message, { row, start });
  testData.stepRequests.push(row);
  const reply = originalRequest.call(this, message);
  const resolve = this.pending.resolve;
  this.pending.resolve = result => {
    row.reply = performance.now() - start;
    row.rule = result?.ruleTime;
    if (result?.workerTiming) {
      const [entered, leaving] = result.workerTiming;
      row.toWorker = entered - row.startAt;
      row.inWorker = leaving - entered;
      row.fromWorker = row.startAt + row.reply - leaving;
    }
    if (row.rule !== undefined) window.densePhases.push({ phase: 'worker.rules', context: row.tick,
      at: row.startAt + row.reply, total: row.rule, sync: row.rule });
    resolve(result);
  };
  return reply;
};
const originalCompute = SimulationClient.prototype.compute;
SimulationClient.prototype.compute = async function (target, message, ownsWorld) {
  let result, pending;
  const outer = activeStepMark;
  if (!outer && message.kind === 'step') activeStepMark = markStep();
  try { pending = originalCompute.call(this, target, message, ownsWorld); }
  finally { activeStepMark = outer; }
  try { return result = await pending; }
  finally {
    const request = stepRequests.get(message), end = performance.now();
    if (request) Object.assign(request.row, { ms: end - request.start, committed: Boolean(result && target === world) });
  }
};
const originalOnMessage = onMessage;
onMessage = async (message, peer) => {
  const start = performance.now(), at = performance.timeOrigin + start;
  const before = world.data.tick;
  let failed = false;
  try { return await originalOnMessage(message, peer); }
  catch (error) { failed = true; throw error; }
  finally {
    if (['hello', 'merge', 'world', 'archiveChunk'].includes(message.kind)) testData.receives.push({ kind: message.kind, id: message.id,
      wire: wireReceived.get(message.id),
      tick: message.body.world?.tick, delta: message.body.delta, before, after: world.data.tick,
      bundled: message.body.archivePacks ? Object.keys(message.body.archivePacks) : undefined,
      ...(${!values['step-boundaries-only']} && message.kind === 'world' && message.body.delta && { rows: Object.fromEntries(['fishes', 'chars', 'breeding', 'contacts', 'travel', 'ops', 'scenes'].map(field => [field, Object.keys(message.body.world[field] || {}).length])) }),
      startAt: at, at: performance.timeOrigin + performance.now(), ms: performance.now() - start, failed });
  }
};
const originalMergeReplica = mergeReplica;
mergeReplica = async (...args) => {
  const start = performance.now();
  let failed = false;
  try { return await originalMergeReplica(...args); }
  catch (error) { failed = true; throw error; }
  finally { testData.merges.push({ type: args[2], tick: args[0].tick, ms: performance.now() - start, failed }); }
};
const originalBroadcast = Network.prototype.broadcast;
let lastWorldSent = -Infinity, suppressedTick, dropsRemaining = ${dropSteps};
Network.prototype.broadcast = async function (kind, body, ...args) {
  if (kind === 'replicaRequest') testData.repairs.push({ at: Date.now(), correlated: !!body.request });
  if (kind !== 'world') return originalBroadcast.call(this, kind, body, ...args);
  const at = performance.timeOrigin + performance.now();
  if (window.denseDropNext && body.delta && body.world.tick > lastWorldSent && body.world.tick !== suppressedTick) {
    window.denseDropNext = --dropsRemaining > 0;
    suppressedTick = body.world.tick;
    window.denseDropped?.();
    window.denseDropped = null;
  }
  // An archive may publish the same logical step a second time.
  if (body.delta && body.world.tick === suppressedTick) {
    testData.sends.push({ tick: body.world.tick, delta: true, at, done: at, dropped: true });
    return;
  }
  lastWorldSent = Math.max(lastWorldSent, body.world.tick);
  try { return await originalBroadcast.call(this, kind, body, ...args); }
  finally { testData.sends.push({ tick: body.world.tick, delta: body.delta, at, done: Date.now() }); }
};
const originalEncode = Network.prototype.encode;
Network.prototype.encode = async function (message) {
  const encoded = await originalEncode.call(this, message);
  if (message.kind === 'replicaPage' && message.body.kind === 'live') {
    testData.liveBytes.push({ at: Date.now(), bytes: encoded.byteLength + Math.ceil(encoded.byteLength / 16000) * 44 });
  }
  return encoded;
};
const originalEncodeLiveFrame = Network.prototype.encodeLiveFrame;
Network.prototype.encodeLiveFrame = async function (...args) {
  const encoding = wireTime();
  const wire = await originalEncodeLiveFrame.apply(this, args);
  if (wire) {
    const sample = { id: args[0], tick: args[1].world.tick, encoding, encoded: wireTime(), at: Date.now(), directFrame: true,
      bytes: wire.length + Math.ceil(wire.length / 16000) * 44 };
    testData.liveBytes.push(sample);
    wireSent.set(args[0], sample);
  }
  return wire;
};
const sendWire = Network.prototype.send;
Network.prototype.send = async function (peer, id, bytes, ...args) {
  const sample = wireSent.get(id);
  if (!sample) return sendWire.call(this, peer, id, bytes, ...args);
  sample.sendCalled = wireTime();
  sample.queued = peer.queued;
  sample.buffered = peer.dc?.bufferedAmount;
  try { return await sendWire.call(this, peer, id, bytes, ...args); }
  finally { sample.sent = wireTime(); }
};
const originalSave = save;
save = async (...args) => {
  const tick = world.data.tick, start = performance.now();
  try { return await originalSave(...args); }
  finally { testData.saves.push({ tick, ms: performance.now() - start, at: Date.now() }); }
};
window.denseCommitted = (target, patch, at) => {
  if (target !== world || !Number.isFinite(patch?.values.tick)) return;
  if (${Boolean(values.trace)}) {
    const name = 'tide.commit.' + window.densePage + '.' + patch.values.tick;
    performance.mark(name);
    performance.clearMarks(name);
  }
  if (takePositionWitness) {
    currentPoseWitness = takePositionWitness(target, patch, DenseSimulationRows);
    testData.poseWitnesses.push([patch.values.tick, currentPoseWitness]);
  }
  const request = testData.stepRequests.at(-1);
  if (request?.tick === patch.values.tick && request.authority === undefined) request.authority = at - request.startAt;
  (amLeader() ? testData.steps : testData.applied).push({ tick: patch.values.tick, at });
};
for (const [object, method, name] of [
  [World.prototype, 'merge', 'World.merge'], [pictures, 'prepare', 'pictures.prepare'], [renderer, 'cellIndex', 'renderer.cellIndex'],
  [renderer, 'applyMerge', 'renderer.applyMerge'], [renderer, 'worldChanged', 'renderer.worldChanged'],
  [worldBroadcast, 'send', 'WorldBroadcast.send'], [Network.prototype, 'broadcast', 'Network.broadcast']
]) {
  const original = object[method];
  if (typeof original !== 'function') continue;
  object[method] = function (...args) {
    const previous = method === 'merge' && this === world && this.data.tick;
    if (!previous) {
      const tick = method === 'worldChanged' ? args[1]?.values.tick : method === 'send' ? args[1].tick
        : method === 'broadcast' && args[0] === 'world' ? args[1].world.tick : undefined;
      return window.denseObserve(name, original, this, args, tick);
    }
    const archiveCount = ${!values['step-boundaries-only']} && Object.keys(this.data.archives?.chunks || {}).length;
    const start = performance.now(), at = performance.timeOrigin + start;
    const result = window.denseObserve(name, original, this, args), ms = performance.now() - start;
    const [incoming, archived, origin] = args;
    if (${!values['step-boundaries-only']}) testData.worldMerges.push({ at, ms, before: previous, after: this.data.tick, incomingTick: incoming.tick,
      replicaDelta: origin === 'replica', newArchives: Object.keys(this.data.archives?.chunks || {}).length - archiveCount,
      incomingChars: Object.keys(incoming.chars).length, incomingOps: Object.keys(incoming.ops).length,
      incomingScenes: Object.keys(incoming.scenes).length, incomingBreeding: Object.keys(incoming.breeding || {}).length,
      archiveChars: Object.keys(archived?.chars || {}).length, archiveOps: Object.keys(archived?.ops || {}).length });
    if (previous && !amLeader() && this.data.tick > previous) testData.applied.push({ tick: this.data.tick, at: performance.timeOrigin + performance.now() });
    return result;
  };
}
if (${Boolean(values['rebuild-viewport'])}) renderer.applyMerge = () => {};
(${recordDraw.toString()})(renderer, testData.frames, window.densePage, ${Boolean(values.trace)}, false, ${Boolean(checkRates && values.trace)}, takePositionWitness && (() => currentPoseWitness), DenseSimulationRows);
const ownerFrames = [];
window.denseFlushFrames = () => new Promise(resolve => {
  const worker = typeof renderClient !== 'undefined' && renderClient.worker;
  if (!worker) { resolve(); return; }
  function flushed(event) {
    if (!event.data.denseFlushed) return;
    worker.removeEventListener('message', flushed);
    resolve();
  }
  worker.addEventListener('message', flushed);
  worker.postMessage({ denseFlush: true });
});
if (typeof renderClient !== 'undefined') {
  const openRender = renderClient.open.bind(renderClient);
  renderClient.open = (...args) => {
    openRender(...args);
    renderClient.worker?.addEventListener('message', event => {
      if (event.data.denseOwnerFrames) ownerFrames.push(...event.data.denseOwnerFrames);
    });
  };
}
const capturedFrames = () => ownerFrames.length ? [...testData.frames, ...ownerFrames].sort((a, b) => a.at - b.at) : testData.frames;
const hasPaint = (${hasPaint.toString()});
window.denseHasPaint = after => hasPaint(testData.frames, ownerFrames, after);
let surveyFrames;
window.denseSealFrames = () => { surveyFrames = capturedFrames().slice(); return surveyFrames.length; };
window.denseReadFrames = offset => JSON.stringify(surveyFrames.slice(offset, offset + 256).map(frame => ({
  ...frame, poses: Array.from(frame.poses)
})));
import { worldKey as denseCellKey } from './geography.js';
window.densePositionSample = async ({ after, seededPrefix }) => {
  const { tick, fishes, chars } = world.data;
  if (tick <= after) return;
  const ids = Object.keys(fishes).sort(), occupied = new Set();
  let overlap = 0;
  for (const cell of Object.values(chars)) {
    if (cell.kind !== 'fish') continue;
    const fish = fishes[cell.entity];
    const position = denseCellKey(fish.x + fish.facing * cell.x, fish.y + cell.y);
    if (occupied.has(position)) overlap++;
    occupied.add(position);
  }
  const poses = ids.map(id => {
    const { x, y, facing, cx, cy, posAt } = fishes[id];
    return [id, x, y, facing, cx, cy, posAt];
  });
  const hash = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(JSON.stringify(poses)));
  const seededFish = ids.filter(id => id.startsWith(seededPrefix)).length;
  return { tick, fish: ids.length, seededFish, overlap, hash: Array.from(new Uint8Array(hash)).join(',') };
};
window.denseSurvey = (includeFrames = true) => ({ ...testData, frames: includeFrames ? capturedFrames() : undefined,
  offscreen: typeof renderClient !== 'undefined' && Boolean(renderClient.visible), node: network?.node, leader: network && leader(), peers: network?.live().length,
  simulationFailure: simulation.failure?.error?.message,
  page: window.densePage, timeOrigin: performance.timeOrigin,
  tick: world.data.tick, step: CONFIG.step, fish: Object.keys(world.data.fishes).length, rejected: network?.stats.rejected,
  phases: window.densePhases, longTasks: window.denseLongTasks, replicaFailures: window.denseReplicaFailures,
  liveTransfers: window.denseLiveTransfers,
  orderedHistory: diagnostics.list().filter(log => log.source === 'ordered-steps').slice(-24), stoppedSessions, workerLoads,
  proofs: window.denseProofs || [], surface: renderer.ctx.getContextAttributes?.(),
  logs: diagnostics.list().filter(log => log.level === 'warn' || log.level === 'error').slice(-10) });
window.denseCheckpointAt = tick => new Promise((resolve, reject) => {
  const release = subscribeSimulationChanges((target, patch) => {
    if (target !== world || !(patch?.values?.tick >= tick)) return;
    release();
    clearTimeout(timeout);
    if (target.data.tick !== tick) { reject(new Error('同一步的世界核对发生跳步')); return; }
    // Capture the applied UI replica after the timed observation has ended.
    // Signed input, archive manifests, ordered history and poses all count.
    const bytes = new TextEncoder().encode(JSON.stringify(target.data));
    crypto.subtle.digest('SHA-256', bytes).then(hash => resolve({
      tick, bytes: bytes.length, sha256: Array.from(new Uint8Array(hash), n => n.toString(16).padStart(2, '0')).join('')
    }), reject);
  });
  const timeout = setTimeout(() => { release(); reject(new Error('等待同一步的世界核对超时')); }, 10000);
});
window.denseJoinSettled = () => {
  if (!network?.replicaPeers().length) return false;
  const full = testData.receives.filter(row => ['hello', 'merge'].includes(row.kind) || row.kind === 'world' && !row.delta).at(-1);
  return full && !full.failed && Date.now() - full.at >= 800 && !network.replicas.outgoing.size &&
    [...network.replicas.incoming.values()].every(state => state.kind === 'world' || state.kind === 'live');
};
window.denseFrameSampleFish = () => {
  if (denseSurvey().frames.at(-1)?.visible) return;
  const id = Object.keys(world.data.fishes)[0];
  if (id) moveCameraToFish(world.data.fishes[id], bounds(world.fishCells(id)));
};
window.denseArchiveRound = async (serial, dropStep) => {
  if (!amLeader()) throw new Error('归档轮次开始时协调端已切换');
  const t = Date.now() - 8 * ARCHIVE.period;
  const op = { id: identity.actor + ':hour:' + serial, actor: identity.actor, nick: identity.nick,
    roots: world.roots, kind: 'earn', t, cost: 0, serial };
  if (dropStep) await new Promise(resolve => { window.denseDropped = resolve; window.denseDropNext = true; });
  if (world.data.ops[op.id] || archiveStore.ids.ops.has(op.id)) throw new Error('本轮操作应为全新的签名收入');
  const submittedAt = Date.now();
  await submit(op);
  const limit = performance.now() + 12000;
  while (!world.data.ops[op.id] && !archiveStore.ids.ops.has(op.id)) {
    if (performance.now() >= limit) throw new Error('正式操作入口未确认本轮待归档的签名收入');
    await new Promise(resolve => setTimeout(resolve, 10));
  }
  const acceptedTick = world.data.tick;
  archiveCheckAt = 0;
  await archiveWorld();
  const id = archiveStore.ids.ops.get(op.id);
  if (!id || world.data.ops[op.id] || !world.data.archives.chunks[id]) throw new Error('签名操作未移入新归档');
  return { id, at: Date.now(), tick: world.data.tick, submittedAt, acceptedTick };
};
window.denseHasArchive = id => Boolean(world.data.archives.chunks[id] && archiveStore.manifests[id]);
window.denseForgetLiveBase = () => { window.denseForgetArmed = true; return true; };
window.denseSendPendingReward = async () => {
  if (!amLeader()) throw new Error('待交接操作须由原协调端签名');
  const serial = 200001;
  const body = { id: identity.actor + ':hour:' + serial, actor: identity.actor, nick: identity.nick,
    roots: world.roots, kind: 'earn', t: Date.now(), cost: 0, serial };
  const envelope = await network.broadcast('op', body);
  return { id: body.id, proof: envelope.id };
};
window.densePendingReward = id => inbox.has(id) && !world.data.ops[id];
window.denseAcceptedProof = id => world.data.ops[id]?.proof?.id;
window.denseReplaceLeaderVisibility = id => {
  const previous = members.get(id);
  if (!previous) throw new Error('找不到原协调端');
  if (id === network.node) Object.defineProperty(document, 'hidden', { configurable: true, value: true });
  members.set(id, { ...previous, visible: false });
};
`;

async function listenPort() {
  const listener = createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const { port } = listener.address();
  await new Promise(resolve => listener.close(resolve));
  return port;
}
async function openLauncher(exe) {
  const port = await listenPort(), url = `http://127.0.0.1:${port}`;
  const child = spawn(exe, ['--headless', '--loopback', '--port', String(port)], { cwd: path.dirname(exe), windowsHide: true, stdio: 'ignore' });
  children.push(child);
  let failure;
  child.once('error', error => { failure = error; });
  for (let i = 0; i < 60; i++) {
    if (failure) throw failure;
    try { if ((await fetch(`${url}/health`, { signal: AbortSignal.timeout(300) })).ok) return url; } catch { }
    if (child.exitCode !== null) break;
    await pause(100);
  }
  throw new Error(`启动器未启动 ${port}`);
}
async function withLaunchers(run) {
  if (launchers.every(Boolean)) return run(await Promise.all(launchers.map(openLauncher)), www);
  return withReleaseFixtures(async ({ root, buildVersion, startLauncher }) => {
    const { version } = require('../package.json');
    const first = buildVersion(version, 'dense-first');
    const second = path.join(root, 'dense-second');
    unpackZip(first.zip, second);
    const urls = await Promise.all([first.exe, path.join(second, launcherName)].map(async exe => {
      const port = await listenPort(), url = `http://127.0.0.1:${port}`;
      await startLauncher(exe, port);
      for (let i = 0; i < 60; i++) {
        try { if ((await fetch(`${url}/health`, { signal: AbortSignal.timeout(300) })).ok) return url; } catch { }
        await pause(100);
      }
      throw new Error(`启动器未启动 ${port}`);
    }));
    return run(urls, path.join(first.dir, 'www'));
  });
}
async function openPage(browser, origin, options, assets) {
  const { headers: policy } = await fetch(origin, { method: 'HEAD' });
  const headers = {};
  for (const name of ['cross-origin-opener-policy', 'cross-origin-embedder-policy']) {
    if (policy.has(name)) headers[name] = policy.get(name);
  }
  const context = await browser.newContext({ viewport: values.headed ? null : { width: 1280, height: 800 } });
  if (clockShift) await context.addInitScript(shiftGameClock, clockShift);
  await context.addInitScript(({ label, stepBoundariesOnly }) => {
    window.densePage = label;
    window.densePhases = []; window.denseLongTasks = []; window.denseReplicaFailures = []; window.denseLiveTransfers = [];
    const longTasks = new PerformanceObserver(list => {
      for (const task of list.getEntries()) window.denseLongTasks.push({ at: performance.timeOrigin + task.startTime, ms: task.duration });
    });
    longTasks.observe({ type: 'longtask', buffered: true });
    window.denseObserve = (phase, action, receiver, args, context) => {
      if (stepBoundariesOnly) return Reflect.apply(action, receiver, args);
      const start = performance.now(), at = performance.timeOrigin + start;
      const result = Reflect.apply(action, receiver, args), sync = performance.now() - start;
      const done = () => { window.densePhases.push({ phase, context, at, sync, total: performance.now() - start }); };
      if (result instanceof Promise) result.then(done, done); else done();
      return result;
    };
  }, { label: options, stepBoundariesOnly: values['step-boundaries-only'] });
  await context.route(`${origin}/**`, async route => {
    const { pathname } = new URL(route.request().url());
    const fulfill = options => route.fulfill({ headers, ...options });
    if (pathname === '/fixture') return fulfill({ contentType: 'text/html', body: '<title>密集海验收</title>' });
    if (pathname === '/capacity-fish.mjs') return fulfill({ contentType: 'text/javascript', path: path.join(__dirname, 'capacity-fish.mjs') });
    if (pathname.startsWith('/local/') || pathname === '/health') return route.continue();
    const file = path.resolve(assets, '.' + (pathname === '/' ? '/index.html' : pathname));
    if (!file.startsWith(assets + path.sep)) return fulfill({ status: 404 });
    try {
      if (pathname === '/app.js') {
        // These injections exercise dropped or incompatible world frames.
        // One pre-agreement peer keeps the production path that carries them.
        const legacyPeer = ['both', options].includes(values['plain-live']) ||
          options === 'B' && (values.drop || values['forget-live-base']);
        const legacyPresence = legacyPeer ? `
const modernMember = member;
member = () => { const claim = modernMember(); delete claim.orderedSteps; return claim; };
if (typeof ordered !== 'undefined') ordered.io.peer = () => undefined;
` : '';
        return fulfill({ contentType: 'text/javascript', body: readFileSync(file, 'utf8') + legacyPresence + instrument });
      }
      if (pathname === '/ordered-steps.js') return fulfill({ contentType: 'text/javascript', body: readFileSync(file, 'utf8') + `
const completeStep = OrderedSteps.prototype.complete;
OrderedSteps.prototype.complete = async function (slot, result) {
  const proof = await completeStep.call(this, slot, result);
  if (proof) (window.denseProofs ||= []).push({ tick: slot.tick, epoch: this.epoch, proof });
  return proof;
};` });
      if (pathname === '/replica-stream.js') return fulfill({ contentType: 'text/javascript',
        body: readFileSync(file, 'utf8') + observeReplicaPages + (values['step-boundaries-only'] ? '' : observeFirstReplicaPage) });
      if (pathname === '/simulation-changes.js') return fulfill({ contentType: 'text/javascript', body: readFileSync(file, 'utf8') + observeCommit });
      if (pathname === '/render-owner.js') {
        const source = readFileSync(file, 'utf8'), anchor = 'if (data.canvas) painter = new Renderer(data.canvas, data.view.dimensions);';
        assert(source.includes(anchor), '未找到正式绘制线程入口');
        return fulfill({ contentType: 'text/javascript', body: "import { SimulationRows as DenseSimulationRows } from './simulation-rows.js';\n" + source.replace(anchor, `
if (data.canvas) {
  painter = new Renderer(data.canvas, data.view.dimensions);
  ${clockShift ? '(' + shiftGameClock.toString() + ')(' + clockShift + ');' : ''}
  const frames = (${ownerFrameBatch.toString()})((rows, buffers) => postMessage({ denseOwnerFrames: rows }, buffers));
  addEventListener('message', event => {
    if (!event.data.denseFlush) return;
    event.stopImmediatePropagation();
    frames.flush();
    postMessage({ denseFlushed: true });
  }, { capture: true });
  let poseWitness;
  ${strictBudget ? 'const takeWitness = (' + fishPositionWitness.toString() + '); globalThis.denseCommitted = (target, patch) => { if (patch.values.tick !== undefined) poseWitness = takeWitness(target, patch, DenseSimulationRows); };' : ''}
  (${recordDraw.toString()})(painter, frames, ${JSON.stringify(options)}, ${Boolean(values.trace)}, true, ${Boolean(checkRates && values.trace)}, ${strictBudget ? "() => poseWitness" : "undefined"}, DenseSimulationRows);
}`) });
      }
      if (pathname === '/simulation-worker.js') return fulfill({
        contentType: 'text/javascript', body: readFileSync(file, 'utf8') + `
${clockShift ? "if (typeof document === 'undefined') (" + shiftGameClock.toString() + ")(" + clockShift + ");" : ''}
const timedStep = World.prototype.step;
const timedReceive = WorkerSimulation.prototype.receive;
let ruleTime;
World.prototype.step = function (...args) {
  ${values['trace-cpu'] ? "performance.mark('tide.ecology.' + args[0] + '.start');" : ''}
  const start = performance.now(), result = timedStep.apply(this, args);
  ruleTime = performance.now() - start;
  ${values['trace-cpu'] ? "performance.mark('tide.ecology.' + args[0] + '.end');" : ''}
  return result;
};
WorkerSimulation.prototype.receive = function (message) {
  const entered = performance.timeOrigin + performance.now();
  const result = timedReceive.call(this, message);
  if (message.kind === 'step') {
    result.ruleTime = ruleTime;
    result.workerTiming = [entered, performance.timeOrigin + performance.now()];
  }
  return result;
};` });
      if (pathname === '/network.js' && ['both', options].includes(values['plain-live'])) {
        const source = readFileSync(file, 'utf8').replace('const replicaRowsVersion = 1;', 'const replicaRowsVersion = 0;');
        return fulfill({ contentType: 'text/javascript', body: source });
      }
      if (!values['step-boundaries-only'] && Object.hasOwn(phaseModules, pathname)) {
        const observe = Object.entries(phaseModules[pathname]).map(([name, context]) => {
          const argument = context ? ', ' + context : '';
          return `\nif (globalThis.denseObserve) { const original = ${name}; ${name} = (...args) => globalThis.denseObserve('${name}', original, undefined, args${argument}); }`;
        }).join('');
        return fulfill({ contentType: 'text/javascript', body: readFileSync(file, 'utf8') + observe });
      }
      return await fulfill({ path: file });
    } catch { return fulfill({ status: 404 }); }
  });
  const page = await context.newPage();
  observed.push(page);
  page.on('pageerror', error => errors.push(`${options}: ${error.message}`));
  await page.goto(origin + '/fixture');
  return page;
}

function stats(values) {
  const sorted = [...values].sort((a, b) => a - b), n = sorted.length;
  if (!n) return { n };
  const round = ms => Math.round(ms * 10) / 10, middle = Math.floor(n / 2);
  const median = n % 2 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
  return { n, min: round(sorted[0]), median: round(median), p95: round(sorted[Math.ceil(n * .95) - 1]),
    p99: round(sorted[Math.ceil(n * .99) - 1]), max: round(sorted.at(-1)) };
}

function gapDetails(steps, coordinator, follower) {
  let gap;
  for (let i = 1; i < steps.length; i++) {
    const from = steps[i - 1], to = steps[i], ms = to.at - from.at;
    if (!gap || ms > gap.ms) gap = { from, to, ms };
  }
  if (!gap) return;
  const { from, to, ms } = gap;
  const during = event => event.at > from.at && event.at <= to.at;
  const overlap = (start, end) => Math.max(0, Math.min(end, to.at) - Math.max(start, from.at));
  return {
    ms, from, to,
    leaderCommits: coordinator.steps.filter(during).map(({ tick, at }) => ({ tick, afterMs: at - from.at })),
    publications: coordinator.sends.filter(during).map(({ tick, delta, at, dropped }) => ({ tick, delta, afterMs: at - from.at, dropped })),
    pendingReceives: follower.receives.filter(row => row.kind === 'world' && overlap(row.startAt, row.at) > 0)
      .map(({ tick, delta, startAt, at }) => ({ tick, delta, startAfterMs: startAt - from.at, endAfterMs: at - from.at })),
    overlappingPhases: follower.phases.filter(row => row.phase !== 'renderer.cellIndex' && overlap(row.at, row.at + row.total) >= 5)
      .map(({ phase, context, at, sync, total }) => ({ phase, context, startAfterMs: Math.round(at - from.at), syncMs: Math.round(sync), totalMs: Math.round(total) })),
    overlappingMerges: follower.worldMerges.filter(row => overlap(row.at, row.at + row.ms) >= 5)
      .map(({ at, ...row }) => ({ ...row, afterMs: Math.round(at - from.at) })),
    longTasks: follower.longTasks.filter(task => overlap(task.at, task.at + task.ms) > 0)
      .map(task => ({ startAfterMs: Math.round(task.at - from.at), ms: task.ms }))
  };
}

function progress(steps, start, end) {
  const stamps = [start, ...steps.map(step => step.at), end];
  return {
    commits: steps.length,
    logicalMs: steps.length ? steps.at(-1).tick - steps[0].tick : 0,
    maxUncommittedMs: Math.max(...stamps.slice(1).map((at, index) => at - stamps[index]))
  };
}

function assertProgress(result, elapsed, label) {
  assert(result.commits >= 9, `${label}的有效提交少于 9 次`);
  assert(result.maxUncommittedMs < 2000, `${label}有 ${result.maxUncommittedMs} 毫秒未提交任何新世界步`);
  assert(result.logicalMs >= elapsed - 2500, `${label}在 ${elapsed} 毫秒中只推进 ${result.logicalMs} 毫秒`);
}

async function main([urlA, urlB], assets) {
  const bundled = values['headless-shell'] ? undefined : 'chromium';
  for (const [i, channel] of (channels ?? [bundled, bundled]).entries()) {
    browsers.push(await chromium.launch({
      headless: !values.headed, channel,
      ...(values.headed && { args: [`--window-position=${i * 1280},0`, '--window-size=1280,920'] })
    }));
  }
  const graphics = await Promise.all(browsers.map(async browser => {
    const session = await browser.newBrowserCDPSession();
    try {
      const { gpu } = await session.send('SystemInfo.getInfo');
      return { device: gpu.devices[0]?.deviceString, compositor: gpu.featureStatus.gpu_compositing, raster: gpu.featureStatus.rasterization };
    } finally { await session.detach(); }
  }));
  if (worldStart !== undefined) clockShift = worldStart - Date.now();
  const [a, b] = await Promise.all([openPage(browsers[0], urlA, 'A', assets), openPage(browsers[1], urlB, 'B', assets)]);
  const fixture = backup ? await seedBackup([a, b]) : await seedSynthetic(a, b);
  console.log(`fixture ready ${count}`);
  const began = observationNow();
  const cold = await Promise.all([[a, urlA], [b, urlB]].map(async ([page, url]) => {
    await page.goto(url + '/');
    if (!backup && count < 200) {
      await page.waitForFunction(() => window.tide);
      await page.evaluate(() => denseFrameSampleFish());
    }
    await waitForPaint(page, undefined, 60000);
    return observationNow() - began;
  }));
  console.log(`app ready ${cold.join(', ')}`);
  if (strictBudget) {
    const isolated = await Promise.all([a, b].map(page => page.evaluate(() => globalThis.crossOriginIsolated)));
    assert(isolated.every(Boolean), '两端页面必须保留启动器的跨源隔离设置');
  }
  await b.locator('#connect').click();
  await b.locator('#peerUrl').fill(urlA);
  const joining = observationNow();
  await b.locator('#connectionForm .primary').click();
  await Promise.all([a, b].map(page => page.waitForFunction(({ count, real }) => {
    const event = denseSurvey();
    return event.peers > 0 && (real ? event.fish > 0 : event.fish === count) &&
      event.receives.some(message => message.kind === 'hello' && !message.failed);
  }, { count, real: Boolean(backup) }, { polling: 100, timeout: count < 200 ? 20000 : 95000 })));
  const joined = observationNow();
  await Promise.all([a, b].map(page => page.waitForFunction(() => denseJoinSettled(), null, { polling: 125, timeout: 45000 })));
  if (values.mesh) {
    await surveyMesh([a, b], urlA, urlB, assets, fixture);
    return;
  }
  const screenRates = checkRates && await Promise.all([a, b].map((page, index) => chooseFrameRate(page, rates[index])));
  const offscreen = await Promise.all([a,b].map(page => page.evaluate(() => denseSurvey().offscreen)));
  const stopTrace = values.trace && await Promise.all(browsers.map((browser, i) => startTrace(browser, values['step-boundaries-only'], values['trace-cpu'], offscreen[i])));
  if (stopTrace) await pause(Math.max(1000, ...rates.map(rate => rate && 2000 / rate)));
  const windows = values.headed && await Promise.all([a, b].map(page => page.evaluate(() => ({
    left: screenX, right: screenX + outerWidth, top: screenY, bottom: screenY + outerHeight,
    screenWidth: screen.availWidth, screenHeight: screen.availHeight, width: innerWidth, height: innerHeight, dpr: devicePixelRatio,
    visible: document.visibilityState === 'visible'
  }))));
  if (windows) {
    assert(windows[0].right <= windows[1].left && windows.every(window => window.visible &&
      window.left >= 0 && window.right <= window.screenWidth && window.top >= 0 && window.bottom <= window.screenHeight),
    '两个验收窗口需完整显示，且互不遮挡 ' + JSON.stringify(windows));
  }
  const recent = observationNow();
  await survey({ a, b, fixture, cold, joining, joined, recent, stopTrace, screenRates, graphics, windows });
}

async function surveyMesh(pages, urlA, urlB, assets, fixture) {
  const third = await chromium.launch({ headless: true });
  browsers.push(third);
  const page = await openPage(third, urlB, 'C', assets);
  await page.goto(urlB);
  await page.locator('#nickInput').fill('验收丙');
  await page.locator('#welcomeForm .primary').click();
  await page.waitForFunction(() => !!window.tide);
  await page.locator('#connect').click();
  await page.locator('#peerUrl').fill(urlA);
  await page.locator('#connectionForm .primary').click();
  pages.push(page);
  await Promise.all(pages.map(page => page.waitForFunction(count => {
    const state = denseSurvey(false);
    return state.fish >= count && state.peers === 2 && denseJoinSettled();
  }, count, { polling: 100, timeout: 95000 })));
  await Promise.all(pages.map(page => waitForPaint(page, undefined, 20000)));
  const rates = [null, 1, 30];
  await Promise.all(pages.map((page, index) => chooseFrameRate(page, rates[index])));
  const began = observationNow(), end = began + seconds * 1000;
  const seededPrefix = fixture.joinedFish.slice(0, -12);
  const samples = await Promise.all(pages.map(async page => {
    const cuts = new Map();
    let after = 0;
    while (observationNow() < end) {
      const cut = await page.evaluate(args => densePositionSample(args), { after, seededPrefix });
      if (cut) {
        assert.equal(cut.seededFish, count, '测试鱼群必须完整到达这位玩家');
        assert.equal(cut.overlap, 0, `结算 ${cut.tick} 尚有重叠鱼元`);
        cuts.set(cut.tick, cut);
        after = cut.tick;
      }
      await pause(95);
    }
    return cuts;
  }));
  const common = [...samples[0].keys()].filter(tick => samples.every(cuts => cuts.has(tick)));
  assert(common.length >= seconds, '三端应至少每秒收到一个可共同核对的世界步');
  for (const tick of common) assert(samples.every(cuts => cuts.get(tick).hash === samples[0].get(tick).hash), `结算 ${tick} 的三端鱼位不同`);
  const views = await Promise.all(pages.map(async (page, index) => {
    const { frames, actor } = await page.evaluate(async () => {
      await denseFlushFrames();
      return { frames: denseSurvey().frames, actor: tide.identity.actor };
    });
    const shown = frames.filter(frame => frame.at >= began && frame.at < end && frame.visible > 0);
    const fps = shown.length / seconds;
    const rate = rates[index] ?? 2;
    assert(fps >= rate * .8 && fps <= rate * 1.05 + 1 / seconds, `海景目标每秒 ${rate} 帧，实际 ${fps} 帧`);
    return { actor, rate, fps, sampledTicks: samples[index].size };
  }));
  assert.equal(new Set(views.map(view => view.actor)).size, 3);
  assert.deepEqual(errors, []);
  console.log(JSON.stringify({ fish: samples[0].get(common.at(-1)).fish, seededFish: count, seededOverlaps: fixture.seededOverlaps, seconds, commonTicks: common.length,
    browsers: browsers.map(browser => browser.version()), views: views.map(({ rate, fps, sampledTicks }) => ({ rate, fps, sampledTicks })) }));
}

async function waitForPaint(page, after, timeout) {
  await page.waitForFunction(() => !!window.tide, undefined, { timeout });
  const deadline = performance.now() + timeout;
  do {
    const ready = await page.evaluate(async after => {
      await denseFlushFrames();
      return denseHasPaint(after);
    }, after);
    if (ready) return;
    await pause(50);
  } while (performance.now() < deadline);
  throw new Error('等待海景绘制超时');
}

async function chooseFrameRate(page, rate) {
  const button = page.locator('#frameRateButton'), slider = page.locator('#frameRateSlider');
  await button.click();
  if (rate !== null) {
    const preset = page.locator('#frameRatePanel [data-fps="' + rate + '"]');
    if (await preset.count()) await preset.click();
    else {
      await slider.focus();
      await slider.press(rate <= 120 ? 'Home' : 'End');
      while (Number(await slider.inputValue()) !== rate) {
        const current = Number(await slider.inputValue());
        await slider.press(current < rate ? 'ArrowRight' : 'ArrowLeft');
        assert.notEqual(Number(await slider.inputValue()), current, '滑杆未响应键盘调节');
      }
    }
  }
  const expected = rate ?? await page.evaluate(() => 1000 / denseSurvey(false).step);
  assert.equal(Number(await slider.inputValue()), expected, '帧率读数与所选值不符');
  await button.click();
  return page.evaluate(async () => {
    let previous = await new Promise(requestAnimationFrame);
    const intervals = [];
    for (let i = 0; i < 31; i++) {
      const now = await new Promise(requestAnimationFrame);
      intervals.push(now - previous);
      previous = now;
    }
    return 1000 / intervals.sort((a, b) => a - b)[15];
  });
}

async function seedBackup(pages) {
  const { world, lastOnlineAt, archiveChunks } = backup;
  const archiveIds = Object.keys(world.archives?.chunks || {});
  assert(archiveIds.length && archiveIds.every(id => archiveChunks?.[id]?.length), '存档缺少历史归档内容');
  await Promise.all(pages.map((page, index) => page.evaluate(async ({ world, lastOnlineAt, archiveChunks, index }) => {
    const { newIdentity, putMany } = await import('/storage.js');
    await newIdentity(`验收${index + 1}`);
    await putMany([['checkpoint', { world, at: world.tick, lastOnlineAt }],
      ...Object.entries(archiveChunks).map(([id, bytes]) => ['archive:' + id, bytes])]);
  }, { world, lastOnlineAt, archiveChunks, index })));
  return { archiveIds };
}

async function seedSynthetic(a, b) {
  const text = await a.evaluate(async ({ count, mesh }) => {
    const { makeFishWorld } = await import('/capacity-fish.mjs');
    const { World, CONFIG } = await import('/engine.js');
    const { newIdentity, actorId, putMany } = await import('/storage.js');
    const { Network } = await import('/network.js');
    const { encodeArchive, ARCHIVE_FIELDS } = await import('/archive.js');
    const { verifyReplica } = await import('/replica.js');
    const encoder = new TextEncoder();
    await newIdentity('验收甲');
    const body = Array.from({ length: 9 }, (_, i) => ({ x: i % 3, y: Math.floor(i / 3), ch: i === 3 ? 'o' : '鱼', color: '#8be7df' }));
    const world = makeFishWorld(World, count, CONFIG.width, { body, spacingX: 4, spacingY: 3, rows: 22, mixedGenders: true });
    const ops = Object.values(world.data.ops);
    const authors = Math.ceil(count / 2);
    let archive;
    for (let offset = 0; offset < authors; offset += 40) {
      await Promise.all(Array.from({ length: Math.min(40, authors - offset) }, async (_, index) => {
        const pair = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify']);
        const pub = await crypto.subtle.exportKey('jwk', pair.publicKey), actor = await actorId(pub);
        const author = new Network({ pub, actor }, {}, () => {}, () => {});
        author.sign = async value => {
          const signed = await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, pair.privateKey, encoder.encode(JSON.stringify(value)));
          return btoa(String.fromCharCode(...new Uint8Array(signed)));
        };
        const first = (offset + index) * 2;
        for (const op of ops.slice(first, first + 2)) {
          op.actor = actor;
          world.data.fishes[op.id].actor = actor;
          for (let i = 0; i < body.length; i++) world.data.chars[op.id + ':' + i].payer = actor;
          op.proof = await author.makeEnvelope('op', op);
        }
        if (!first) {
          const earn = { id: actor + ':hour:1', actor, nick: '验收归档', roots: [world.id], kind: 'earn', t: world.data.tick, cost: 0, serial: 1 };
          const records = Object.fromEntries(ARCHIVE_FIELDS.map(field => [field, {}]));
          records.ops[earn.id] = { ...earn, proof: await author.makeEnvelope('op', earn) };
          archive = await encodeArchive(records, world.data.roots);
        }
      }));
    }
    world.data.archives.chunks[archive.manifest.id] = archive.manifest;
    const seededOverlaps = mesh ? Math.min(64, Math.floor(count / 2)) : 0;
    for (let i = 0; i < seededOverlaps; i++) {
      const first = world.data.fishes[ops[i * 2].id], second = world.data.fishes[ops[i * 2 + 1].id];
      Object.assign(second, { x: first.x, y: first.y, posAt: world.data.tick + CONFIG.step });
    }
    await verifyReplica(world.data);
    const checkpoint = { world: world.serialize(), at: Date.now(), lastOnlineAt: Date.now() };
    await putMany([['checkpoint', checkpoint], ['archive:' + archive.manifest.id, archive.encoded]]);
    const saved = JSON.parse(JSON.stringify(checkpoint));
    const last = ops.at(-1).id;
    delete saved.world.fishes[last]; delete saved.world.ops[last]; delete saved.world.travel[last];
    for (let i = 0; i < body.length; i++) delete saved.world.chars[last + ':' + i];
    delete saved.world.archives.chunks[archive.manifest.id];
    return JSON.stringify({ checkpoint: saved, joinedFish: last, archiveId: archive.manifest.id, seededOverlaps });
  }, { count, mesh: values.mesh });
  const fixture = JSON.parse(text);
  await b.evaluate(async checkpoint => {
    const { newIdentity, putMany } = await import('/storage.js');
    await newIdentity('验收乙');
    await putMany([['checkpoint', checkpoint]]);
  }, fixture.checkpoint);
  return { joinedFish: fixture.joinedFish, archiveIds: [fixture.archiveId], seededOverlaps: fixture.seededOverlaps };
}

async function survey({ a, b, fixture, cold, joining, joined, recent, stopTrace, screenRates, graphics, windows }) {
  const { firstLeads, tick: clockPhase, step } = await a.evaluate(() => {
    const { node, leader, tick, step } = denseSurvey();
    return { firstLeads: node === leader, tick, step };
  });
  let profiler, profileStartedAt;
  if (values.profile) {
    const followerPage = firstLeads ? b : a;
    profiler = await followerPage.context().newCDPSession(followerPage);
    await profiler.send('Profiler.enable');
    await profiler.send('Profiler.start');
    profileStartedAt = observationNow();
  }
  let dropTimer;
  if (values.drop && !archiveRounds) dropTimer = setTimeout(() => (firstLeads ? a : b).evaluate(() => { window.denseDropNext = true; }).catch(() => {}), 2500);
  const forgotten = values['forget-live-base'] && pause(3200).then(() => (firstLeads ? b : a).evaluate(() => denseForgetLiveBase()));
  const archiveRun = runArchiveRounds(archiveRounds, firstLeads ? a : b, firstLeads ? b : a, fixture.archiveIds);
  // Keep reporting the acceptance metrics if an in-window archive round fails.
  const archiveResult = archiveRun.then(rounds => ({ rounds }), error => ({ error: error.message }));
  try { await pause(seconds * 1000); }
  finally { clearTimeout(dropTimer); }
  const ended = observationNow(), sampled = event => event.at >= recent && event.at <= ended;
  await Promise.all([a, b].map(page => waitForPaint(page, ended, 10000)));
  if (stopTrace) await pause(step);
  const frameCounts = await Promise.all([a,b].map(page => page.evaluate(async () => {
    await denseFlushFrames();
    return denseSealFrames();
  })));
  const closingTraces = stopTrace && Promise.all(stopTrace.map((stop, i) => {
    const { dir, name, ext } = path.parse(values.trace);
    return stop(i ? path.join(dir, name + '.B' + ext) : values.trace);
  }));
  async function captureCheckpoint() {
    if (!strictBudget && !checkRates) return {};
    const states = await Promise.all([a, b].map(page => page.evaluate(() => {
      const { proofs, tick } = denseSurvey(false);
      return { proofs: proofs.length, tick };
    })));
    if (!states.every(state => state.proofs)) return {};
    const tick = Math.max(...states.map(state => state.tick)) + 3 * step;
    try {
      const commonCheckpoint = await Promise.all([a,b].map(page => page.evaluate(tick => denseCheckpointAt(tick), tick)));
      return { commonCheckpoint };
    } catch (error) { return { checkpointError: error.message }; }
  }
  // A full checkpoint can occupy the same browser and host event loops used
  // to bracket the presentation clocks. Capture it after closing the traces.
  const traces = await closingTraces;
  const { commonCheckpoint, checkpointError } = await captureCheckpoint();
  const { rounds = [], error: archiveError } = await archiveResult;
  let profileSummary;
  if (profiler) {
    const { profile } = await profiler.send('Profiler.stop');
    await profiler.detach();
    await writeFile(values.profile, JSON.stringify(profile));
    profileSummary = profileTimes(profile);
  }
  const pages = await Promise.all([a, b].map(async (page, i) => {
    const report = await page.evaluate(() => denseSurvey(false));
    report.frames = [];
    for (let offset = 0; offset < frameCounts[i]; offset += 256) {
      const json = await page.evaluate(offset => denseReadFrames(offset), offset);
      report.frames.push(...JSON.parse(json));
    }
    return report;
  }));
  const archiveIds = [...fixture.archiveIds, ...rounds.map(round => round.id)];
  assert.equal(new Set(archiveIds).size, archiveIds.length, '每轮应生成不同于历史记录的新归档');
  const saved = await Promise.all((backup ? [a, b] : [b]).map(page => page.evaluate(async ({ joinedFish, archiveIds }) => {
    const { get } = await import('/storage.js');
    const { decodeArchive } = await import('/archive.js');
    const checkpoint = await get('checkpoint', { observeCheckpoint: false });
    const payloads = await Promise.all(archiveIds.map(async id => {
      const manifest = checkpoint.world.archives.chunks[id], encoded = await get('archive:' + id);
      if (!encoded || manifest?.id !== id) return 0;
      await decodeArchive(encoded, manifest);
      return atob(encoded).length;
    }));
    return { fish: joinedFish ? !!checkpoint.world.fishes[joinedFish] : Object.keys(checkpoint.world.fishes).length,
      archiveCount: payloads.filter(Boolean).length, archivedBytes: payloads.reduce((sum, n) => sum + n, 0), tick: checkpoint.world.tick };
  }, { joinedFish: fixture.joinedFish, archiveIds })));
  assert(saved.every(row => row.fish && row.archiveCount === archiveIds.length && row.archivedBytes > 0), JSON.stringify(saved));
  const coordinator = pages.find(data => data.leader === data.node), follower = pages.find(data => data.leader !== data.node);
  assert(coordinator && follower, '加入后没有共同协调者');
  const leaderSteps = coordinator.steps.filter(sampled);
  const received = follower.receives.filter(event => event.kind === 'world' && sampled(event) && !event.failed && event.after > event.before);
  const sentAt = new Map();
  for (const send of coordinator.sends) if (!send.dropped && send.at < (sentAt.get(send.tick) ?? Infinity)) sentAt.set(send.tick, send.at);
  const elapsedAfterSend = (event, timestamp) => timestamp - sentAt.get(event.tick);
  const matchedLatency = ms => Number.isFinite(ms) && ms >= 0;
  const transport = received.map(event => elapsedAfterSend(event, event.at)).filter(matchedLatency);
  const sendToMessage = received.map(event => elapsedAfterSend(event, event.startAt)).filter(matchedLatency);
  const actualSteps = [...new Map(follower.applied.filter(sampled).map(event => [event.tick, event])).values()];
  const appliedAfterSend = actualSteps.map(event => elapsedAfterSend(event, event.at)).filter(matchedLatency);
  const leaderProgress = progress(leaderSteps, recent, ended), followerProgress = progress(actualSteps, recent, ended);
  const requests = coordinator.stepRequests.filter(row => row.startAt >= recent && row.startAt < ended ||
    row.tick >= recent && row.tick < ended);
  if (traces) {
    const stamps = page => {
      const prefix = 'tide.request.' + page.page + '.';
      return new Map(traces[pages.indexOf(page)].traceEvents.filter(event => event.name.startsWith(prefix))
        .map(event => [Number(event.name.slice(prefix.length)), Math.min(event.ts, event.args.data.callTime)]));
    };
    matchStepStarts(requests, follower.stepRequests, stamps(coordinator), stamps(follower),
      [traces[pages.indexOf(coordinator)].clock, traces[pages.indexOf(follower)].clock]);
  } else matchStepStarts(requests, follower.stepRequests);
  const completed = requests.filter(row => row.committed).map(row => row.ms);
  const over20 = completed.filter(ms => ms > 20).length;
  const stepComplete = { ...stats(completed), requested: requests.length, aborted: requests.filter(row => row.committed === false).length,
    pending: requests.filter(row => row.committed === undefined).length,
    over20, over20Pct: completed.length && Math.round(over20 / completed.length * 10000) / 100 };
  const committed = requests.filter(row => row.committed);
  const receivedByTick = new Map(follower.receives.filter(row => row.kind === 'world' && !row.failed && row.before < row.tick && row.after >= row.tick)
    .map(row => [row.tick, row]));
  const appliedByTick = new Map(follower.applied.map(row => [row.tick, row.at]));
  const sentFrames = new Map(coordinator.liveBytes.filter(row => row.directFrame).map(row => [row.id, row]));
  for (const request of committed) {
    const message = receivedByTick.get(request.tick);
    const elapsed = at => Number.isFinite(at) ? Math.round((at - request.startAt) * 1000) / 1000 : undefined;
    request.delivery = { published: elapsed(sentAt.get(request.tick)), received: elapsed(message?.startAt),
      applied: elapsed(appliedByTick.get(request.tick)), finished: elapsed(message?.at) };
    const wire = sentFrames.get(message?.id);
    if (wire) request.delivery.transport = { encoding: elapsed(wire.encoding), encoded: elapsed(wire.encoded),
      sendCalled: elapsed(wire.sendCalled), sent: elapsed(wire.sent), queued: wire.queued, buffered: wire.buffered,
      firstChunk: elapsed(message.wire?.first), lastChunk: elapsed(message.wire?.last), verified: elapsed(message.wire?.verified) };
  }
  const authority = committed.map(row => row.authority).filter(Number.isFinite);
  const stepStages = {
    toWorker: stats(committed.map(row => row.toWorker).filter(Number.isFinite)),
    inWorker: stats(committed.map(row => row.inWorker).filter(Number.isFinite)),
    fromWorker: stats(committed.map(row => row.fromWorker).filter(Number.isFinite)),
    requestToReply: stats(committed.map(row => row.reply)),
    replyToAuthority: stats(committed.map(row => row.authority - row.reply)),
    requestToAuthority: { ...stats(authority), over20: authority.filter(ms => ms > 20).length, missing: committed.length - authority.length },
    authorityToNotificationsDone: stats(committed.map(row => row.ms - row.authority))
  };
  const stepsByTick = new Map(requests.map(request => [request.tick, request]));
  for (const phase of coordinator.phases.filter(sampled)) {
    const request = stepsByTick.get(phase.context);
    if (request && phase.at >= request.startAt && !Object.hasOwn(request.phases ??= {}, phase.phase)) request.phases[phase.phase] = phase.sync;
  }
  const summaries = pages.map((page, i) => {
    const frames = page.frames.filter(sampled), noFish = frames.filter(frame => !frame.visible).length;
    const phases = {};
    for (const row of page.phases.filter(sampled)) (phases[row.phase] ||= []).push(row);
    const presentations = traces && readPresentations(traces[i].traceEvents, page, recent, ended, traces[i].clock);
    return { leader: page.node === page.leader, fish: page.fish, simulationFailure: page.simulationFailure, surface: page.surface,
      traceClockOffsets: presentations?.clockOffsets, selectedFps: rates[i], effectiveTargetFps: rates[i] ?? 1000 / step,
      ...(screenRates && { screenFps: screenRates[i] }),
      drawnFps: frames.length * 1000 / (ended - recent),
      ...(rates[i] === null && { stepDraws: stepDraws(page.frames, requests) }),
      ...frameSummary(page, presentations, recent, ended, coordinator.steps, requests),
      visible: stats(frames.map(event => event.visible)), noFish, rejected: page.rejected, saves: stats(page.saves.filter(sampled).map(event => event.ms)),
      phases: Object.fromEntries(Object.entries(phases).map(([name, rows]) => [name, { sync: stats(rows.map(row => row.sync)), total: stats(rows.map(row => row.total)) }])),
      longestTasks: page.longTasks.filter(sampled).sort((a, b) => b.ms - a.ms).slice(0, 8),
      failed: page.receives.filter(event => event.failed), replicaFailures: page.replicaFailures, logs: page.logs,
      orderedHistory: page.orderedHistory, stoppedSessions: page.stoppedSessions, workerLoads: page.workerLoads };
  });
  const traceClockSkewMs = traces && traceClockSkew(traces.map(trace => trace.clock));
  const traceClockCalibration = traces && traces.map(trace => ({ clock: trace.clock, brackets: trace.clockBrackets, error: trace.clockError }));
  const confirmed = traces && bothDisplays(requests);
  const agreed = requests.filter(row => row.agreed && row.committed && row.peerSteps?.some(peer => peer.agreed && peer.committed));
  const matchedProofs = agreed.filter(({ tick }) => coordinator.proofs.some(left => left.tick === tick &&
    follower.proofs.some(right => right.tick === tick && right.epoch === left.epoch && right.proof === left.proof))).length;
  const schedule = traces && scheduledSteps(requests, clockPhase, step, recent, ended);
  const dropped = coordinator.sends.filter(event => event.dropped && sampled(event));
  const droppedTicks = new Set(dropped.map(event => event.tick));
  const resumedTick = dropped.at(-1)?.tick + 500;
  const resumed = actualSteps.find(event => event.tick === resumedTick);
  const resumeSent = coordinator.sends.find(event => event.tick === resumedTick && !event.dropped);
  const resumeMs = resumed && resumeSent ? resumed.at - resumeSent.at : undefined;
  const recovered = droppedTicks.size === dropSteps && actualSteps.some(event => event.tick < dropped[0].tick) &&
    !actualSteps.some(event => droppedTicks.has(event.tick)) && actualSteps.some(event => event.tick > dropped.at(-1).tick);
  const fullUpdates = follower.receives.filter(event => event.kind === 'world' && sampled(event) && !event.delta && !event.failed).length;
  const transfers = coordinator.liveTransfers.filter(sampled);
  const liveBytes = coordinator.liveBytes.filter(sampled);
  const liveWire = { bytes: liveBytes.reduce((sum, row) => sum + row.bytes, 0), signedFrames: liveBytes.filter(row => row.directFrame).length,
    plain: transfers.filter(row => !row.compact).length, compact: transfers.filter(row => row.compact && !row.resent).length,
    compactAcrossSteps: transfers.filter(row => row.compact && !row.resent && row.tick - row.fromTick > 500).length,
    missingBase: transfers.filter(row => row.resent).length, elapsed: stats(transfers.map(row => row.ms)) };
  const switched = values['switch-leader'] && await switchLeader([a, b], coordinator.node, follower.node);
  const replicaRows = Object.fromEntries(['fishes', 'chars', 'breeding', 'contacts', 'travel', 'ops', 'scenes']
    .map(field => [field, stats(received.flatMap(row => row.rows ? [row.rows[field]] : []))]));
  const report = JSON.stringify({ count, realBackup: Boolean(backup), browserVersion: browsers[0].version(),
    ...(channels && { channels, browserVersions: browsers.map(browser => browser.version()) }), cold, joinedMs: joined - joining, settledMs: recent - joining, steadyMs: ended - recent,
    saved, liveWire, browserProcesses: browsers.length, graphics, ...(windows && { windows }), traceClockSkewMs, traceClockCalibration, worldStart,
    agreedSteps: agreed.length, matchedProofs, commonCheckpoint, checkpointError,
    bundledArchives: new Set(follower.receives.filter(sampled).flatMap(row => row.bundled || [])).size,
    separateArchiveMessages: follower.receives.filter(row => sampled(row) && row.kind === 'archiveChunk').length,
    ...(switched ? { switched } : {}),
    repairs: pages.map(page => ({ leader: page.node === page.leader,
      requested: page.repairs.filter(sampled).map(row => ({ afterMs: row.at - recent, correlated: row.correlated })),
      incoming: page.receives.filter(row => row.kind === 'merge' && sampled(row)).map(row => ({ afterMs: row.startAt - recent, ms: row.ms })) })),
    archiveRounds: rounds.map(({ at, tick, deliveredAt, submittedAt, acceptedTick }) => ({
      afterMs: at - recent, tick, submittedAfterMs: submittedAt - recent, acceptedTick, deliveredAfterMs: deliveredAt - recent })), archiveError,
    leaderProgress, followerProgress, stepComplete, stepStages, bothDisplays: confirmed, schedule, slowestStep: committed.reduce((slowest, row) =>
      !slowest || row.ms > slowest.ms ? row : slowest, null), stepSamples: requests, replicaRows,
    requestGaps: stats(requests.slice(1).map((row, index) => row.startAt - requests[index].startAt)),
    stepGaps: stats(leaderSteps.slice(1).map((step, index) => step.at - leaderSteps[index].at)),
    tickGaps: [...new Set(leaderSteps.slice(1).map((step, index) => step.tick - leaderSteps[index].tick))],
    receiveCount: received.length, deltaCount: received.filter(event => event.delta).length, fullUpdates, receiveMs: stats(received.map(event => event.ms)),
    followerSteps: actualSteps.length, sendToMessageMs: stats(sendToMessage), sendToCommittedMs: stats(appliedAfterSend), sendToFinishedMs: stats(transport),
    followerStepGaps: stats(actualSteps.slice(1).map((step, index) => step.at - actualSteps[index].at)),
    followerTickGaps: stats(actualSteps.slice(1).map((step, index) => step.tick - actualSteps[index].tick)),
    longestFollowerGap: gapDetails(actualSteps, coordinator, follower),
    receiveTickGaps: [...new Set(received.slice(1).map((event, index) => event.after - received[index].after))],
    helloMs: pages.map(page => page.merges.filter(event => event.type === 'hello').map(event => event.ms)), ...(values.drop ? { dropped, recovered, resumeMs } : {}),
    summaries, profileStartedAt, profileSummary, errors }, null, 2);
  if (values.report) await writeFile(values.report, report + '\n');
  console.log(report);
  if (traces) assert(traceClockSkewMs !== undefined, '缺少有效的观察前后宿主时钟校准，或两端偏差上界超过 1 毫秒，本次跨端耗时不可用');
  assertProgress(leaderProgress, ended - recent, '主端');
  if (dropSteps > 1 && resumed && resumeSent) {
    // Keep the full physical gap in the report. Check normal continuity up to
    // the blackout and again from the first publication actually available.
    const before = actualSteps.filter(row => row.tick < dropped[0].tick), after = actualSteps.filter(row => row.tick >= resumedTick);
    assert(before.length && before.at(-1).tick === dropped[0].tick - 500, '漏发前的最后一步应已提交');
    const prior = progress(before, recent, dropped[0].at), following = progress(after, resumeSent.at, ended);
    assertProgress({ ...followerProgress, maxUncommittedMs: Math.max(prior.maxUncommittedMs, following.maxUncommittedMs) }, ended - recent, '跟随端可收包期间');
  } else assertProgress(followerProgress, ended - recent, '跟随端');
  assert(leaderSteps.slice(1).every((step, index) => step.tick - leaderSteps[index].tick === 500), '生态步时间跳跃');
  assert(actualSteps.slice(1).every((step, index) => step.tick > actualSteps[index].tick && (step.tick - actualSteps[index].tick) % 500 === 0), '跟随端收到非半秒边界的世界步');
  if (values.drop) assert(recovered, '跟随端应跳过未发布的更新并继续提交');
  if (values.drop && archiveRounds) {
    assert(dropped.length > dropSteps, '归档必须实际重发已漏掉的同一步');
    assert.equal(follower.repairs.filter(sampled).length, 0, '已知伙伴漏收的变化应直接补齐');
    assert(resumeMs >= 0 && resumeMs < 500, '首个恢复发布的更新应在下一次半秒结算前完成提交');
    assert(!follower.receives.some(row => sampled(row) && row.kind === 'merge'), '直连伙伴应在原有实时通道恢复');
  }
  if (values['plain-live']) assert(liveWire.plain > 0 && liveWire.compact === 0 && liveWire.missingBase === 0, '旧版应继续接收原实时分块');
  if (forgotten) assert(await forgotten && liveWire.missingBase === 1 && liveWire.plain > 0 && liveWire.compact > 0, '遗失版本后应先重放原分块再恢复紧凑发送');
  if (expectedFull !== undefined) assert.equal(fullUpdates, expectedFull, '测试区间的定期全量同步次数不符');
  assert(pages.every(page => page.peers === 1), '两端在观测结束时仍应直连');
  assert(summaries.every(page => page.frames.n >= Math.min(20, Math.max(1, Math.floor(seconds * page.effectiveTargetFps) - 1)) &&
    page.noFish === 0 && page.rejected === 0), '画面中断或接收拒绝');
  assert.deepEqual(errors, []);
  assert.equal(stepStages.requestToAuthority.missing, 0, '完成的生态请求缺少权威状态写入时间');
  assert(!archiveError && rounds.length === archiveRounds && rounds.every(round => sampled(round) && round.deliveredAt <= ended),
    archiveError || '至少一轮归档未在采样期间传递');
  if (archiveRounds && !values.drop && !values['forget-live-base'] && !values['plain-live']) {
    assert(!pages.some(page => page.repairs.some(sampled)), '完整存档直连归档时误报缺少记录，触发了补拉');
  }
  assert(!checkpointError, checkpointError);
  if (commonCheckpoint) assert.deepEqual(commonCheckpoint[0], commonCheckpoint[1], '实际提交到两端的同一步完整世界不同');
  if (checkRates) {
    assert(commonCheckpoint, '两种帧率下须核对两端同一步完整世界');
    for (const page of summaries) {
      if (page.selectedFps === null && !archiveRounds && !values.drop) {
        assert.deepEqual(page.stepDraws.missing, [], '默认帧率漏画结算步');
        assert.deepEqual(page.stepDraws.repeated, [], '默认帧率在同一结算步重复绘制');
      }
      if (traces && page.selectedFps === null) assert.equal(page.framesBetweenSteps, 0, '默认端应显示已结算的鱼元坐标');
      if (traces && page.selectedFps > 1000 / step && !backup) {
        assert(page.framesBetweenSteps > 0, '高帧率端未实际显示过两步之间的鱼元位置');
      }
      if (page.selectedFps !== null) {
        assert(page.drawnFps <= page.selectedFps * 1.05 + 1 / seconds, '实际绘制频率超过个人设置');
        if (!backup && !archiveRounds) {
          const available = Math.min(page.screenFps, page.selectedFps);
          assert(page.drawnFps >= available * .9 - 1 / seconds, '实际绘制频率低于所选帧率与屏幕能力');
        }
      }
    }
  }
  const observationSeconds = (ended - recent) / 1000;
  if (strictBudget) assert(schedule.unpresented.length === 0 && confirmed.missing === 0 &&
    commonCheckpoint && agreed.length === requests.length && matchedProofs === agreed.length &&
    stepComplete.n >= 9 && stepComplete.n === stepComplete.requested &&
    requests.slice(1).every((row, i) => row.tick - requests[i].tick === 500) && summaries.every(page => page.draw.over20 === 0 &&
    cadenceWithinBudget(page, page.selectedFps, observationSeconds) && page.requestToConfirmedFrame.requestsWithoutObservedFrame === 0) &&
    (!values['refresh-budget'] || confirmed.over20 === 0 && stepComplete.over20 === 0 && summaries.every(page => page.requestToConfirmedFrame.over20 === 0)) &&
    (!values['commit-budget'] || confirmed.afterCommit.missing === 0 && confirmed.afterCommit.over20 === 0),
    '检查采样报告中的逐步提交、首帧及所选帧率的呈现间隔：' + JSON.stringify({
      unpresented: schedule.unpresented, missingFirstFrame: confirmed.missing, firstFrameOver20: confirmed.over20,
      slowestFirstFrameMs: confirmed.max, commitOver20: stepComplete.over20,
      afterCommit: confirmed.afterCommit,
      pages: summaries.map(page => ({ rate: page.selectedFps ?? '默认', drawOver20: page.draw.over20,
        cadencePassed: cadenceWithinBudget(page, page.selectedFps, observationSeconds), maxPresentationGapMs: page.presented.max,
        maxMotionGapMs: page.visibleMotion.max }))
    }));
}

async function switchLeader(pages, oldLeader, newLeader) {
  const actors = await Promise.all(pages.map(page => page.evaluate(() => denseSurvey().node)));
  const source = pages[actors.indexOf(oldLeader)], next = pages[actors.indexOf(newLeader)];
  const reward = await source.evaluate(() => denseSendPendingReward());
  await next.waitForFunction(id => densePendingReward(id), reward.id, { polling: 25, timeout: 5000 });
  const before = await Promise.all(pages.map(page => page.evaluate(() => denseSurvey().tick)));
  await Promise.all(pages.map(page => page.evaluate(old => denseReplaceLeaderVisibility(old), oldLeader)));
  await Promise.all(pages.map(page => page.waitForFunction(({ newLeader, tick }) => {
    const state = denseSurvey();
    return state.leader === newLeader && state.tick >= tick + 1500 && state.peers === 1;
  }, { newLeader, tick: Math.max(...before) }, { polling: 100, timeout: 15000 })));
  await Promise.all(pages.map(page => page.waitForFunction(({ id, proof }) => denseAcceptedProof(id) === proof,
    reward, { polling: 50, timeout: 10000 })));
  return { pendingOperation: reward.id, progressed: await Promise.all(pages.map(page => page.evaluate(() => denseSurvey().tick))).then(ticks => ticks.map((tick, i) => tick - before[i])) };
}

async function runArchiveRounds(count, leader, follower, known) {
  const written = new Set(known), rounds = [];
  const start = observationNow();
  for (let i = 0; i < count; i++) {
    // Exercise a burst of adjacent archives, then repeat during the following
    // part of the run so later saves and heartbeats overlap archive traffic too.
    const group = Math.floor(i / 3), groups = Math.ceil(count / 3);
    const due = start + seconds * 1000 * group / groups + 1000 * (i % 3 + 1);
    await pause(Math.max(0, due - observationNow()));
    const round = await leader.evaluate(([serial, dropStep]) => denseArchiveRound(serial, dropStep),
      [100000 + i, values.drop && i === Math.min(1, count - 1)]);
    assert(!written.has(round.id), '本轮归档重复使用了旧包');
    written.add(round.id);
    await follower.waitForFunction(id => denseHasArchive(id), round.id, { polling: 100, timeout: 12000 });
    rounds.push({ ...round, deliveredAt: observationNow() });
  }
  return rounds;
}

function profileTimes(profile) {
  const names = new Map(profile.nodes.map(({ id, callFrame: frame }) => [id, `${frame.functionName || '(anonymous)'} ${frame.url ? frame.url.split('/').at(-1) + ':' + (frame.lineNumber + 1) : ''}`.trim()]));
  const time = new Map();
  for (const [index, sample] of profile.samples.entries()) {
    const name = names.get(sample);
    if (name !== '(idle)') time.set(name, (time.get(name) || 0) + profile.timeDeltas[index]);
  }
  return [...time].sort((a, b) => b[1] - a[1]).slice(0, 20).map(([name, microseconds]) => ({ name, estimatedMs: Math.round(microseconds / 1000) }));
}

withLaunchers((urls, assets) => main(urls, assets).catch(async error => {
  console.error(error, errors);
  for (const page of observed) {
    try { console.error(await page.evaluate(() => {
      const state = window.denseSurvey?.();
      return { toast: document.querySelector('#toast')?.textContent, network: document.querySelector('#networkStatus')?.textContent, notice: document.querySelector('#startupNotice')?.textContent?.trim(),
        state: state && { fish: state.fish, lastFrame: state.frames.at(-1), steps: state.steps.length, peers: state.peers, logs: state.logs, recentReceives: state.receives.slice(-3) } };
    })); } catch { }
  }
  throw error;
}).finally(async () => {
  await Promise.allSettled(browsers.map(browser => browser.close()));
})).catch(error => { console.error(error); process.exitCode = 1; }).finally(async () => {
  await Promise.allSettled(children.map(async child => {
    if (!child.pid || child.exitCode !== null || child.signalCode !== null) return;
    const exited = once(child, 'exit');
    if (child.kill()) await exited;
  }));
});
