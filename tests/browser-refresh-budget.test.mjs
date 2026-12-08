import assert from 'node:assert/strict';
import test from 'node:test';
import { readPresentations, frameSummary, bothDisplays, scheduledSteps, matchStepStarts, calibrateTraceClock, traceClockSkew } from './browser-refresh-budget.cjs';
import { decodeGraphicsTrace, readGraphicsEvents } from './offscreen-presentation.cjs';
import budget from './browser-refresh-budget.cjs';
import { applyResult } from '../www/simulation-client.js';
import { SimulationRows } from '../www/simulation-rows.js';

test('鱼位采样只读已提交的坐标，不展开后台鱼记录', () => {
  const world = { data: { fishes: { a: { x: 1, y: 2, facing: 1 } } }, foodRevision: 0 };
  const patch = applyResult(world, { foodRevision: 0, patch: { values: { tick: 500 }, tables: {
    fishes: { set: [0], remove: [], motion: Float64Array.of(3, 4, -1, 0, 0) }
  } } }, ['a']);
  const frame = patch.tables.fishes.frame;
  assert.deepEqual(JSON.parse(budget.fishPositionWitness(world, patch, SimulationRows)), ['a', 3, 4, -1]);
  assert.equal(frame.records, undefined);

  Object.defineProperty(world.data.fishes, 'a', { value: { x: 5, y: 6, facing: 1 } });
  assert.deepEqual(JSON.parse(budget.fishPositionWitness(world, patch, SimulationRows)), ['a', 5, 6, 1]);
});

test('确认采样结束时只读取两条绘制路径的末帧，避免重读正在计时的帧', () => {
  const pageFrames = new Array(1800), ownerFrames = new Array(1800);
  for (const frames of [pageFrames, ownerFrames]) {
    Object.defineProperty(frames, 0, { get() { throw new Error('不应读取已经采集的帧'); } });
  }
  pageFrames[1799] = { at: 110, visible: 1 };
  ownerFrames[1799] = { at: 100, visible: 1 };
  assert.equal(budget.hasPaint(pageFrames, ownerFrames, 106), true);
  assert.equal(budget.hasPaint(ownerFrames, pageFrames, 106), true);
  assert.equal(budget.hasPaint(pageFrames, ownerFrames, 111), false);
  assert.equal(budget.hasPaint([], [], 0), false);
  assert.equal(budget.hasPaint([{ at: 50, visible: 1 }, { at: 100, visible: 0 }], []), true);
  assert.equal(budget.hasPaint([{ at: 50, visible: 0 }], []), false);
});

test('采样器封存不到一批的尾帧时保持原绘制顺序且不会重复上报', () => {
  const batches = [], frames = budget.ownerFrameBatch(rows => batches.push(rows));
  for (let i = 0; i < 19; i++) frames.push(i);
  frames.flush();
  frames.flush();
  assert.equal(frames.length, 19);
  assert.deepEqual(batches.flat(), Array.from({ length: 19 }, (_, i) => i));
  assert.equal(batches.at(-1).length, 3);
});

test('采样批次转移每帧独立的坐标缓冲，保留精确鱼元编号及坐标', () => {
  const world = { data: { tick: 500, fishes: {} } }, batches = [];
  const paintedFish = Array.from({ length: 191 }, (_, id) => ({ id }));
  const renderer = { draw() {}, width: 300, height: 100, paintedSize: 1, paintedFish,
    paintedCoordinates: Float64Array.from(paintedFish.flatMap(({ id }) => [id + 3.125, 4.25])) };
  const frames = budget.ownerFrameBatch((rows, transfer) => {
    assert.equal(transfer.length, rows.length);
    batches.push(structuredClone(rows, { transfer }));
    assert(transfer.every(buffer => buffer.byteLength === 0));
  });
  budget.recordDraw(renderer, frames, 'A', true);
  renderer.draw(world);
  renderer.paintedCoordinates[0] = 3.625;
  renderer.draw(world);
  frames.flush();
  const [first, second] = batches[0].map(row => row.poses);
  assert.equal(first.length, 191 * 3);
  assert.equal(second.length, first.length);
  assert.deepEqual(first.slice(0, 3), Float64Array.of(0, 3.125, 4.25));
  assert.deepEqual(second.slice(0, 3), Float64Array.of(0, 3.625, 4.25));
  assert.deepEqual(second.slice(-3), Float64Array.of(190, 193.125, 4.25));
});

