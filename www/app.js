import { CONFIG, clone, EYES, bounds, validGlyph, displayNick, chooseClaim } from './engine.js';
import { BinaryFeed } from './render/binary-feed.js';
import { migrateIndexedDBToNative, peekLegacyIndexedDBActor } from './ui/migrate.js';
import { DiagnosticLog } from './diagnostics.js';
import { SeaRenderHost } from './render/index.js';
import { observationCamera } from './render/view-adapter.js';
import { SeaFrames } from './frame-rate.js';
import { setupFrameRateControls } from './frame-rate-controls.js';
import { Creator } from './creator.js';
import { CHAT_FLOOR, orderedChats } from './chat.js';
import { mountLocalAIPanel } from './ai-panel.js';
import { DAY, shanghaiDay } from './fish-status.js';
import { defaultFishName, displayFishName } from './fish-profile.js';
import { SeaViewStore } from './ui/store.js';
import { ViewportController } from './ui/viewport-controller.js';
import { MyFishPanel, ChatPanel, PedigreePanel, chatLine, renderFishGender, renderBreeding, shortFishId } from './ui/panels.js';
import { normalizeInvite, encodeInvite, decodeInvite } from './invite.js';
import { wrapX } from './geography.js';
import { weatherAt, fishLifeText, storiesFor, storyText, returnStory } from './life.js';
import { memoryForCell, ancestralGlyph, ancestralText } from './easter-eggs.js';
import { activeEvent, eventSchedule, eventTitle, eventPosition, eventLetter, radioTranscript, eventNarration } from './random-events.js';
import { activeLegend, legendSchedule, legendTitle, legendPosition, capturedFish } from './legends.js';
import { POPULATION, illnessOf } from './population.js';
import { ArchiveStore, decodeArchive, assembleFragments } from './archive.js';
import { assetPlatformLabel, classifyPeerCompatibility, detectUpdateSource, formatUpdateBytes, normalizeAssetSuffix, pickHigherVersionPeers } from './update.js';

const $ = id => document.getElementById(id);
const PROFILE_STORAGE_KEY = 'fishcome.profileId';
const VALID_PROFILE_ID = /^[a-zA-Z0-9_-]{1,64}$/;
let world, identity, feed, meta, profileId = 'default', creator, mode = null, selected = null, histories = {}, known = [];
let peerStatus = {}, peerStatusVersion = 0, peerRefreshTimer;
let chatLimit = 80, olderChats = {}, archiveView, trackedFish = null, followBounds = null;
let lastChat = 0, status = '', progressAt = 0, lifeSince = Date.now(), lastLifeSeen = lifeSince, returnVisit = false, lifeMessage = null, myFishView = 'list';
let updateFrozen = false, updateRestarting = false, activeRestartTaskId = '', preparedUpdate = null, peerUpdateCandidate = '', activeUpdateTaskId = '', updatePollTimer = null, peerProbeBusy = false, updateStateSeq = 0;
let updateForcePendingAck = false, updateForceDraftAck = false, updateForceReason = '';
const availablePeerUpdates = new Map(), pending = new Set();
const tabInstanceId = crypto.randomUUID();
const updateChannel = typeof BroadcastChannel !== 'undefined' ? new BroadcastChannel('fishcome-update') : null;
const updatePeerWaiters = new Map();
const diagnostics = new DiagnosticLog();
let diagScanResult = null, scanSequence = 0, replacingCheckpoint = false;
const viewStore = new SeaViewStore();
const observeFromPanel = id => { $('myFishDialog').close(); focusFish(id); };
const myFishPanel = new MyFishPanel({ store: viewStore, onObserve: observeFromPanel });
const pedigreePanel = new PedigreePanel({ store: viewStore, onObserve: observeFromPanel });
const chatPanel = new ChatPanel({ authorNick });
const fishDate = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });

const renderer = new SeaRenderHost($('sea'), { onBackendChange(backend, reason) {
  if (reason === 'scene3d') {
    applyScene3d(false);
    toast('立体海景加载失败，当前使用平面海景');
  }
  pageFrames.refresh();
} });
const pageFrames = new SeaFrames(render, { readTick: () => world?.data.tick ?? 0 });
pageFrames.setActive(false);