test('默认海景逐步只有一帧，重复绘制和少一步分别计数', () => {
  const requests = [500, 1000, 1500].map(tick => ({ tick, committed: true }));
  const frames = [0, 500, 500, 1500, 2000].map(tick => ({ tick, visible: 1 }));
  assert.deepEqual(budget.stepDraws(frames, requests), { expected: 3, missing: [1000], repeated: [500] });
});

test('画布读数对照同一结算步的鱼元位置，可以识别尚在两步之间的游动', () => {
  const world = { data: { tick: 500, fishes: { f: { x: 15, y: 4, facing: -1 } } } };
  const paths = new Map([['f', 8]]);
  const renderer = { draw() {}, width: 100, height: 100, frameRate: 30, swimIndex: () => paths,
    paintedSize: 1, paintedFishOwners: ['f'], paintedFish: [{ id: 'c', x: 1, y: 3 }],
    paintedCoordinates: [13, 6], screen(x, y) { return { x, y }; } };
  const frames = [];
  budget.recordDraw(renderer, frames, 'A', true, false, true);
  for (const [x, y] of [[13, 6], [13.5, 6.5], [13.5, 6], [14, 7]]) {
    renderer.paintedCoordinates = [x, y];
    renderer.draw(world);
  }
  assert.deepEqual(frames.map(row => row.intermediateFishCells), [1, 1, 1, 0]);
  assert.deepEqual(frames.map(row => row.stepMotionVisible), [false, false, true, true]);
});

test('采样用真实提交的位置列核对鱼元，无需在画布提交前展开整条鱼记录', () => {
  const fishes = { get f() { throw new Error('此鱼已写入位置列'); } };
  const world = { data: { tick: 500, fishes } };
  const renderer = { draw() {}, width: 100, height: 100, paintedSize: 1, paintedFishOwners: ['f'],
    paintedFish: [{ id: 'c', x: 1, y: 3 }], paintedCoordinates: [14, 7], screen(x, y) { return { x, y }; } };
  const slots = { current: () => ({ at: () => ({ index: 0, frame: { readPose(_index, out) {
    return Object.assign(out, { x: 15, y: 4, facing: -1 });
  } } }) }) };
  const frames = [];
  budget.recordDraw(renderer, frames, 'A', true, false, true, undefined, slots);
  renderer.draw(world);
  renderer.paintedCoordinates[0] += 0.5;
  renderer.draw(world);
  assert.deepEqual(frames.map(row => row.intermediateFishCells), [0, 1]);
});

test('没有抽到游动鱼元时仍须核对画面里的那条轨迹', () => {
  const world = { data: { tick: 500, fishes: { f: { x: 15, y: 4, facing: 1 }, idle: { x: 10, y: 4, facing: 1 } } } };
  const paths = new Map([['f', 5]]);
  const cells = Array.from({ length: 192 }, (_, id) => ({ id, x: 0, y: 0 }));
  const renderer = { draw() {}, width: 100, height: 100, frameRate: 30, swimIndex: () => paths,
    paintedSize: 1, paintedFish: cells, paintedFishOwners: cells.map(({ id }) => id === 1 ? 'f' : 'idle'),
    paintedCoordinates: Float64Array.from(cells.flatMap(({ id }) => [id === 1 ? 14 : 10, 4])),
    screen(x, y) { return { x, y }; } };
  const frames = [];
  budget.recordDraw(renderer, frames, 'A', true, false, true);
  renderer.draw(world);
  renderer.paintedCoordinates[2] = 14.5;
  renderer.draw(world);
  assert.deepEqual(frames.map(row => row.stepMotionVisible), [false, true]);
  assert(frames.every(row => row.poses.length === 96 * 3));
});

test('默认节奏严格核对逐步画面，高帧节奏还需连续达到 20 毫秒目标', () => {
  const normal = { n: 50, over20: 0, startCovered: true, endCovered: true };
  const page = { screenFps: 160, presentedFps: 120, presented: { ...normal, over20: 50 }, visibleMotion: { ...normal, over20: 40 },
    stepDraws: { expected: 20, missing: [], repeated: [] } };
  assert.ok(budget.cadenceWithinBudget(page, null));
  assert.ok(!budget.cadenceWithinBudget(page, 120, 10));
  page.stepDraws.missing = [1000];
  assert.ok(!budget.cadenceWithinBudget(page, null));
  page.presented = page.visibleMotion = normal;
  assert.ok(budget.cadenceWithinBudget(page, 120, 10));
});

test('每秒实际呈现 20 帧不能通过 30 帧设置，即使相邻画面间隔都在容许范围', () => {
  const page = { screenFps: 60, presentedFps: 20, presented: { n: 120, max: 50, startCovered: true, endCovered: true } };
  assert.equal(budget.cadenceWithinBudget(page, 30, 6), false);
  page.presentedFps = 30;
  assert.equal(budget.cadenceWithinBudget(page, 30, 6), true);
});

test('连续多轮的图层跟踪可跨块读取，保留原始帧编号并拒绝截断', async () => {
  const event = { name: 'Graphics.Pipeline', args: { chrome_graphics_pipeline: { step: 'STEP_DRAW_AND_SWAP', display_trace_id: 0 }, text: '}"[\\' } };
  const source = JSON.stringify({ traceEvents: [event] }).replace('"display_trace_id":0', '"display_trace_id":9223372036854775701');
  const result = await readGraphicsEvents([...source]);
  assert.deepEqual(result, decodeGraphicsTrace(source));
  await assert.rejects(readGraphicsEvents([source.slice(0, -2)]), /截断/);
});

test('只采入场时仍按相同步号核对双方实际提交，并保留未提交和旧通道', () => {
  const requests = [500, 1000, 1500].map(tick => ({ tick, agreed: true, committed: true }));
  const peers = [{ tick: 500, agreed: true, committed: true }, { tick: 1000, agreed: true, committed: false }];
  matchStepStarts(requests, peers);
  assert.equal(requests[0].peerSteps[0].committed, true);
  assert.equal(requests[1].peerSteps[0].committed, false);
  assert.equal(requests[2].peerSteps, undefined);
  assert.equal(requests[0].peerSteps[0].startFromHost, undefined);
  assert.equal(requests[0].traceAt, undefined);
});

test('两段宿主单调时钟夹测交叉验证偏移，并拒绝缺失或矛盾的标记', () => {
  const sample = (id, ts, low, high) => [
    { name: 'clock_sync', ph: 'c', ts, args: { sync_id: 'tide.clock.' + id } },
    { id: 'tide.clock.' + id, kind: 'native', before: ts + low, after: ts + high },
  ];
  const rows = [sample('a', 1000, 12, 50), sample('b', 1200, 20, 60),
    sample('c', 100000, 30, 70), sample('d', 100200, 10, 60)];
  const events = rows.map(([event]) => event);
  const brackets = { before: rows.slice(0, 2).map(row => row[1]), after: rows.slice(2).map(row => row[1]) };
  const clock = calibrateTraceClock(events, brackets);
  assert.deepEqual(clock.intersection, [28, 52]);
  assert.deepEqual(clock.bounds, [18, 62]);
  assert.deepEqual(clock.traceRange, [1200, 100000]);
  assert.equal(clock.driftUs, 44);
  assert.equal(traceClockSkew([clock, clock]), .046);
  assert.equal(calibrateTraceClock(events.slice(0, 3), brackets), undefined);
  assert.equal(calibrateTraceClock(events.concat(events[0]), brackets), undefined);
  assert.equal(calibrateTraceClock(events, { ...brackets, after: brackets.after.map(row => ({ ...row, before: row.before + 200, after: row.after + 200 })) }), undefined);
  assert.equal(traceClockSkew([clock, undefined]), undefined);
  assert.equal(traceClockSkew([clock, { ...clock, bounds: [1000, 1020] }]), undefined);
  const pageEvents = events.map(event => ({ name: event.args.sync_id, ts: event.ts - 75, args: { data: { callTime: event.ts } } }));
  const pageBrackets = Object.fromEntries(Object.entries(brackets).map(([phase, entries]) =>
    [phase, entries.map(row => ({ ...row, kind: 'page' }))]));
  assert.deepEqual(calibrateTraceClock(pageEvents, pageBrackets), clock);
});