function download(filename, data) {
  const url = URL.createObjectURL(new Blob([typeof data === 'string' ? data : JSON.stringify(data)], { type: 'application/json' }));
  const link = document.createElement('a');
  link.href = url; link.download = filename; link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
function authorNick(actor, fallback) { return (actor === identity?.actor ? identity.nick : world?.data.participants[actor] || displayNick(fallback)) || '匿名'; }
function toast(text) { $('toast').textContent = text; $('toast').hidden = false; clearTimeout(toast.timer); toast.timer = setTimeout(() => $('toast').hidden = true, 5000); }
function recordError(source, error) {
  diagnostics.record('warn', source, error?.message || error);
  if ($('diagnosticsDialog').open) renderDiagnosticsLogs();
}
function balance() { return identity ? world.wallet(identity.actor) : 20; }
function peerIds() { return peerStatus.peers || []; }
function setPeerStatus(next) {
  peerStatus = next || {};
  ++peerStatusVersion;
  const invites = peerStatus.known || [];
  const changed = invites.length !== known.length || invites.some((invite, i) => invite !== known[i]);
  known = invites;
  if (changed && window.tide) refreshPeerUpdates().catch(() => {});
}
async function refreshPeerStatus() {
  if (!feed) return;
  const version = ++peerStatusVersion;
  try {
    const next = await feed.getPeers();
    if (version !== peerStatusVersion) return;
    setPeerStatus(next);
    updateNetworkLabels();
  } catch (error) { recordError('network', error); }
}
function syncSeaView() { pageFrames.setRate(renderer.frameRate); pageFrames.refresh(); }
function updateHourProgress() {
  const remain = Math.max(0, 3600 - Math.floor((identity?.remainder || 0) + (performance.now() - progressAt) / 1000));
  $('hourProgress').textContent = `下一鱼元 ${String(Math.floor(remain / 60)).padStart(2, '0')}:${String(remain % 60).padStart(2, '0')}`;
}
function trackCommand(task) {
  pending.add(task);
  task.then(() => pending.delete(task), () => pending.delete(task));
  return task;
}
async function submit(payload) {
  if (updateFrozen || replacingCheckpoint) { toast('正在更新或恢复进度，请稍候'); return; }
  if (!identity?.nick) return;
  if (payload.cost > balance()) { toast('鱼元余额不足'); return; }
  try { await trackCommand(feed.sendCommand('op', payload)); }
  catch (error) { recordError('op', error); toast(error.message); }
}
function newArchiveStore() { return new ArchiveStore({ load: id => feed.getArchive(id) }); }
let archiveStore = newArchiveStore(), previousRoot, previousRoots;
let previousChats, lastStateTick;
async function loadArchiveStore(state) {
  const store = newArchiveStore(), chunks = [];
  for (const manifest of Object.values(state?.chunks || {})) {
    const encoded = await store.load(manifest.id);
    chunks.push({ manifest, encoded, raw: await decodeArchive(encoded, manifest) });
  }
  await assembleFragments(chunks);
  for (const chunk of chunks) await store.ingest(chunk, chooseClaim);
  return store;
}
function historyArchiveStore(card) { return loadArchiveStore(card.archives); }
function onState(next) {
  world = next; identity = feed.identity; histories = feed.histories || {};
  lastStateTick = world.data.tick;
  if (previousRoots && world.roots.some(root => previousRoots.has(root)) && world.roots.some(root => !previousRoots.has(root))) {
    toast('两片海合流了');
  }
  previousRoots = new Set(world.roots);
  setPeerStatus(feed.peers);
  progressAt = performance.now();
  if (previousRoot && !world.roots.includes(previousRoot)) {
    archiveStore = newArchiveStore(); olderChats = {}; chatLimit = 80; chatPanel.invalidate();
    stopObserving();
  }
  previousRoot = world.id;
  const chatIds = Object.keys(world.data.chats);
  if (previousChats?.size === chatIds.length && chatIds.some(id => !previousChats.has(id))) chatPanel.invalidate();
  previousChats = new Set(chatIds);
  archiveStore.manifests = world.data.archives?.chunks || {};
  world.archives = archiveStore;
  viewStore.resetWorld(world, identity.actor);
  renderer.worldChanged(world);
  pageFrames.setActive(true); pageFrames.committed();
  renderChat(); update({ refresh: false });
}
function onPose({ swims, sickFishIds, receivedAt }) {
  renderer.presentSwims(world, swims, receivedAt, sickFishIds);
  // Native full snapshots are followed by a pose for the same tick. The
  // snapshot already requested a draw; only a new pose tick wakes it again.
  if (world.data.tick !== lastStateTick) pageFrames.committed();
  updateHourProgress();
  if ($('myFishDialog').open) renderMyFishes();
  if (selected?.kind === 'fish') inspect(selected, false);
}

function updateCameraLabels() {
  syncSeaView();
  renderCameraLabels();
}
function renderCameraLabels() {
  $('depthLabel').textContent = `水深 ${Math.max(0, Math.round(renderer.camera.y))} 格 · ${renderer.camera.y < CONFIG.shallow ? '浅水区' : '深水区'}`;
  $('zoomLabel').textContent = Math.round(renderer.scale * 100) + '%';
  if (selected?.kind === 'fish') $('followFish').textContent = trackedFish === selected.id ? '停止跟随' : '跟随观察';
}
function update({ refresh = true } = {}) {
  if (!identity) return;
  viewStore.bindWorld(world, identity.actor);
  const counts = viewStore.getCounts(world);
  $('fishCount').textContent = counts.fish; $('sceneCount').textContent = counts.scene; $('balance').textContent = balance();
  updateHourProgress();
  $('worldLabel').textContent = world.roots.length > 1 ? `合流之海 · ${world.roots.length} 个起源` : '新生的海';
  updateNetworkLabels();
  if (refresh) updateCameraLabels();
  else renderCameraLabels();
  if ($('foodDialog').open) updateFoodBrush();
  if ($('creatorDialog').open) creator?.render();
  if ($('myFishDialog').open) renderMyFishes();
  if (selected) inspect(selected, false);
  renderLife();
}
function updateNetworkLabels() {
  $('online').textContent = peerIds().length + 1;
  $('networkStatus').textContent = status || (peerIds().length ? '伙伴已接入 · 世界由启动器共同维持' : '独自在线，也可以开始创作');
  if (world?.data.pendingChatGlyphs) $('networkStatus').textContent += ` · ${world.data.pendingChatGlyphs} 个聊天鱼元等待海底空位`;
  $('networkDetails').textContent = `直连邻居 ${peerIds().length}/8 · 已收 ${((peerStatus.received || 0) / 1024).toFixed(0)} KB · 已发 ${((peerStatus.sent || 0) / 1024).toFixed(0)} KB`;
}
function cancelMode() { mode = null; renderer.preview = null; queuedPreview = null; $('modeBanner').hidden = true; $('sea').style.cursor = 'grab'; syncSeaView(); }
function stopObserving() { selected = null; trackedFish = null; renderer.selected = renderer.selectedCell = renderer.observedFish = null; setInspectorVisible(false); syncSeaView(); }
function surfaceCamera() { const size = renderer.cell * renderer.scale; renderer.camera.y = (renderer.height / 2 - renderer.height * .27 + size / 2) / size; }
function placement(kind, cells, gender, name) { trackedFish = null; mode = { kind, cells, ...(kind === 'fish' ? { gender, name } : {}) }; $('modeBanner').textContent = `在空水域点击投放${kind === 'fish' ? '「' + name + '」' : '造景'} · 消耗 ${cells.length} 鱼元 · Esc 取消`; $('modeBanner').hidden = false; $('sea').style.cursor = 'crosshair'; }
function updateFoodBrush() {
  const ch = $('foodGlyphInput').value, valid = validGlyph(ch);
  $('foodGlyphInput').setCustomValidity(valid ? '' : '请输入一个中文、中文标点或 ASCII 鱼元，不能是空格');
  $('foodPreview').textContent = valid ? ch : '';
  $('foodPreview').style.color = $('foodColorInput').value;
  $('foodValidation').textContent = valid ? '从水面投放，吃到的鱼会保留这个字和颜色。' : '请输入一个中文、中文标点或 ASCII 鱼元，不能是空格。';
  $('foodValidation').style.color = valid ? '' : '#e9ac9e';
  $('foodCost').textContent = `每颗 1 鱼元 · 当前余额 ${balance()}`;
  $('placeFood').disabled = !valid || balance() < 1;
}
function feedMode() { if (!identity) return; if (balance() < 1) { toast('投食需要 1 鱼元余额'); return; } stopObserving(); cancelMode(); updateFoodBrush(); $('foodDialog').showModal(); }
function moveCameraToFish(fish, body, rect = viewportController.getObservationRect()) {
  renderer.camera = observationCamera(fish, body, renderer.camera, rect, renderer.width, renderer.height, renderer.cell * renderer.scale);
}
function focusFish(id, follow = false) {
  const fish = world.data.fishes[id]; if (!fish) { toast('这条鱼已不再存活'); renderMyFishes(); return; }
  cancelMode(); trackedFish = null; inspect({ kind: 'fish', id }); trackedFish = follow ? id : null;
  if (innerWidth <= 700) { document.querySelector('.chat').classList.add('collapsed'); $('collapseChat').textContent = '+'; }
  const rect = viewportController.getObservationRect(), body = followBounds = bounds(viewStore.getFishCells(world, id));
  renderer.zoom(Math.min(1.25, Math.max(1, renderer.scale), Math.max(80, rect.right - rect.left) / (renderer.cell * (body.width + 4)), Math.max(80, rect.bottom - rect.top) / (renderer.cell * (body.height + 4))));
  moveCameraToFish(renderer.fishPose(world, id, performance.now()), body); update();
}
function renderMyFishes() {
  if (!identity) return;
  viewStore.bindWorld(world, identity.actor);
  const fishes = viewStore.getMyFishes(world, identity.actor), total = viewStore.getOwnedCount(world, identity.actor);
  $('myFishCount').textContent = `${fishes.length} 条存活 · ${total - fishes.length} 条已消失`;
  $('myFishEmpty').hidden = !!fishes.length || myFishView !== 'list';
  if (myFishView === 'list') myFishPanel.render(world, identity);
  else pedigreePanel.render(world, identity);
}
function setMyFishView(view) {
  $('myFishTitle').textContent = view === 'pedigree' ? '鱼谱' : '我的鱼';
  $('myFishDialog').classList.toggle('pedigreeView', view === 'pedigree');
  myFishView = view; $('myFishList').hidden = view !== 'list'; $('pedigreePane').hidden = view !== 'pedigree';
  $('myFishIntro').textContent = view === 'list' ? '点击鱼卡即可定位并观察，默认不跟随；可在观察面板手动开启跟随。这里只列出当前世界中属于你的存活鱼。' : '父母在上，后代在下。鱼谱包含血缘相关的其他作者鱼，已消失的亲鱼仍保留在家谱中。';
  for (const [id, selected] of [['myFishListTab', view === 'list'], ['pedigreeTab', view === 'pedigree']]) { $(id).classList.toggle('active', selected); $(id).setAttribute('aria-pressed', String(selected)); }
  renderMyFishes();
}
function setInspectorVisible(visible) {
  const inspector = $('inspector');
  if (!visible && inspector.hidden) return;
  inspector.hidden = !visible;
  viewportController.invalidateLayout();
}
function inspect(hit, show = true) {
  if (show) queueMicrotask(syncSeaView);
  if (show || trackedFish && (hit.kind !== 'fish' || hit.id !== trackedFish)) trackedFish = null;
  selected = hit; if (hit.kind === 'monument') { renderer.observedFish = null; renderer.selected = null; setInspectorVisible(false); historyDialog(); selected = null; return; }
  if (hit.kind === 'ecosystem') {
    renderer.observedFish = renderer.selected = null; $('fishDetails').hidden = $('chatMemory').hidden = $('sceneActions').hidden = true; $('eventDetails').hidden = false;
    $('objectTitle').textContent = { predator: '海洋食肉鱼', volcano: '海底火山', rock: '冷却的火山岩' }[hit.id];
    $('objectInfo').textContent = '自然生态 · 无需鱼元';
    $('eventText').textContent = hit.id === 'predator' ? '鱼群超过200条时出现，最多4条。优先追逐视野内的患病鱼，只捕食不超过8字且出生已满两小时的鱼；造景可阻挡，每条至少30分钟吃一次，全海至少间隔10分钟。' : hit.id === 'volcano' ? '喷发前预警30秒，最多喷出32个红色「浆」。岩浆先上升再慢慢落下，真实碰到的鱼会死亡；每个字出生10分钟后冷却为灰色「岩」。远离喷口与落点。' : '「浆」冷却成「岩」，堆积在海底形成新的障碍与地貌。天然岩石不能搬动或删除，全海最多保留2000块。';
    $('objectFootnote').textContent = '自然生态随存档与联机保存。'; if (show) setInspectorVisible(true); return;
  }
  if (hit.kind === 'legend') {
    const record = world.data.legends?.events[hit.id], schedule = record && legendSchedule(world.data.roots, record.seed, record.slot); if (!schedule) { stopObserving(); return; }
    const seconds = Math.max(0, Math.ceil((schedule.ends - Date.now()) / 1000));
    renderer.observedFish = renderer.selected = renderer.selectedCell = null; $('fishDetails').hidden = $('chatMemory').hidden = $('sceneActions').hidden = true; $('eventDetails').hidden = false;
    $('objectTitle').textContent = legendTitle(schedule.kind); $('objectInfo').textContent = `稀有异象 · 剩余 ${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;
    $('eventText').textContent = schedule.kind === 'cthulhu' ? `八条触须正在深处挥动。\n\n已缠住 ${Object.keys(record.arms).length} 条鱼；这些鱼会随它沉回深海。` : schedule.kind === 'godzilla' ? '背脊亮起之后，原子吐息会沿水域展开。\n\n被照到的鱼身鱼元会消失，造景可以挡住吐息。' : `破帆随水流摇晃，船身已经脱落 ${record.drops.length} 个字。\n\n落水的字会变成「蛆」，沿水域慢慢下沉。`;
    $('objectFootnote').textContent = seconds ? '这次相遇，会留在海的记忆里。' : '异象已经远去。'; if (show) setInspectorVisible(true); return;
  }
  if (hit.kind === 'event') {
    const record = world.data.life?.events?.[hit.id], schedule = record && eventSchedule(world.data.roots, record.seed, record.slot);
    if (!schedule) { stopObserving(); return; }
    const event = { ...record, ...schedule }, ended = Date.now() >= event.started + event.duration;
    renderer.observedFish = renderer.selected = renderer.selectedCell = null;
    $('fishDetails').hidden = $('chatMemory').hidden = $('sceneActions').hidden = true; $('eventDetails').hidden = false;
    $('objectTitle').textContent = eventTitle(event.kind);
    const letter = event.kind === 'bottle' ? eventLetter(event) : null;
    $('objectInfo').textContent = letter ? `海洋来信 · ${letter.author}` : `一阵路过的海底信号 · ${fishDate.format(event.started)}`;
    $('eventText').textContent = letter ? letter.text : event.kind === 'radio' ? radioTranscript(event, Date.now()).join('\n\n') : eventNarration(event.kind);
    $('objectFootnote').textContent = ended ? event.kind === 'radio' ? '这阵信号已经远去了，听到的文字还在这里。' : '它已经漂向远方，读到的文字还在这里。' : '水流还在继续，可以慢慢读。';
    if (show) setInspectorVisible(true); return;
  }
  $('eventDetails').hidden = true;
  const object = hit.kind === 'fish' ? world.data.fishes[hit.id] : world.data.scenes[hit.id]; if (!object) { setInspectorVisible(false); selected = null; renderer.observedFish = null; return; }
  const cells = hit.kind === 'fish' ? viewStore.getFishCells(world, hit.id) : viewStore.getSceneCells(world, hit.id), catalog = hit.kind === 'fish' ? viewStore.getCatalog(world) : null; $('objectTitle').textContent = hit.kind === 'fish' ? displayFishName(catalog.get(hit.id), identity) : `${authorNick(object.actor, object.nick || '自然沉积')} 的造景`;
  $('fishDetails').hidden = hit.kind !== 'fish'; renderer.observedFish = hit.kind === 'fish' ? hit.id : null;
  const memory = hit.kind === 'scene' ? memoryForCell(world.data, hit.cell) : null;
  $('chatMemory').hidden = !memory; renderer.selectedCell = memory ? hit.cell : null;
  if (memory) {
    $('objectTitle').textContent = `海底的「${memory.ch}」`;
    $('memoryOrigin').textContent = `这句话来自很久以前的一片海。${memory.nick} · ${fishDate.format(memory.at)}`;
    $('memoryText').textContent = memory.text;
    if (show) $('memoryDetails').open = false;
  }
  if (hit.kind === 'fish') {
    const heirloom = ancestralGlyph(world.data, hit.id);
    $('fishHeirloom').textContent = ancestralText(heirloom, id => displayFishName(catalog.get(id), identity)); $('fishHeirloom').hidden = !heirloom;
    renderFishGender($('fishGender'), catalog.get(hit.id)?.gender);
    renderBreeding($('fishBreeding'), world.breedingState(hit.id));
    $('fishParentage').hidden = !object.birth; $('fishParentage').textContent = object.birth ? `自然出生 · 父鱼 ${displayFishName(catalog.get(object.parents[0]), identity)}（${shortFishId(object.parents[0])}） · 母鱼 ${displayFishName(catalog.get(object.parents[1]), identity)}（${shortFishId(object.parents[1])}）` : '';
    const v = viewStore.getSwimVelocities(world, hit.id), eyes = cells.filter(c => EYES.has(c.ch)).length, now = Date.now(), status = viewStore.getFishStatus(world, hit.id, now), travel = world.data.travel[hit.id];
    $('objectInfo').textContent = `${authorNick(object.actor, object.nick)} · ${cells.length} 鱼元 · ${eyes ? eyes + ' 个眼睛' : '盲鱼'} · ${world.breedingState(hit.id) ? '合体游速 · ' : ''}水平 ${v.x.toFixed(2)} 格/秒 · 垂直 ${v.y.toFixed(2)} 格/秒`;
    const life = fishLifeText(world.data, hit.id, now);
    $('fishHabit').textContent = `${life.habit}${life.haunt ? '，' + life.haunt : ''}。`;
    $('fishCompany').textContent = life.friend ? `正在和「${displayFishName(viewStore.getCatalog(world).get(life.friend), identity)}」同游。` : life.company + '。';
    const capture = capturedFish(world.data, hit.id, now); if (capture) $('fishCompany').textContent = `被克苏鲁的第 ${capture.arm + 1} 条触须缠住，将随它在 ${Math.max(0, Math.ceil((capture.schedule.ends - now) / 1000))} 秒后沉回深海。`;
    $('fishMovement').textContent = status.trackedSince === undefined ? '待同步' : `${status.movement.toFixed(1)} 格`; $('fishMeals24').textContent = `${status.meals24} 颗`; $('fishHunger').textContent = status.hungry ? '饥饿' : '未饥饿'; $('fishHunger').classList.toggle('hungry', status.hungry);
    const minutes = Math.floor(status.hoursSinceFed * 60);
    $('fishLastMeal').textContent = `${status.neverFed ? '尚未进食 · 投放已' : '距上次进食'} ${Math.floor(minutes / 60)} 小时 ${minutes % 60} 分钟${status.canEat ? ' · 可以进食' : ' · 已吃饱，约 ' + Math.ceil((status.nextMealAt - now) / 60000) + ' 分钟后可再进食'}`;
    if (capture) $('fishLastMeal').textContent = '被触须缠住，暂不进食；饥饿时钟仍在继续。';
    $('followFish').textContent = trackedFish === hit.id ? '停止跟随' : '跟随观察'; if (trackedFish === hit.id) followBounds = bounds(cells);
    $('fishTrackingNote').textContent = !travel ? '运动记录尚未同步。' : status.partialMovement ? `旧版运动量未记录，从 ${fishDate.format(status.trackedSince)} 起累计。` : '';
    const dailyRows = $('fishDailyRows');
    for (let index = 0; index < 7; index++) {
      const day = shanghaiDay(now - index * DAY), row = dailyRows.children[index] || dailyRows.appendChild(document.createElement('p'));
      const text = `${day} · ${travel && day >= shanghaiDay(travel.since) ? (travel.days[day] || 0).toFixed(1) + ' 格' : '未记录'}`;
      if (row.textContent !== text) row.textContent = text;
    }
    $('objectFootnote').textContent = `连续 24 小时未进食即饥饿。距下一次饥饿退化约 ${Math.max(0, (object.hungerAt - now) / 3600000).toFixed(1)} 小时。`; $('sceneActions').hidden = true; renderer.selected = null;
    const illness = illnessOf(world.data, hit.id);
    if (illness) { $('fishHunger').textContent = '抑郁'; $('fishHunger').classList.add('hungry'); $('objectFootnote').textContent = `拥挤导致抑郁，每小时随机消散一块鱼元，约 ${Math.max(0, Math.ceil(((illness.nextLossAt ?? illness.at + POPULATION.dissolveEvery) - now) / 60000))} 分钟后发生下一次。消散的字不会变成鱼食；鱼身不足两个相连鱼元时自然结束。存活期间吃到「${POPULATION.remedy}」字鱼食即可康复，普通食物不能治愈。治愈后24小时内不再患病；进食仍遵守60分钟间隔。`; }
  }
  else { const fixed = hit.id === CHAT_FLOOR; $('objectInfo').textContent = `${cells.length} 鱼元 · 八方向地形 · ${fixed ? '海底聊天记忆' : '共享摆放'}`; $('objectFootnote').textContent = fixed ? '旧世界聊天已固化在海底，不能编辑、搬动或删除。' : '移除、缩小不返鱼元；放大产生的新鱼元需要支付配额。'; $('sceneActions').hidden = fixed; renderer.selected = hit.id; }
  if (show) setInspectorVisible(true);
}
function ownStories() { const catalog = viewStore.getCatalog(world); return { catalog, stories: storiesFor(world.data, catalog, identity.actor) }; }
function renderLife() {
  if (!identity) return;
  $('weatherLabel').textContent = weatherAt(world.data, Date.now()).label;
  const myth = activeLegend(world.data, Date.now()), occasion = activeEvent(world.data, Date.now());
  const eruption = world.data.population?.eruption, volcanic = eruption && (Date.now() < eruption.at + POPULATION.warning || Object.keys(eruption.particles).length);
  $('ambientPeek').hidden = !myth && !occasion && !volcanic || !!selected || !!mode || !!document.querySelector('dialog[open]');
  if (volcanic) $('ambientPeek').textContent = `${Date.now() < eruption.at + POPULATION.warning ? '海底火山即将喷发' : '火山岩浆正在冷却'} · 看看 ›`;
  else if (myth) $('ambientPeek').textContent = `${Date.now() - myth.started < 20000 && myth.kind !== 'ship' ? '海床传来异动' : legendTitle(myth.kind)} · 看看 ›`;
  else if (occasion) $('ambientPeek').textContent = `${eventTitle(occasion.kind)} · 看看 ›`;
  const stories = storiesFor(world.data, { get: id => world.fishOrigin(id) }, identity.actor);
  const latest = returnStory(stories, lifeSince);
  if (latest) lifeMessage = latest;
  if (lifeMessage && !world.data.life?.stories[lifeMessage.id]) lifeMessage = null;
  $('lifeNote').hidden = !lifeMessage || !!selected || !!mode || !!document.querySelector('dialog[open]');
  if (lifeMessage) {
    $('lifeHeading').textContent = returnVisit ? '你不在的时候，海里发生了…' : '海里的小故事';
    const catalog = viewStore.getCatalog(world);
    $('lifeText').textContent = storyText(lifeMessage, id => displayFishName(catalog.get(id), identity));
  }
  // Seen time is local to this identity, without acknowledgements or unread counts.
  if (!document.hidden) lastLifeSeen = Date.now();
}
function lifeDialog() {
  const { catalog, stories } = ownStories(), list = $('lifeStories'); list.replaceChildren();
  if (!stories.length) { const empty = document.createElement('p'); empty.className = 'quiet'; empty.textContent = '鱼正在慢慢认识这片海。以后的小故事会留在这里。'; list.append(empty); }
  for (const story of stories.slice(0, 40)) {
    const row = document.createElement('article'), time = document.createElement('small'), text = document.createElement('p');
    row.className = 'lifeStory'; time.textContent = fishDate.format(story.at); text.textContent = storyText(story, id => displayFishName(catalog.get(id), identity)); row.append(time, text);
    if (world.data.fishes[story.fish]) { const watch = document.createElement('button'); watch.type = 'button'; watch.textContent = '看看它'; watch.onclick = () => { $('lifeDialog').close(); focusFish(story.fish); }; row.append(watch); }
    list.append(row);
  }
  $('lifeDialog').showModal(); $('lifeNote').hidden = true;
}
function renderChat(earlier = false) {
  const count = Object.keys(world.data.chats).length + Object.values(world.data.archives?.chunks || {}).reduce((n, m) => n + (m.counts?.chats || 0), 0);
  chatPanel.render(world, olderChats, chatLimit, count, earlier);
}
function drawFishThumbnail(canvas, cells) {
  const body = bounds(cells), ctx = canvas.getContext('2d');
  const size = Math.min(12, 76 / Math.max(1, body.width), 52 / Math.max(1, body.height));
  ctx.font = `${size * .85}px 'Microsoft YaHei',Consolas,monospace`;
  ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
  for (const cell of cells) {
    ctx.fillStyle = cell.color;
    ctx.fillText(cell.ch, (canvas.width - body.width * size) / 2 + (cell.x - body.minX + .5) * size, (canvas.height - body.height * size) / 2 + (cell.y - body.minY + .5) * size, size);
  }
}
function historyDialog() {
  const container = $('historyCards'); container.replaceChildren(); const cards = Object.values(histories).filter(c => c.status !== 'corrected').sort((a, b) => b.at - a.at);
  if (!cards.length) { const p = document.createElement('p'); p.className = 'empty'; p.textContent = '海还年轻，暂时没有湮灭的记忆。'; container.append(p); }
  for (const card of cards) {
    const article = document.createElement('article'); article.className = 'historyCard'; const img = document.createElement('img'); if (card.image) img.src = card.image; img.alt = '旧世界全景合影';
    img.onclick = () => { const a = document.createElement('a'); a.href = card.image; a.download = '鱼来-世界合影.webp'; a.click(); };
    const div = document.createElement('div'), title = document.createElement('h3'), info = document.createElement('p'); title.textContent = `海 ${card.id.slice(0, 6)} · ${new Date(card.at).toLocaleString('zh-CN')}`;
    info.textContent = `${card.counts?.fish || 0} 条鱼 · ${card.counts?.scene || 0} 处造景 · ${card.participants || 1} 位参与者${card.status === 'pending' ? ' · 暂定湮灭，重逢后校正' : ''}`;
    div.append(title, info); if (card.image) article.append(img); article.append(div);
    if (card.archives && Object.keys(card.archives.chunks).length) { const past = document.createElement('button'); past.type = 'button'; past.textContent = '过去的作品与收支'; past.className = 'archiveOpen'; past.onclick = () => { $('historyDialog').close(); archiveViewer(card); }; div.append(past); }
    const messages = orderedChats(card.chats || {});
    if (messages.length || card.chatCount) {
      const details = document.createElement('details'), summary = document.createElement('summary'), log = document.createElement('div'); summary.textContent = `查看当时的聊天 · ${Math.max(messages.length, card.chatCount || 0)} 条`; log.className = 'archivedChat';
      details.ontoggle = async () => { if (!details.open || log.childElementCount) return; try { const store = await historyArchiveStore(card); const all = orderedChats(await store.chats(Infinity, card.chats || {}, card.archives)); for (const message of all) log.append(chatLine(message, authorNick)); } catch (error) { toast('旧聊天读取失败：' + error.message); } };
      details.append(summary, log); article.append(details);
    }
    container.append(article);
  }
  $('historyDialog').showModal();
}
async function archiveViewer(card) {
  $('archiveDialog').showModal(); $('archiveWorks').textContent = '正在翻开记忆…'; $('archiveLedger').replaceChildren(); $('archiveMore').hidden = true;
  try {
    const store = await loadArchiveStore(card ? card.archives : world.data.archives), hot = card ? null : world.data;
    const ops = { ...store.summary.ops, ...hot?.ops }, catalog = card ? new Map(Object.entries(store.summary.catalog)) : viewStore.getCatalog(world);
    const works = [...catalog.values()].map(entry => ({ id: entry.id, t: entry.created, type: entry.parents?.length ? 'born' : 'fish', entry }));
    for (const op of Object.values(ops)) if (op.kind === 'scene') works.push({ id: op.id, t: op.t, type: 'scene' });
    const ledger = Object.values(ops).filter(op => op.actor === identity.actor || op.kind === 'referral' && op.inviter === identity.actor);
    archiveView = { store, hot, works: works.sort((a, b) => b.t - a.t || a.id.localeCompare(b.id)), ledger: ledger.sort((a, b) => b.t - a.t || a.id.localeCompare(b.id)), catalog, limit: 40 };
    $('archiveTitle').textContent = card ? '旧海的作品与收支' : '这片海的作品与收支'; await renderArchives();
  } catch (error) { $('archiveWorks').textContent = '这份记忆暂时没有读到，请稍后再看。'; toast(error.message); }
}
async function renderArchives() {
  const view = archiveView; if (!view) return; const works = $('archiveWorks'), ledger = $('archiveLedger'); works.replaceChildren(); ledger.replaceChildren();
  const record = (field, id) => view.hot?.[field]?.[id] || view.store.get(field, id);
  for (const entry of view.works.slice(0, view.limit)) {
    const birth = entry.type === 'born' ? await record('breeding', entry.id.slice(5)) : null, op = birth ? null : await record('ops', entry.id); if (!birth && !op) continue;
    const body = birth?.baby || op, cells = birth ? body.cells.map(c => ({ x: c.x, y: c.y, ch: c.after, color: c.color })) : body.cells;
    const row = document.createElement('article'), canvas = document.createElement('canvas'), title = document.createElement('strong'), info = document.createElement('p'); canvas.width = 88; canvas.height = 64; row.className = 'archiveWork'; drawFishThumbnail(canvas, cells);
    title.textContent = entry.type === 'scene' ? '一处造景' : displayFishName(view.catalog.get(entry.id), identity);
    info.textContent = `${authorNick(body.actor, body.nick)} · ${fishDate.format(entry.t)} · ${entry.type === 'born' ? '出生时' : '投放时'}的模样`;
    row.append(canvas, title, info); works.append(row);
  }
  const names = { fish: '造鱼', scene: '造景', food: '投食', sceneMove: '搬动造景', sceneDelete: '移除造景', sceneRotate: '旋转造景', sceneScale: '缩放造景', sceneEdit: '改字', earn: '在线奖励', referral: '邀请推广' };
  for (const item of view.ledger.slice(0, view.limit)) {
    const op = await record('ops', item.id); if (!op) continue; const row = document.createElement('p');
    const amount = op.kind === 'earn' ? '+1 鱼元' : op.kind === 'referral' && op.inviter === identity.actor ? '+10 鱼元' : op.cost ? `花费 ${op.cost} 鱼元` : '无花费';
    row.textContent = `${fishDate.format(op.t)} · ${names[op.kind] || '作品变化'} · ${amount}`; ledger.append(row);
  }
  if (!works.childElementCount) works.textContent = '这片海还没有留下这一类作品。'; if (!ledger.childElementCount) ledger.textContent = '你在这片海还没有消费或奖励记录。';
  $('archiveMore').hidden = view.limit >= Math.max(view.works.length, view.ledger.length);
}
async function reconnect() {
  const params = new URLSearchParams(location.search), input = params.get('join');
  if (params.has('join')) { params.delete('join'); history.replaceState(null, '', location.pathname + (params.size ? '?' + params.toString() : '') + location.hash); }
  for (const url of [...new Set([input, meta.joinUrl, ...known].filter(Boolean))].slice(0, 12)) {
    if (peerIds().length) break;
    try {
      await trackCommand(feed.sendCommand('connect', { invite: await normalizeInvite(url) }));
      await refreshPeerStatus();
    } catch { /* The daemon retains known invites. */ }
  }
}
async function refreshLocalMeta() {
  const response = await fetch('/local/meta', { cache: 'no-store' });
  const next = await response.json();
  if (!response.ok || !next.token) throw new Error('请运行自己的启动器，从固定本地地址进入');
  next.assetSuffix = normalizeAssetSuffix(next.assetSuffix);
  next.url = await normalizeInvite(next.url);
  if (identity?.actor) {
    next.url = await encodeInvite(await decodeInvite(next.url), identity.actor);
  }
  meta = next;
  $('currentVersion').textContent = `当前版本 ${meta.version || '未知'}`;
  if (identity?.actor) {
    $('myUrl').value = meta.url;
    $('downloadPackage').href = '/download.zip?invite=' + encodeURIComponent(meta.url);
  }
  return meta;
}
async function fetchLocalProfiles(token) {
  try {
    const response = await fetch('/local/profiles', { cache: 'no-store', headers: { 'X-Fishcome-Token': token } });
    if (!response.ok) return [];
    const data = await response.json();
    return Array.isArray(data?.profiles) ? data.profiles : [];
  } catch { return []; }
}
function randomProfileId() {
  const bytes = new Uint8Array(6);
  crypto.getRandomValues(bytes);
  return 'p-' + Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('');
}
function saveProfileId(id) {
  profileId = id;
  try { localStorage.setItem(PROFILE_STORAGE_KEY, id); } catch {}
}
async function resolveProfileId(token) {
  let saved = null;
  try { saved = localStorage.getItem(PROFILE_STORAGE_KEY); } catch {}
  if (saved && VALID_PROFILE_ID.test(saved)) return saved;
  const [profiles, legacyActor] = await Promise.all([fetchLocalProfiles(token), peekLegacyIndexedDBActor()]);
  const def = profiles.find(p => p.profileId === 'default');
  let chosen;
  if (legacyActor) {
    const existing = profiles.find(p => p.actor === legacyActor);
    if (existing) chosen = existing.profileId;
    else if (!def || (!def.claimed && !def.migrated && !def.nick)) chosen = 'default';
    else chosen = 'idb-' + legacyActor.slice(0, 16);
  } else if (profiles.length === 0 || (def && !def.claimed && !(def.activeConnections > 0))) {
    chosen = 'default';
  } else {
    chosen = randomProfileId();
  }
  saveProfileId(chosen);
  return chosen;
}
function createFeed(id) {
  return new BinaryFeed({
    token: meta.token,
    profileId: id,
    refreshMeta: refreshLocalMeta,
    onReconnect: () => {
      syncUpdateStatus();
      refreshPeerUpdates().catch(() => {});
      refreshPeerStatus().then(() => {
        if (!peerIds().length) reconnect().catch(() => {});
      }).catch(() => {});
    },
    onState,
    onPose,
    onError: error => recordError('network', error)
  });
}
async function start() {
  await refreshLocalMeta();
  profileId = await resolveProfileId(meta.token);
  try { await migrateIndexedDBToNative({ token: meta.token, profileId }); }
  catch (error) {
    if (!['AbortError', 'NotFoundError'].includes(error.name) && error.message !== 'No complete IndexedDB save to migrate') throw error;
  }
  feed = createFeed(profileId);
  await feed.start();
  lifeSince = feed.lastOnlineAt || Date.now();
  // The daemon refreshes lastOnlineAt as soon as this socket connects. The
  // last visible moment is a UI preference, not part of the world checkpoint.
  try {
    const saved = Number(localStorage.getItem('tide.lifeSeenAt:' + identity.actor));
    if (saved > 0 && saved <= Date.now()) lifeSince = saved;
  } catch {}
  returnVisit = Date.now() - lifeSince > 60000;
  if (!identity.nick) {
    const recoverable = (await fetchLocalProfiles(meta.token)).filter(p => p.profileId !== profileId && (p.nick || p.hasWorld));
    const select = $('recoverProfileSelect'), box = $('recoverProfileBox');
    select.replaceChildren();
    for (const item of recoverable) {
      const option = document.createElement('option');
      option.value = item.profileId;
      option.textContent = `${item.nick || '未命名身份'} (${item.profileId})`;
      select.append(option);
    }
    box.hidden = recoverable.length === 0;
    $('startupNotice').hidden = true;
    $('welcomeDialog').showModal();
    await new Promise(resolve => {
      $('welcomeForm').onsubmit = async event => {
        event.preventDefault();
        const nick = $('nickInput').value.trim();
        if (!nick) return;
        const button = $('welcomeForm').querySelector('button[type=submit],button');
        button.disabled = true;
        try {
          await trackCommand(feed.sendCommand('nick', { nick }));
          $('welcomeDialog').close(); resolve();
        } catch (error) { toast(error.message); }
        finally { button.disabled = false; }
      };
      $('recoverProfileBtn').onclick = async () => {
        const chosen = select.value;
        if (!chosen || !VALID_PROFILE_ID.test(chosen)) return;
        const btn = $('recoverProfileBtn');
        btn.disabled = true;
        try {
          saveProfileId(chosen);
          feed.close();
          feed = createFeed(profileId);
          await feed.start();
          if (identity.nick) { $('welcomeDialog').close(); resolve(); }
          else toast('该本地身份尚未设置昵称，请先填写昵称进入');
        } catch (error) { toast(error.message); }
        finally { btn.disabled = false; }
      };
    });
  }
  meta.url = await encodeInvite(await decodeInvite(meta.url), identity.actor);
  $('myUrl').value = meta.url;
  $('downloadPackage').href = '/download.zip?invite=' + encodeURIComponent(meta.url);
  creator = new Creator(placement, balance, size => defaultFishName(identity.nick, viewStore.getMyFishes(world, identity.actor).length + 1, size));
  $('connect').disabled = false;
  window.tide = {
    get profileId() { return profileId; },
    get world() { return { data: world.serialize(), counts: world.counts() }; },
    get network() { return { node: peerStatus.nodeId ?? feed.nodeId, leader: peerStatus.leaderId ?? feed.leaderId, peers: peerIds().map(node => ({ node, url: peerStatus.peerUrls?.[node] || '' })), stats: { sent: peerStatus.sent || 0, received: peerStatus.received || 0 } }; },
    get identity() { return { actor: identity.actor, nick: displayNick(identity.nick) }; },
    get histories() { return clone(histories); },
    get view() { return { camera: clone(renderer.camera), scale: renderer.scale, backend: renderer.backend, followingFish: trackedFish, selected: clone(selected) }; },
    balance
  };
  $('startupNotice').hidden = true;
  syncUpdateStatus(); refreshPeerUpdates().catch(() => {});
  refreshPeerStatus();
  peerRefreshTimer = setInterval(() => { if (!document.hidden) refreshPeerStatus(); }, 15000);
  reconnect().catch(() => {}); update();
  window.addEventListener('pagehide', event => {
    if (!document.hidden) lastLifeSeen = Date.now();
    saveLifeSeen();
    if (!event.persisted) { clearInterval(peerRefreshTimer); feed.close(); }
  });
}

$('lifePeek').onclick = lifeDialog;
$('ambientPeek').onclick = () => {
  const eruption = world.data.population?.eruption;
  if (eruption && (Date.now() < eruption.at + POPULATION.warning || Object.keys(eruption.particles).length)) { cancelMode(); stopObserving(); renderer.camera.x = eruption.x; renderer.camera.y = world.floorAt(eruption.x) - 10; inspect({ kind: 'ecosystem', id: 'volcano' }); update(); return; }
  const myth = activeLegend(world.data, Date.now()); if (myth) { cancelMode(); stopObserving(); const p = legendPosition(world.data.roots, myth, Date.now()); renderer.camera.x = p.x; renderer.camera.y = myth.kind === 'ship' ? 5 : Math.max(0, world.floorAt(p.x) - 13); inspect({ kind: 'legend', id: myth.id }); update(); return; }
  const event = activeEvent(world.data, Date.now()); if (!event) return;
  cancelMode(); stopObserving(); const p = eventPosition(event, Date.now());
  renderer.camera.x = p.x; renderer.camera.y = Math.max(0, Math.min(CONFIG.depth, p.y));
  if (event.kind === 'bottle' || event.kind === 'radio') inspect({ kind: 'event', id: event.id });
  update();
};
$('closeLife').onclick = () => $('lifeDialog').close();
$('closeArchive').onclick = () => { $('archiveDialog').close(); archiveView = null; };
$('openArchives').onclick = () => { $('myFishDialog').close(); archiveViewer(); };
$('archiveMore').onclick = async () => { if (archiveView) { archiveView.limit += 40; await renderArchives(); } };
$('myFishStories').onclick = () => { $('myFishDialog').close(); lifeDialog(); };

$('makeFish').onclick = () => { stopObserving(); cancelMode(); creator?.open('fish'); }; $('makeScene').onclick = () => { stopObserving(); cancelMode(); creator?.open('scene'); }; $('feed').onclick = () => feedMode();
$('myFish').onclick = () => { if (!identity) return; setMyFishView('list'); $('myFishDialog').showModal(); };
$('myFishListTab').onclick = () => setMyFishView('list'); $('pedigreeTab').onclick = () => setMyFishView('pedigree');
$('fishPedigree').onclick = () => {
  if (selected?.kind !== 'fish') return;
  pedigreePanel.select(selected.id); setMyFishView('pedigree'); $('myFishDialog').showModal();
};
$('closeMyFish').onclick = () => $('myFishDialog').close(); $('createFromMyFish').onclick = () => { $('myFishDialog').close(); $('makeFish').click(); };
$('followFish').onclick = () => { if (selected?.kind !== 'fish') return; if (trackedFish === selected.id) { trackedFish = null; update(); } else focusFish(selected.id, true); };
$('closeFood').onclick = () => $('foodDialog').close();
$('foodGlyphInput').oninput = updateFoodBrush; $('foodColorInput').oninput = updateFoodBrush;
$('foodForm').onsubmit = e => {
  e.preventDefault(); updateFoodBrush(); if ($('placeFood').disabled) return;
  mode = { kind: 'food', ch: $('foodGlyphInput').value, color: $('foodColorInput').value };
  $('foodDialog').close(); surfaceCamera();
  $('modeBanner').textContent = `选择水面上的位置投食「${mode.ch}」 · 每颗 1 鱼元 · Esc 取消`;
  $('modeBanner').hidden = false; $('sea').style.cursor = 'crosshair'; update();
};
$('surface').onclick = () => { trackedFish = null; surfaceCamera(); updateCameraLabels(); }; $('seabed').onclick = () => { trackedFish = null; renderer.camera = { x: world.monument.x + 4, y: world.floorAt(world.monument.x + 4) - 15 }; updateCameraLabels(); };
$('zoomIn').onclick = () => { renderer.zoom(renderer.scale + .15); updateCameraLabels(); }; $('zoomOut').onclick = () => { renderer.zoom(renderer.scale - .15); updateCameraLabels(); };
const scene3dToggle = $('scene3dToggle'), scene3dPreference = 'tide.scene3d';
function applyScene3d(enabled) {
  syncSeaView();
  pageFrames.refresh();
  scene3dToggle.setAttribute('aria-pressed', String(enabled));
  try { if (enabled) localStorage.setItem(scene3dPreference, '1'); else localStorage.removeItem(scene3dPreference); } catch {}
}
async function setScene3d(enabled) {
  if (scene3dToggle.getAttribute('aria-busy') === 'true') return;
  scene3dToggle.setAttribute('aria-busy', 'true');
  try {
    await renderer.setMode(enabled ? '3d' : '2d');
    applyScene3d(enabled);
  } catch {
    await renderer.setMode('2d');
    applyScene3d(false);
    toast('立体海景加载失败，当前使用平面海景');
  } finally {
    scene3dToggle.removeAttribute('aria-busy');
  }
}
scene3dToggle.onclick = () => setScene3d(renderer.mode !== '3d');
try { if (localStorage.getItem(scene3dPreference) === '1') setScene3d(true); } catch {}
$('connect').onclick = () => {
  $('peerCompatBanner').hidden = true;
  $('connectionDialog').showModal();
  syncUpdateStatus();
  refreshPeerStatus();
  refreshPeerUpdates().catch(() => {});
};
$('closeConnection').onclick = () => $('connectionDialog').close();
function hasUnsavedCreatorDraft() {
  const openDraft = Boolean($('creatorDialog')?.open && ((creator?.cells?.size || 0) > 0 || (creator?.strokes?.length || 0) > 0));
  const placingDraft = mode?.kind === 'fish' || mode?.kind === 'scene';
  return openDraft || placingDraft;
}
function resetUpdateForceAcks() {
  updateForcePendingAck = false;
  updateForceDraftAck = false;
  updateForceReason = '';
}
function renderUpdateBadge() {
  const badge = $('updateBadgeDot');
  if (!badge) return;
  if (preparedUpdate && preparedUpdate.phase === 'ready') {
    badge.textContent = '待重启';
    badge.classList.add('ready');
    badge.hidden = false;
    return;
  }
  const higherPeers = pickHigherVersionPeers(meta?.version, [...availablePeerUpdates.values()], meta?.assetSuffix);
  if (higherPeers.length > 0) {
    badge.textContent = '新版';
    badge.classList.remove('ready');
    badge.hidden = false;
    return;
  }
  badge.hidden = true;
}
function renderPeerUpdates() {
  const box = $('peerUpdatesBox'), list = $('peerUpdatesList');
  if (!box || !list) return;
  const peers = pickHigherVersionPeers(meta?.version, [...availablePeerUpdates.values()], meta?.assetSuffix);
  const busy = !$('updateProgressWrap').hidden || updateFrozen || updateRestarting;
  list.replaceChildren();
  if (!peers.length) {
    box.hidden = true;
    renderUpdateBadge();
    return;
  }
  for (const peer of peers) {
    const row = document.createElement('div');
    row.className = 'peerUpdateItem';
    const info = document.createElement('div');
    info.className = 'peerUpdateItemInfo';
    const nameEl = document.createElement('strong');
    nameEl.textContent = peer.nick;
    const verEl = document.createElement('span');
    verEl.className = 'quiet';
    verEl.textContent = `v${peer.version}`;
    info.append(nameEl, verEl);
    if (peer.prerelease) {
      const pre = document.createElement('span');
      pre.className = 'updateBadge';
      pre.textContent = '测试版';
      info.append(pre);
    }
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'primary';
    btn.textContent = '立即更新';
    btn.disabled = busy;
    btn.onclick = () => startUpdatePrepareFromInput(peer.invite, true);
    row.append(info, btn);
    list.append(row);
  }
  box.hidden = false;
  renderUpdateBadge();
}
function recordPeerVersion(invite, probe, fallbackNick = '') {
  if (!invite || !meta?.version || !probe) return;
  const compat = classifyPeerCompatibility(meta.version, probe, meta.assetSuffix);
  if (compat.canPeerUpdate && compat.peerVersion) {
    const nick = (Array.isArray(probe.clients) && probe.clients.find(c => c?.nick)?.nick) || fallbackNick || '在线同事';
    availablePeerUpdates.set(invite, { invite, nick, version: compat.peerVersion, assetSuffix: compat.peerAssetSuffix, compatible: compat.compatible, checkedAt: Date.now() });
  } else {
    availablePeerUpdates.delete(invite);
  }
  renderPeerUpdates();
}
async function refreshPeerUpdates() {
  if (peerProbeBusy || !feed || !meta?.version) return;
  peerProbeBusy = true;
  try {
    const candidates = new Map();
    for (const [invite, info] of availablePeerUpdates.entries()) {
      if (invite && invite !== meta.url) candidates.set(invite, info.nick || '');
    }
    for (const url of known) {
      if (candidates.size >= 6) break;
      if (url && url !== meta.url && !candidates.has(url)) candidates.set(url, '');
    }
    await Promise.allSettled([...candidates.entries()].map(async ([invite, nick]) => {
      try {
        const probe = await feed.local('probe', { url: invite, quiet: true });
        recordPeerVersion(invite, probe, nick);
      } catch {
        availablePeerUpdates.delete(invite);
      }
    }));
  } finally {
    peerProbeBusy = false;
    renderPeerUpdates();
  }
}
function stopUpdatePolling() {
  if (updatePollTimer) { clearInterval(updatePollTimer); updatePollTimer = null; }
}
function startUpdatePolling() {
  if (updatePollTimer) return;
  updatePollTimer = setInterval(() => { syncUpdateStatus(); }, 300);
}
async function syncUpdateStatus() {
  if (!feed) return;
  const seq = ++updateStateSeq;
  try {
    const res = await feed.local('update/status');
    if (seq !== updateStateSeq) return;
    if (res?.update) renderUpdateState(res.update);
  } catch { }
}
function renderUpdateState(state) {
  const statusEl = $('updateStatus'), confirmEl = $('updateConfirmCard'), progressWrap = $('updateProgressWrap');
  const progressBar = $('updateProgressBar'), progressLabel = $('updateProgressLabel'), progressMeta = $('updateProgressMeta');
  if (!state || state.phase === 'idle') {
    stopUpdatePolling();
    resetUpdateForceAcks();
    preparedUpdate = null; activeUpdateTaskId = '';
    confirmEl.hidden = true; progressWrap.hidden = true;
    $('updatePendingWarn').hidden = true; $('forceApplyUpdateBtn').hidden = true;
    statusEl.hidden = true; $('checkUpdateBtn').disabled = false; $('cancelDownloadingBtn').disabled = false;
    renderPeerUpdates(); return;
  }
  if (state.phase === 'checking' || state.phase === 'downloading') {
    if (state.id) activeUpdateTaskId = state.id;
    resetUpdateForceAcks();
    confirmEl.hidden = true; statusEl.hidden = true; progressWrap.hidden = false;
    $('checkUpdateBtn').disabled = true; $('cancelDownloadingBtn').disabled = false;
    if (state.phase === 'checking') {
      progressLabel.textContent = '正在连接来源并核对版本…';
      progressBar.removeAttribute('value');
      progressMeta.textContent = '你可以关闭窗口继续游玩，下载完成后会提醒你';
    } else {
      progressLabel.textContent = state.targetVersion ? `正在下载新版本 ${state.targetVersion}…` : '正在下载更新包…';
      const done = Number(state.downloadedBytes || 0), total = Number(state.totalBytes ?? -1);
      if (total > 0) progressBar.value = Math.min(100, Math.round((done / total) * 100));
      else progressBar.removeAttribute('value');
      const sizeText = formatUpdateBytes(done, total);
      progressMeta.textContent = sizeText ? `${sizeText} · 你可以关闭窗口继续游玩` : '你可以关闭窗口继续游玩，完成后会提醒你';
    }
    startUpdatePolling();
    renderPeerUpdates(); return;
  }
  if (state.phase === 'ready') {
    stopUpdatePolling();
    if (preparedUpdate?.id !== state.id) resetUpdateForceAcks();
    preparedUpdate = state; activeUpdateTaskId = state.id || '';
    progressWrap.hidden = true;
    statusEl.hidden = false; statusEl.textContent = '更新包已下载并校验完成，确认后将保存进度并重启。';
    $('updateConfirmSource').textContent = state.sourceLabel || state.sourceInput;
    $('updateConfirmVersions').textContent = `${state.currentVersion} → ${state.targetVersion}`;
    $('updatePrereleaseBadge').hidden = !state.prerelease;
    $('updatePendingWarn').hidden = true; $('forceApplyUpdateBtn').hidden = true; $('applyUpdateBtn').hidden = false; $('applyUpdateBtn').disabled = false;
    confirmEl.hidden = false; $('checkUpdateBtn').disabled = false;
    renderPeerUpdates(); return;
  }
  if (state.phase === 'failed') {
    stopUpdatePolling();
    resetUpdateForceAcks();
    preparedUpdate = null; activeUpdateTaskId = '';
    progressWrap.hidden = true; confirmEl.hidden = true;
    statusEl.hidden = false; statusEl.textContent = state.error || '更新检查或安装失败，当前版本继续运行。';
    $('checkUpdateBtn').disabled = false;
    renderPeerUpdates();
  }
}
async function startUpdatePrepareFromInput(rawInput, scrollIntoView = false) {
  if (updateFrozen || updateRestarting) { toast('正在保存进度并重启，请稍候'); return; }
  let detected, kind, input;
  try {
    detected = detectUpdateSource(rawInput, meta?.assetSuffix, meta?.releaseRepo);
    kind = detected.kind;
    input = kind === 'peer' ? await normalizeInvite(detected.input) : detected.input;
  } catch (error) {
    renderUpdateState({ phase: 'failed', error: error.message }); toast(error.message); return;
  }
  $('peerCompatBanner').hidden = true;
  $('updateSourceInput').value = input;
  if (scrollIntoView) $('updateSection').scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  const seq = ++updateStateSeq;
  renderUpdateState({ phase: 'checking' });
  updateChannel?.postMessage({ type: 'status-changed' });
  try {
    const result = await feed.local('update/prepare', { kind, input });
    if (seq !== updateStateSeq) { syncUpdateStatus(); return; }
    renderUpdateState(result.update);
    updateChannel?.postMessage({ type: 'status-changed' });
    if ($('connectionDialog').open) toast(`新版本 ${result.update.targetVersion} 已准备好`);
    else toast(`新版本 ${result.update.targetVersion} 已准备好，点「连接同事」即可重启更新`);
  } catch (error) {
    if (kind === 'peer' && availablePeerUpdates.has(input)) {
      availablePeerUpdates.delete(input);
      renderPeerUpdates();
    }
    if (seq !== updateStateSeq) { syncUpdateStatus(); return; }
    if (error.message === '更新已取消') {
      syncUpdateStatus();
      updateChannel?.postMessage({ type: 'status-changed' });
      return;
    }
    renderUpdateState({ phase: 'failed', error: error.message }); toast(error.message);
    updateChannel?.postMessage({ type: 'status-changed' });
  }
}
function showUpdateOverlay(text, showActions = false) {
  $('updateOverlayText').textContent = text;
  $('updateOverlayActions').hidden = !showActions;
  for (const dialog of document.querySelectorAll('dialog[open]')) { if (dialog.id !== 'updateOverlay') dialog.close(); }
  if (!$('updateOverlay').open) $('updateOverlay').showModal();
}
function hideUpdateOverlay() {
  $('updateOverlayActions').hidden = true;
  if ($('updateOverlay').open) $('updateOverlay').close();
}
$('updateOverlay').addEventListener('cancel', e => e.preventDefault());
$('reloadAfterUpdateBtn').onclick = () => location.reload();
$('dismissUpdateOverlayBtn').onclick = () => {
  hideUpdateOverlay();
  updateFrozen = false; updateRestarting = false; activeRestartTaskId = '';
  renderPeerUpdates();
  syncUpdateStatus();
};
async function waitForRestart(targetVersion, previousVersion, taskId) {
  updateRestarting = true; activeRestartTaskId = taskId || '';
  renderPeerUpdates();
  showUpdateOverlay(`正在启动新版本 ${targetVersion}，完成后自动刷新页面…`, false);
  const deadline = Date.now() + 25000;
  while (Date.now() < deadline && updateRestarting && activeRestartTaskId === (taskId || '')) {
    await new Promise(resolve => setTimeout(resolve, 400));
    if (!updateRestarting || activeRestartTaskId !== (taskId || '')) return;
    try {
      const response = await fetch('/health', { cache: 'no-store', signal: AbortSignal.timeout(2500) });
      if (response.ok) {
        const health = await response.json();
        if (health.ok && health.version === targetVersion && health.handoffReady === true) { location.reload(); return; }
        if (health.ok && health.version === targetVersion && health.handoffFailed) {
          hideUpdateOverlay(); updateFrozen = false; updateRestarting = false; activeRestartTaskId = '';
          renderUpdateState({ phase: 'failed', error: '新版本文件替换失败，请关闭占用程序后重试' });
          toast('新版本文件替换失败'); return;
        }
        if (health.ok && health.version === previousVersion) {
          if (health.handoffFailed && health.handoffReady === true) { location.reload(); return; }
          try {
            const st = await feed.local('update/status');
            if (st?.update?.phase === 'failed' && (!taskId || st.update.id === taskId)) {
              hideUpdateOverlay(); updateFrozen = false; updateRestarting = false; activeRestartTaskId = '';
              const reason = st.update.error || '新版本启动失败，已恢复旧版本继续运行';
              renderUpdateState({ phase: 'failed', error: reason }); toast(reason); return;
            }
          } catch { }
        }
      }
    } catch { }
  }
  if (!updateRestarting || activeRestartTaskId !== (taskId || '')) return;
  showUpdateOverlay('等待新版本重启超时。新版本可能已完成切换，你可以直接刷新页面，或返回当前页面查看。', true);
  toast('等待新版本重启超时');
}
async function coordinateOtherTabsFreeze(taskId, { allowDraft = false } = {}) {
  if (!updateChannel) return { ok: true };
  const discovered = new Map();
  const acked = new Map();
  updatePeerWaiters.set(taskId, msg => {
    if (msg.type === 'pong' && msg.tabId && msg.tabId !== tabInstanceId) discovered.set(msg.tabId, { hasDraft: !!msg.hasDraft });
    if (msg.type === 'frozen' && msg.tabId && msg.tabId !== tabInstanceId) acked.set(msg.tabId, msg);
  });
  try {
    updateChannel.postMessage({ type: 'ping', taskId, from: tabInstanceId });
    await new Promise(resolve => setTimeout(resolve, 200));
    if (!discovered.size) return { ok: true };
    if (!allowDraft && [...discovered.values()].some(info => info.hasDraft)) {
      return { ok: false, draftConflict: true };
    }
    updateChannel.postMessage({ type: 'freeze-tab', taskId, from: tabInstanceId });
    const deadline = Date.now() + 3000;
    while (Date.now() < deadline) {
      if ([...discovered.keys()].every(id => acked.has(id))) break;
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    for (const id of discovered.keys()) {
      const reply = acked.get(id);
      if (!reply || !reply.ok) {
        updateChannel.postMessage({ type: 'abort-restart', taskId });
        return { ok: false, error: reply?.error || '其他游戏标签页正在保存进度，请稍后再试' };
      }
    }
    return { ok: true };
  } finally {
    updatePeerWaiters.delete(taskId);
  }
}
function keepReadyWithWarn(warnText, { allowForce = false, forceReason = '' } = {}) {
  updateFrozen = false;
  updateForceReason = allowForce ? forceReason : '';
  $('checkUpdateBtn').disabled = false;
  $('updateConfirmCard').hidden = false;
  $('updatePendingWarn').textContent = warnText;
  $('updatePendingWarn').hidden = false;
  $('applyUpdateBtn').hidden = allowForce;
  $('applyUpdateBtn').disabled = false;
  $('forceApplyUpdateBtn').hidden = !allowForce;
  $('forceApplyUpdateBtn').disabled = false;
  $('updateStatus').hidden = false;
  $('updateStatus').textContent = allowForce ? '请确认是否继续更新并重启。' : '当前版本继续运行，更新包已保留，可随时重试。';
  renderPeerUpdates();
}
async function applyPreparedUpdate(confirmForce = false) {
  const task = preparedUpdate ? { ...preparedUpdate } : null;
  if (!task?.id) return;
  if (confirmForce) {
    if (updateForceReason === 'pending') updateForcePendingAck = true;
    else if (updateForceReason === 'draft') updateForceDraftAck = true;
    updateForceReason = '';
  } else {
    resetUpdateForceAcks();
  }
  updateStateSeq++;
  updateFrozen = true;
  renderPeerUpdates();
  $('updatePendingWarn').hidden = true;
  $('applyUpdateBtn').disabled = true; $('forceApplyUpdateBtn').disabled = true; $('checkUpdateBtn').disabled = true;
  $('updateStatus').hidden = false; $('updateStatus').textContent = '正在等待待确认操作完成并保存游戏进度…';
  if (!updateForcePendingAck && pending.size > 0) {
    const waitUntil = Date.now() + 8000;
    while (pending.size > 0 && Date.now() < waitUntil && preparedUpdate?.id === task.id) await new Promise(resolve => setTimeout(resolve, 200));
    if (preparedUpdate?.id !== task.id) { updateFrozen = false; $('checkUpdateBtn').disabled = false; renderPeerUpdates(); return; }
    if (pending.size > 0) {
      keepReadyWithWarn(`还有 ${pending.size} 项刚发出的操作等待伙伴确认。你可以稍等同步完成，或选择仍要更新并重启。`, { allowForce: true, forceReason: 'pending' });
      return;
    }
  }
  const tabsResult = await coordinateOtherTabsFreeze(task.id, { allowDraft: updateForceDraftAck });
  if (!tabsResult.ok) {
    if (tabsResult.draftConflict) {
      keepReadyWithWarn('另一个游戏标签页还有正在画的鱼或造景尚未投放。你可以先去投放或关闭画板，也可以选择仍要更新并重启。', { allowForce: true, forceReason: 'draft' });
      toast('检测到其他标签页有未投放的画板草稿');
      return;
    }
    keepReadyWithWarn('其他游戏标签页暂未准备好：' + tabsResult.error);
    toast('其他标签页暂未准备好，当前版本继续运行');
    return;
  }
  const targetVersion = task.targetVersion, previousVersion = meta.version;
  updateChannel?.postMessage({ type: 'prepare-restart', taskId: task.id, targetVersion, previousVersion });
  try {
    await feed.local('update/apply', { id: task.id });
    await waitForRestart(targetVersion, previousVersion, task.id);
  } catch (error) {
    updateChannel?.postMessage({ type: 'abort-restart', taskId: task.id });
    updateFrozen = false; updateRestarting = false; activeRestartTaskId = '';
    if (/未就绪|已过期/.test(error.message || '')) {
      renderUpdateState({ phase: 'failed', error: error.message });
    } else {
      keepReadyWithWarn('触发重启失败：' + error.message + '。请稍后重试。');
    }
    toast(error.message);
  }
}
if (updateChannel) {
  updateChannel.onmessage = async event => {
    const data = event.data;
    if (!data?.type) return;
    if (data.type === 'status-changed') { syncUpdateStatus(); return; }
    if (data.type === 'ping') { updateChannel.postMessage({ type: 'pong', taskId: data.taskId, tabId: tabInstanceId, hasDraft: hasUnsavedCreatorDraft() }); return; }
    if (data.type === 'pong' || data.type === 'frozen') { updatePeerWaiters.get(data.taskId)?.(data); return; }
    if (data.type === 'freeze-tab') {
      updateFrozen = true;
      try {
        await Promise.allSettled([...pending]);
        updateChannel.postMessage({ type: 'frozen', taskId: data.taskId, tabId: tabInstanceId, ok: true });
      } catch (error) {
        updateChannel.postMessage({ type: 'frozen', taskId: data.taskId, tabId: tabInstanceId, ok: false, error: error.message });
      }
      return;
    }
    if (data.type === 'abort-restart') {
      if (!activeRestartTaskId || !data.taskId || activeRestartTaskId === data.taskId) {
        updateFrozen = false; updateRestarting = false; activeRestartTaskId = ''; hideUpdateOverlay(); renderPeerUpdates();
      }
      return;
    }
    if (data.type === 'prepare-restart') {
      updateFrozen = true;
      waitForRestart(data.targetVersion, data.previousVersion, data.taskId);
    }
  };
}
async function cancelActiveUpdate(targetId, successToast = '') {
  const seq = ++updateStateSeq;
  try {
    const res = await feed.local('update/cancel', { id: targetId || '' });
    if (seq !== updateStateSeq) return;
    const nextState = res?.update || { phase: 'idle' };
    updateFrozen = false;
    renderUpdateState(nextState);
    updateChannel?.postMessage({ type: 'status-changed' });
    if (nextState.phase === 'idle') {
      if (successToast) toast(successToast);
    } else {
      toast('当前更新任务已变化，已同步最新状态');
    }
  } catch (error) {
    if (seq !== updateStateSeq) return;
    toast(error.message || '取消更新失败');
    syncUpdateStatus();
  }
}
$('updateForm').onsubmit = async e => { e.preventDefault(); await startUpdatePrepareFromInput($('updateSourceInput').value, false); };
$('updateFromPeerNow').onclick = async () => { if (peerUpdateCandidate) await startUpdatePrepareFromInput(peerUpdateCandidate, true); };
$('applyUpdateBtn').onclick = () => applyPreparedUpdate(false);
$('forceApplyUpdateBtn').onclick = () => applyPreparedUpdate(true);
$('cancelDownloadingBtn').onclick = async () => {
  $('cancelDownloadingBtn').disabled = true;
  await cancelActiveUpdate(activeUpdateTaskId, '已取消下载');
};
$('cancelUpdateBtn').onclick = async () => {
  await cancelActiveUpdate(preparedUpdate?.id || '', '');
};
$('connectionForm').onsubmit = async e => {
  e.preventDefault(); $('peerCompatBanner').hidden = true; peerUpdateCandidate = ''; status = '正在自动配对…'; update();
  if (updateFrozen || replacingCheckpoint) { status = ''; update(); toast('正在更新或恢复进度，请稍候'); return; }
  try {
    const code = await normalizeInvite($('peerUrl').value); $('peerUrl').value = code;
    const probe = await feed.local('probe', { url: code });
    recordPeerVersion(code, probe);
    const compat = classifyPeerCompatibility(meta.version, probe, meta.assetSuffix);
    if (compat.action === 'block_update_self') {
      if (compat.canPeerUpdate) {
        peerUpdateCandidate = code;
        $('peerCompatText').textContent = `同事正在运行新版本 ${compat.peerVersion}，联机规则已变更，需先更新后再连接。`;
        $('updateFromPeerNow').hidden = false; $('peerCompatBanner').hidden = false;
      } else {
        peerUpdateCandidate = '';
        $('peerCompatText').textContent = `同事正在运行新版本 ${compat.peerVersion}（${assetPlatformLabel(compat.peerAssetSuffix)}），联机规则已变更。对方启动包不适用于当前系统（${assetPlatformLabel(compat.localAssetSuffix)}），请通过 GitHub Release 或同系统同事更新后再连接。`;
        $('updateFromPeerNow').hidden = true; $('peerCompatBanner').hidden = false;
      }
      status = '同事联机规则较新，请先更新'; toast(status); update(); return;
    }
    if (compat.action === 'block_update_peer') {
      $('peerCompatText').textContent = `同事正在运行旧版本 ${compat.peerVersion || '未知'}，联机规则不兼容，请先请对方更新后再连接。`;
      $('updateFromPeerNow').hidden = true; $('peerCompatBanner').hidden = false;
      status = '同事版本较旧且规则不兼容'; toast(status); update(); return;
    }
    if (compat.action === 'block_incompatible') {
      $('peerCompatText').textContent = `双方版本号相同（${compat.peerVersion || meta.version}），但联机规则不一致，暂停连接。`;
      $('updateFromPeerNow').hidden = true; $('peerCompatBanner').hidden = false;
      status = '双方版本相同但联机规则不一致'; toast(status); update(); return;
    }
    await trackCommand(feed.sendCommand('connect', { invite: code })); status = ''; $('connectionDialog').close();
    await refreshPeerStatus();
    if (compat.action === 'connect_with_hint') {
      if (compat.canPeerUpdate) toast(`已连接同事。对方版本较新（${compat.peerVersion}），可随时点「连接同事」一键更新`);
      else toast(`已连接同事。对方版本较新（${compat.peerVersion}，${assetPlatformLabel(compat.peerAssetSuffix)}），可通过 GitHub Release 或同系统同事更新`);
    }
  } catch (e) { status = e.message; toast(e.message); } update();
};
$('copyUrl').onclick = async () => { await navigator.clipboard.writeText(meta.url); toast('邀请码已复制'); };

$('backup').onclick = async () => {
  try { download('鱼来-身份与记忆备份.json', await feed.exportBackup()); }
  catch (error) { recordError('backup', error); toast(error.message); }
};
$('importBackup').onchange = async event => {
  const file = event.target.files[0]; event.target.value = '';
  if (!file || replacingCheckpoint) return;
  if (updateFrozen) { toast('正在更新并重启，请稍候'); return; }
  replacingCheckpoint = true;
  try {
    await feed.importBackup(await file.text());
    feed.close(); location.reload();
  } catch (error) { replacingCheckpoint = false; recordError('import', error); toast(error.message); }
};

$('help').onclick = () => $('helpDialog').showModal(); $('closeHelp').onclick = () => $('helpDialog').close(); $('closeHistory').onclick = () => $('historyDialog').close();
$('collapseChat').onclick = () => { document.querySelector('.chat').classList.toggle('collapsed'); $('collapseChat').textContent = document.querySelector('.chat').classList.contains('collapsed') ? '+' : '−'; };
$('loadEarlierChat').onclick = async () => { chatLimit += 80; try { olderChats = await archiveStore.chats(chatLimit, world.data.chats, world.data.archives); renderChat(true); } catch (error) { toast('旧聊天读取失败：' + error.message); } };
let sendingChat = false;
async function sendChatText(text, draftToClear) {
  if (sendingChat || !identity?.nick || !text || text.length > 160) return false;
  if (updateFrozen || replacingCheckpoint) { toast('正在更新或恢复进度，请稍候'); return false; }
  if (Date.now() - lastChat < 1500) { toast('发言太快了，请稍后再试'); return false; }
  sendingChat = true;
  try {
    await trackCommand(feed.sendCommand('chat', { text, nick: displayNick(identity.nick) }));
    lastChat = Date.now();
    const input = $('chatInput');
    if (draftToClear !== undefined && input.value === draftToClear) input.value = '';
    return true;
  } catch (error) {
    recordError('chat', error);
    toast('聊天保存或发送失败：' + error.message);
    return false;
  } finally {
    sendingChat = false;
  }
}
$('chatForm').onsubmit = async e => {
  e.preventDefault();
  const draft = $('chatInput').value;
  await sendChatText(draft.trim(), draft);
};
mountLocalAIPanel({
  getMeta: () => meta,
  getPeerHints: () => [...new Set([meta?.joinUrl, ...known].filter(Boolean))].slice(0, 12),
  getRecentChats: async () => {
    if (!world) return [];
    let records = { ...olderChats, ...world.data.chats };
    if (Object.keys(records).length < 10 && archiveStore?.ids?.chats?.size > 0) {
      try {
        records = await archiveStore.chats(10, world.data.chats, world.data.archives);
      } catch { /* Fall back to in-memory chats if archive read fails. */ }
    }
    return orderedChats(records).slice(-10).map(message => ({
      nick: authorNick(message.actor, message.body?.nick),
      text: message.body?.text || '',
    }));
  },
  getDraftText: () => $('chatInput').value,
  onSendReply: (reply, { draftAtClick = '' } = {}) => {
    const text = reply.trim().slice(0, 160).replace(/[\uD800-\uDBFF]$/u, '').trimEnd();
    return sendChatText(text, draftAtClick.trim() ? draftAtClick : undefined);
  },
  onToast: toast,
});
$('closeInspector').onclick = stopObserving;
$('moveScene').onclick = () => { if (!selected) return; mode = { kind: 'sceneMove', scene: selected.id, cells: viewStore.getSceneCells(world, selected.id) }; $('modeBanner').textContent = '选择造景的新位置 · 不返还或消耗现有鱼元 · Esc 取消'; $('modeBanner').hidden = false; };
$('rotateScene').onclick = () => selected && submit({ kind: 'sceneRotate', scene: selected.id, cost: 0 });
$('scaleScene').onclick = () => selected && submit({ kind: 'sceneScale', scene: selected.id, factor: 2, cost: viewStore.getSceneCells(world, selected.id).length * 3 });
$('shrinkScene').onclick = () => selected && submit({ kind: 'sceneScale', scene: selected.id, factor: .5, cost: 0 });
$('deleteScene').onclick = () => { if (!selected) return; submit({ kind: 'sceneDelete', scene: selected.id, cost: 0 }); selected = null; renderer.selected = null; setInspectorVisible(false); syncSeaView(); };
let queuedPreview, previewTimer, previewBusy = false;
function schedulePreview(preview) {
  queuedPreview = preview;
  if (!previewTimer && !previewBusy) previewTimer = setTimeout(confirmPreview, 80);
}
async function confirmPreview() {
  previewTimer = null;
  const preview = queuedPreview;
  queuedPreview = null;
  if (!preview || !feed || renderer.preview !== preview || !mode) return;
  previewBusy = true;
  try {
    const result = await feed.preview({
      kind: preview.kind, x: preview.x, y: preview.y, cells: preview.cells, sceneId: preview.scene, factor: preview.factor
    });
    if (renderer.preview === preview && mode) {
      preview.valid = result.valid;
      syncSeaView();
    }
  } catch (error) { recordError('preview', error); }
  finally {
    previewBusy = false;
    if (queuedPreview) previewTimer = setTimeout(confirmPreview, 80);
  }
}
const viewportController = new ViewportController({
  canvas: $('sea'), toolsEl: document.querySelector('.tools'), inspectorEl: $('inspector'), renderer,
  getWorld: () => world, getMode: () => mode,
  onPlace: (placement, point) => {
    if (placement.kind === 'food') {
      if (point.y !== 0) { toast('请在亮蓝色水面行点击投食'); return; }
      submit({ kind: 'food', ch: placement.ch, color: placement.color, x: point.x, y: 0, cost: 1 });
    } else {
      const body = bounds(placement.cells), x = wrapX(point.x - body.minX), y = point.y - body.minY;
      submit({ kind: placement.kind, cells: placement.cells, ...(placement.kind === 'fish' ? { gender: placement.gender, name: placement.name } : {}), scene: placement.scene, x, y, cost: placement.kind === 'sceneMove' ? 0 : placement.cells.length });
      cancelMode();
    }
  },
  onPreview: schedulePreview,
  onDragMove: moved => { if (moved) trackedFish = null; updateCameraLabels(); },
  onClick: (x, y) => {
    const hit = renderer.hit(x, y);
    if (hit) inspect(hit);
    else stopObserving();
  },
  onZoom: updateCameraLabels, onCancelMode: cancelMode, onSyncView: syncSeaView
});
function renderDiagnosticsLogs() {
  $('diagLogs').textContent = diagnostics.format();
  $('diagLogs').scrollTop = $('diagLogs').scrollHeight;
}
async function scanDiagnostics() {
  if (!feed || replacingCheckpoint) return;
  const sequence = ++scanSequence;
  diagScanResult = null;
  $('diagRepairResult').hidden = true;
  $('diagSummary').textContent = '正在读取本地存档…';
  $('diagIssues').replaceChildren();
  $('diagAlignBtn').disabled = $('diagPruneBtn').disabled = $('diagExportBtn').disabled = true;
  try {
    const report = await feed.getDiagnostics();
    if (sequence !== scanSequence) return;
    diagScanResult = report;
    const invalid = report.invalidOrigins || [];
    $('diagSummary').textContent = `已扫描当前运行世界：共 ${report.fishCount} 条鱼，创建者异常 ${invalid.length} 条。`;
    if (!invalid.length) $('diagIssues').textContent = '未发现鱼的创建者异常。';
    else for (const id of invalid.slice(0, 200)) {
      const row = document.createElement('p'); row.textContent = `${id} · 创建者来源异常`; $('diagIssues').append(row);
    }
    $('diagAlignBtn').disabled = !invalid.length;
    diagnostics.record('info', 'diagnostics', `扫描完成：fishes=${report.fishCount} issues=${invalid.length}`);
  } catch (error) {
    if (sequence !== scanSequence) return;
    $('diagSummary').textContent = '无法完成扫描：' + error.message;
    recordError('diagnostics', error);
  } finally {
    if (sequence === scanSequence) $('diagExportBtn').disabled = false;
    renderDiagnosticsLogs();
  }
}
async function applyDiagnosticRepair() {
  if (!diagScanResult || updateFrozen || replacingCheckpoint) return;
  replacingCheckpoint = true;
  $('diagAlignBtn').disabled = $('diagPruneBtn').disabled = $('diagScanBtn').disabled = true;
  try {
    const result = await feed.repairDiagnostics();
    diagnostics.record('info', 'diag-repair', `已无损对齐 ${result.repairedOrigins} 条鱼`);
    replacingCheckpoint = false;
    await scanDiagnostics();
    $('diagRepairResult').textContent = `已无损对齐 ${result.repairedOrigins} 条鱼。`;
  } catch (error) {
    recordError('diag-repair', error);
    $('diagRepairResult').textContent = '修复未写入：' + error.message;
    $('diagAlignBtn').disabled = false;
  } finally {
    replacingCheckpoint = false;
    $('diagRepairResult').hidden = false;
    $('diagScanBtn').disabled = false;
  }
}

async function openDiagnostics() {
  if (!$('diagnosticsDialog').open) $('diagnosticsDialog').showModal();
  await scanDiagnostics();
}
function bindSecretTap(el, threshold = 5, windowMs = 2000) {
  let taps = 0, first = 0;
  el.addEventListener('click', () => {
    const now = performance.now();
    if (!taps || now - first > windowMs) { first = now; taps = 0; }
    taps++;
    if (taps >= threshold) { taps = 0; openDiagnostics(); return; }
  });
}
$('currentVersion').textContent = '当前版本未知';
bindSecretTap($('currentVersion'));
bindSecretTap($('networkStatus'));
for (const title of document.querySelectorAll('dialog:not(#diagnosticsDialog) h2')) bindSecretTap(title);
$('closeDiagnostics').onclick = () => $('diagnosticsDialog').close();
$('diagnosticsDialog').addEventListener('close', () => {
  if (!$('diagnosticsDialog').open) { ++scanSequence; diagScanResult = null; }
});
$('diagScanBtn').onclick = () => scanDiagnostics();
$('diagAlignBtn').onclick = () => applyDiagnosticRepair();
$('diagPruneBtn').onclick = () => toast('启动器只支持有来源凭据的无损修复');
$('diagCopyLogBtn').onclick = async () => { try { await navigator.clipboard.writeText(diagnostics.format()); toast('定位日志已复制'); } catch { toast('复制失败，请手动选中复制'); } };
$('diagClearLogBtn').onclick = () => { diagnostics.clear(); renderDiagnosticsLogs(); };
$('diagExportBtn').onclick = async () => {
  try {
    download(`鱼来-诊断包-${Date.now()}.json`, { format: 'tide-diagnostics-1', at: Date.now(), scan: diagScanResult && { fishCount: diagScanResult.fishCount, invalidOrigins: diagScanResult.invalidOrigins?.length }, logs: diagnostics.list().map(({ at, level, source }) => ({ at, level, source })) });
    toast('诊断摘要已导出');
  } catch (error) {
    toast('导出诊断包失败：' + error.message);
  }
};
const shortcutButtons = { f: 'makeFish', s: 'makeScene', e: 'feed', m: 'seabed', p: 'myFish', o: 'surface', l: 'connect', h: 'help' }, heldShortcuts = new Set();
document.addEventListener('keydown', e => {
  const key = e.key.toLowerCase(), heldKey = e.code || key;
  if (e.ctrlKey && e.shiftKey && !e.altKey && !e.metaKey && key === 'd') { e.preventDefault(); if (!e.repeat) openDiagnostics(); return; }
  if (heldShortcuts.has(heldKey)) { e.preventDefault(); return; }
  if (e.isComposing || e.keyCode === 229) return;
  if (e.key === 'Escape') { cancelMode(); return; }
  const editing = (e.target.matches('input,textarea,select') || e.target.isContentEditable) && e.target.getClientRects().length > 0;
  if (e.ctrlKey || e.metaKey || e.altKey || e.repeat || editing || document.querySelector('dialog[open]')) return;
  const button = shortcutButtons[key]; if (!button) return;
  // Cancel text insertion before the click transfers focus into the new editor.
  e.preventDefault(); heldShortcuts.add(heldKey); $(button).click();
});
document.addEventListener('keyup', e => heldShortcuts.delete(e.code || e.key.toLowerCase()));
window.addEventListener('blur', () => heldShortcuts.clear());
function render(now, snap) {
  if (snap) renderer.presentSwims(world);
  if (trackedFish) {
    const fish = renderer.fishPose(world, trackedFish, now);
    if (fish && followBounds) {
      const rect = viewportController.getObservationRect();
      moveCameraToFish(fish, followBounds, rect);
    }
    else { trackedFish = null; syncSeaView(); toast('这条鱼已不再存活'); }
  }
  try {
    renderer.draw(world, now);
  }
  catch (error) {
    if (!renderer.scene3d) throw error;
    renderer.setMode('2d');
    applyScene3d(false);
    renderer.resize();
    toast('立体海景绘制失败，当前使用平面海景');
    renderer.draw(world, now);
  }
  if (renderer.viewport?.remaining) pageFrames.refresh(false);
}
function syncTabVisibility() {
  pageFrames.setTab(document.hidden);
  if (document.hidden) { lastLifeSeen = Date.now(); saveLifeSeen(); }
  else {
    lifeSince = lastLifeSeen;
    returnVisit = Date.now() - lifeSince > 60000;
    lifeMessage = null;
    refreshPeerStatus();
    if (world) renderLife();
  }
}
function saveLifeSeen() {
  if (!identity) return;
  try { localStorage.setItem('tide.lifeSeenAt:' + identity.actor, String(lastLifeSeen)); } catch {}
}
document.addEventListener('visibilitychange', syncTabVisibility);
if (document.hidden) syncTabVisibility();
setupFrameRateControls(CONFIG.step, rate => {
  renderer.frameRate = rate;
  syncSeaView();
});
if (new URLSearchParams(location.search).get('debug') === '1') openDiagnostics();
start().catch(error => {
  $('startupNotice').hidden = true;
  feed?.close();
  recordError('start', error);
  toast(error.message);
  $('networkStatus').textContent = error.message;
}).then(() => { if ($('diagnosticsDialog').open) scanDiagnostics(); });