test('计入独立夹测上界，名义20毫秒以内的真实同一步也可能超时', () => {
  const clocks = [{ offsetUs: 25, bounds: [0, 50], traceRange: [0, 80000] },
    { offsetUs: 5, bounds: [-20, 30], traceRange: [0, 80000] }];
  const requests = [{ tick: 500, marker: 0, agreed: true, committed: true }];
  const peers = [{ tick: 500, marker: 0, agreed: true, committed: true }];
  matchStepStarts(requests, peers,new Map([[0, 10000]]), new Map([[0, 10001]]), clocks);
  assert.equal(requests[0].traceAt, 10006);
  assert.deepEqual(requests[0].traceStartBounds, [9980, 10032]);
  for (const [i, node] of ['host','peer'].entries()) {
    const rows = [{ tick: 500, at: 35, traceTs: 29970, drawStartTs: 28000, drawEndTs: 29000, poses: ['鱼', 4, 6] }];
    frameSummary({ node, leader: 'host', frames: [], steps: [] }, { drawn: [], rows, moving: [], clock: clocks[i] }, 0, 100, [], requests);
  }
  const report = bothDisplays(requests);
  assert.equal(report.over20, 1);
  assert.equal(report.max, 20.041);
  assert.equal(report.slowest.host.presented, 19.989);
  const missing = [{ tick:500, marker:0, agreed: true, committed:true }];
  matchStepStarts(missing, peers, new Map([[0,10000]]), new Map([[0,10001]]), [clocks[0], undefined]);
  assert.equal(missing[0].traceAt, undefined);
  assert.equal(bothDisplays(missing).missing, 1);
});

test('独立画布必须找到同一子图层与实际合成器呈现', () => {
  const worker = (name, ts) => ({ name, ts, pid: 1, tid: 2, tts: ts, args: { data: { callTime: ts } } });
  const viz = (name, ts, fields = {}) => ({ name, ts, pid: 3, tid: 4, ...fields });
  const pipeline = (step, ts, fields) => viz('Graphics.Pipeline', ts, { dur: 30, args: { chrome_graphics_pipeline: { step, ...fields } } });
  const child = '9223372036854775701', other = '9223372036854775702', display = '21';
  const trace = [worker('tide.refresh.A.owner.0.start', 1000), worker('tide.refresh.A.owner.0.end', 2000),
    worker('CanvasResourceDispatcher::DispatchFrame', 2010),
    pipeline('STEP_RECEIVE_COMPOSITOR_FRAME', 2015, { surface_frame_trace_id: child, frame_sink_id: { frame_sink_client_id: 6, frame_sink_id: 2147483648 } }),
    pipeline('STEP_DRAW_AND_SWAP', 2020, { display_trace_id: display }),
    pipeline('STEP_SURFACE_AGGREGATION', 2025, { display_trace_id: display, aggregated_surface_frame_trace_ids: [other, child] }),
    viz('Graphics.Pipeline.DrawAndSwap', 2030, { ph: 'b', id2: { local: '0x1' } }),
    viz('Graphics.Pipeline.DrawAndSwap', 8000, { ph: 'e', id2: { local: '0x1' } }), viz('Display::FrameDisplayed', 8000)];
  const raw = JSON.stringify(trace).replace(/"(922337203685477570[12]|21)"/g, '$1');
  const events = decodeGraphicsTrace(raw), page = { page: 'A', node: 'A', leader: 'A',
    frames: [{ at: 1, tick: 500, sequence: 0, owner: true, poses: [1, 20, 30] }] };
  const shown = readPresentations(events, page, 0, 15);
  assert.equal(shown.rows[0].traceTs, 8000);
  const requests = [{ tick: 500, traceAt: 0, committed: true }];
  frameSummary(page, shown, 0, 15, [], requests);
  assert.deepEqual(requests[0].display.host.compositor, {
    drawToSubmission: .01, submissionToReceive: .005, receiveToAggregate: .01, aggregateToPresentation: 5.975
  });
  assert.equal(readPresentations(events.slice(0, -1), page, 0, 15).rows.length, 0);
  events[7].args = { status: 'canceled' };
  assert.equal(readPresentations(events, page, 0, 15).rows.length, 0);
  delete events[7].args;
  events[5].args.chrome_graphics_pipeline.aggregated_surface_frame_trace_ids.pop();
  assert.equal(readPresentations(events, page, 0, 15).rows.length, 0);
});

test('低延迟主线程画布不能拿先于自身提交的页面回执验收', () => {
  const worker = (name, ts, args = {}, ph) => ({ name, ts, pid: 1, tid: 2, args, ph });
  const page = { page: 'A', surface: { desynchronized: true }, frames: [{ sequence: 0, at: 1.1, poses: [1, 4, 7] }] };
  const blink = [worker('AnimationFrame', 1000, { id: 4 }, 'b'),
    worker('tide.refresh.A.0.start', 1100, { data: { callTime: 1100 } }),
    worker('tide.refresh.A.0.end', 2000, { data: { callTime: 2000 } }),
    worker('AnimationFrame', 2020, { id: 4 }, 'e'), worker('AnimationFrame::Presentation', 2100, { id: 4 })];
  const frames = [...blink, worker('CanvasResourceDispatcher::DispatchFrame', 2120),
    { name: 'Graphics.Pipeline', ts: 2200, pid: 3, tid: 4, args: { chrome_graphics_pipeline: {
      step: 'STEP_RECEIVE_COMPOSITOR_FRAME', surface_frame_trace_id: '-1', frame_sink_id: { frame_sink_client_id: 6, frame_sink_id: 2147483648 }
    } } }, { name: 'Display::FrameDisplayed', ts: 8250, pid: 3, tid: 4 }];
  assert.equal(readPresentations(blink, { ...page, surface: { desynchronized: false } }, 0, 15).rows[0].traceTs, 2100);
  assert.equal(readPresentations(blink, page, 0, 15).rows.length, 0);
  const unverified = readPresentations(frames, page, 0, 15);
  assert.equal(unverified.rows.length, 0);
  assert.equal(unverified.unverifiedCanvas, 1);
  assert.equal(readPresentations(frames, { ...page, surface: undefined }, 0, 15).rows.length, 0);
});

test('双端本地结算从最先发起的请求计时，遗漏对方的时标或确认均不能通过', () => {
  const requests = [500, 1000, 1500, 2000].map((tick, sequence) => ({ tick, sequence, agreed: sequence > 0 }));
  const peers = [{ tick: 1000, sequence: 4, agreed: true, committed: true },
    { tick: 2000, sequence: 5, agreed: true, committed: true }];
  matchStepStarts(requests, peers, new Map([[0, 900], [1, 10000], [2, 20000], [3, 30000]]), new Map([[4, 6000]]));
  assert.deepEqual(requests.map(r => r.traceAt), [900, 6000, undefined, undefined]);
  assert.equal(requests[1].peerSteps[0].startFromHost, -4);
});

test('从实际呈现的同一鱼元坐标核实游动，切换可见鱼元不会伪造运动', () => {
  const frames = [
    ['甲', 1, 3], ['乙', 1, 3], ['乙', 1, 3, '丙', 8, 9], ['丙', 8, 9, '乙', 1.125, 3]
  ].map((poses, sequence) => ({ sequence, at: sequence * 10, poses }));
  const events = frames.flatMap(({ sequence: id }) => {
    const at = id * 10000;
    return [
      { name: 'AnimationFrame', ph: 'b', ts: at, args: { id } },
      ...['start', 'end'].map((phase, i) => ({
        name: `tide.refresh.A.${id}.${phase}`, ts: at + i + 1, args: { data: { callTime: at + i + 1 } }
      })),
      { name: 'AnimationFrame', ph: 'e', ts: at + 3, args: { id } },
      { name: 'AnimationFrame::Presentation', ts: at + 4, args: { id } }
    ].map(event => ({ ...event, pid: 1, tid: 2 }));
  });
  // A scheduling delay inside the mark widens just that observation.
  frames[2].beforeMark = frames[2].at;
  frames[2].at += 2;
  frames[2].afterMark = frames[2].at;
  const { rows, moving, clockOffsets } = readPresentations(events, { frames, page: 'A' }, 0, 40);
  assert.ok(clockOffsets[0] < 0 && clockOffsets[1] > 0 && clockOffsets[1] - clockOffsets[0] <= .201);
  assert.equal(rows.length, 4);
  assert.deepEqual(moving.map(frame => frame.sequence), [3]);
  frames[2].beforeMark = frames[2].at;
  assert.equal(readPresentations(events, { frames, page: 'A' }, 0, 40).clockOffsets, undefined);
});

test('按海洋的半秒时钟计数，采样首尾从未请求的步也算缺失', () => {
  const shown = { host: { presented: 12 }, peer: { presented: 15 } };
  const requests = [{ tick: 143, display: shown }, { tick: 1143, display: { host: shown.host } },
    { tick: 1643 }, { tick: 1643, display: shown }, { tick: 2643, display: shown }];
  assert.deepEqual(scheduledSteps(requests, 143, 500, 200, 2643), {
    expected: 4, unrequested: [643, 2143], unpresented: [643, 1143, 2143]
  });
});

test('刷新间隔包含跨过采样开始或结束时刻的长帧', () => {
  const frames = [84, 117, 134, 191].map(at => ({ at, draw: 2 }));
  const measured = frameSummary({ frames, steps: [] }, null, 100, 150);
  assert.deepEqual(measured.frames, {
    n: 3, min: 17, median: 33, p95: 57, p99: 57, max: 57,
    over20: 2, over20Pct: 66.67, startCovered: true, endCovered: true
  });
  assert.equal(measured.draw.n, 2);
});

test('窗口结束前一直没有新运动时保留停顿下限', () => {
  const frames = [110, 130].map(at => ({ at, draw: 2 }));
  const measured = frameSummary({ frames, steps: [] }, {
    drawn: [], rows: frames, moving: frames.slice(0, 1)
  }, 100, 150);
  assert.deepEqual(measured.visibleMotion, {
    n: 0, startCovered: false, endCovered: false, initialUnobservedMs: 10, finalUnobservedMs: 40
  });
});

test('请求到同一步确认画面的累计时间独立检查，并单独记录未显示步骤', () => {
  const frames = [{ at: 35, traceTs: 35000, tick: 500, draw: 2, drawToPresent: 15, poses: ['a', 3, 0] }];
  const commits = [{ at: 20, tick: 500 }];
  const requests = [{ traceAt: 3000, tick: 500, committed: true }, { traceAt: 600000, tick: 1000, committed: true }];
  const measured = frameSummary({ frames, steps: commits }, { drawn: [], rows: frames, moving: frames }, 0, 700, commits, requests);
  assert.equal(measured.authorityToVisibleMotion.max, 15);
  assert.equal(measured.requestToConfirmedFrame.max, 32);
  assert.equal(measured.requestToConfirmedFrame.over20, 1);
  assert.equal(measured.requestToConfirmedFrame.requestsWithoutObservedFrame, 1);
});

test('新步号带着旧鱼位的实际呈现不能提前结束计时', () => {
  const requests = [{ tick: 500, committed: true, traceAt: 10000 }];
  const old = { tick: 500, traceTs: 18000, drawStartTs: 16000, drawEndTs: 17000, poses: ['鱼', 4, 6], poseWitness: '旧位置' };
  const fresh = { ...old, traceTs: 33000, drawStartTs: 31000, drawEndTs: 32000, poseWitness: '新位置' };
  const page = { node: 'host', leader: 'host', frames: [], steps: [], poseWitnesses: [[500, '新位置']] };
  frameSummary(page, { drawn: [], rows: [old, fresh], moving: [] }, 0, 100, [], requests);
  assert.equal(requests[0].display.host.presented, 23);
  delete requests[0].display;
  frameSummary(page, { drawn: [], rows: [old], moving: [] }, 0, 100, [], requests);
  assert.equal(requests[0].display, undefined);
});

test('确认了新鱼位但画面仍在旧坐标时，等到实际游动才停止计时', () => {
  const request = { tick: 500, committed: true, traceAt: 10000 };
  const old = { tick: 500, traceTs: 18000, drawStartTs: 16000, drawEndTs: 17000,
    poses: ['鱼', 4, 6], poseWitness: '新位置', stepMotionVisible: false };
  const moving = { ...old, traceTs: 33000, drawStartTs: 31000, drawEndTs: 32000,
    poses: ['鱼', 4.5, 6], stepMotionVisible: true };
  const page = { node: 'host', leader: 'host', frames: [], steps: [], poseWitnesses: [[500, '新位置']] };
  frameSummary(page, { drawn: [], rows: [old, moving], moving: [] }, 0, 100, [], [request]);
  assert.equal(request.display.host.presented, 23);
});

test('同一步取较迟呈现的一端，任一端缺帧都算缺失', () => {
  const requests = [500, 1000, 1500].map(tick => ({ tick, committed: true, traceAt: tick * 1000 }));
  for (const [node, delays] of [['host', [18, 28, 9]], ['peer', [24, 11]]]) {
    const rows = delays.map((ms, i) => {
      const { tick, traceAt } = requests[i];
      return { tick, at: tick + ms, traceTs: traceAt + ms * 1000, drawStartTs: traceAt + 6000,
        drawEndTs: traceAt + 8000, poses: ['鱼', i, 0] };
    });
    frameSummary({ node, leader: 'host', frames: [], steps: [] }, { drawn: [], rows, moving: [] }, 0, 2000, [], requests);
  }
  const result = bothDisplays(requests);
  assert.equal(result.over20, 2);
  assert.equal(result.missing, 1);
  assert.equal(result.max, 28);
  assert.equal(result.slowest.tick, 1000);
  assert.deepEqual(result.slowest.host, { drawStart: 6, drawEnd: 8, presented: 28 });
  assert.equal(result.afterFirstDraw.host.max, 20);
  assert.equal(result.afterFirstDraw.peer.max, 16);
});

test('两端各从本地结算确认计时，拒绝先画后确认或缺少确认的画面', () => {
  const requests = [500, 1000, 1500].map(tick => ({ tick, committed: true, traceAt: tick * 1000 }));
  for (const [node, marks] of [['host', [8, 10, 11]], ['peer', [17, 24]]]) {
    const events = marks.map((delay, i) => ({ name: `tide.commit.${node}.${requests[i].tick}`,
      ts: requests[i].traceAt + delay * 1000, args: { data: { callTime: requests[i].traceAt + delay * 1000 } } }));
    const page = { page: node, node, leader: 'host', frames: [], steps: [] };
    const trace = readPresentations(events, page, 0, 2000);
    trace.rows = requests.map(({ tick, traceAt }) => ({ tick, at: tick + 36, traceTs: traceAt + 36000,
      drawStartTs: traceAt + 23000, drawEndTs: traceAt + 25000, poses: ['鱼', 1, 2] }));
    frameSummary(page, trace, 0, 2000, [], requests);
  }
  const result = bothDisplays(requests);
  assert.equal(result.max, 36);
  assert.equal(result.afterCommit.max, 28);
  assert.equal(result.afterCommit.n, 1);
  assert.equal(result.afterCommit.missing, 2);
});
