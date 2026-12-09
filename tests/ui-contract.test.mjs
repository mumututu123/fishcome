import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync, existsSync } from 'node:fs';
import { join, relative, resolve, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

test('发布页面包含 app.js 与所有 ui 模块使用的固定元素', () => {
  const html = readFileSync(new URL('../www/index.html', import.meta.url), 'utf8');
  const ui = new URL('../www/ui/', import.meta.url);
  const modules = [new URL('../www/app.js', import.meta.url), ...readdirSync(ui).filter(name => name.endsWith('.js')).map(name => new URL(name, ui))];
  const app = modules.map(file => readFileSync(file, 'utf8')).join('\n');
  const ids = new Set([...html.matchAll(/id="([^"]+)"/g)].map(match => match[1]));
  const required = [...new Set([...app.matchAll(/\$\(\s*['"]([^'"]+)['"]\s*\)/g)].map(match => match[1]))];
  assert.deepEqual(required.filter(id => !ids.has(id)), []);
  assert(ids.has('worldLabel') && ids.has('networkStatus'));
});

test('拼豆画板的固定控件存在且页面元素标识不重复', () => {
  const html = readFileSync(new URL('../www/index.html', import.meta.url), 'utf8');
  const creator = readFileSync(new URL('../www/creator.js', import.meta.url), 'utf8');
  const ids = [...html.matchAll(/id="([^"]+)"/g)].map(match => match[1]);
  assert.equal(new Set(ids).size, ids.length);
  const required = [...new Set([...creator.matchAll(/\$\('([^']+)'\)/g)].map(match => match[1]))];
  assert.deepEqual(required.filter(id => !ids.includes(id)), []);
});

test('canvas overlays do not use backdrop filters', () => {
  assert.doesNotMatch(readFileSync(new URL('../www/style.css', import.meta.url), 'utf8'), /backdrop-filter\s*:/i);
});
test('app starts native feed after read-only migration and does not start legacy workers or persistence', () => {
  const app = readFileSync(new URL('../www/app.js', import.meta.url), 'utf8');
  assert.match(app, /import\s*\{[^}]*BinaryFeed[^}]*\}\s*from\s*['"]\.\/render\/binary-feed\.js['"]/);
  assert.doesNotMatch(app, /from\s*['"][^'"]*(?:simulation-client|simulation-changes|network|ordered-session|ordered-archive|world-broadcast|render-client|storage|checkpoint-pages|replica)\.js['"]/);
  assert.doesNotMatch(app, /\b(?:new Worker|startSimulationClock|saveInternal|saveHandoff|putMany)\b/);
  assert.match(app, /await migrateIndexedDBToNative\(\{\s*token:\s*meta\.token,\s*profileId\s*\}\)/);
  assert(app.indexOf('await migrateIndexedDBToNative') < app.indexOf('await feed.start()'));
  for (const command of ['op', 'chat', 'connect', 'nick']) assert.match(app, new RegExp("feed\\.sendCommand\\(['\"]" + command));
});
test('view store explicitly resets caches for native state snapshots', async () => {
  const { SeaViewStore } = await import('../www/ui/store.js');
  const world = { data: { fishes: {}, scenes: {}, ops: {}, breeding: {}, chars: {} }, myFishes: () => [], wallet: () => 20 };
  const store = new SeaViewStore();
  try {
    store.bindWorld(world, 'me');
    assert.equal(store.getWallet(world, 'me'), 20);
    world.wallet = () => 19;
    store.resetWorld(world);
    assert.equal(store.getWallet(world, 'me'), 19);
  } finally { store.dispose(); }
});
test('native view catalog uses authoritative origin records even when operation bodies are cold', async () => {
  const { SeaViewStore } = await import('../www/ui/store.js');
  const origin = { id: 'fish', actor: 'me', nick: 'old', created: 100, size: 3 };
  const world = { data: { fishes: { fish: { id: 'fish' } }, scenes: {}, ops: {}, breeding: {}, chars: {}, origins: { fish: origin }, participants: { me: 'new' } } };
  const store = new SeaViewStore();
  try {
    store.bindWorld(world, 'me');
    assert.equal(store.getOwnedCount(world, 'me'), 1);
    assert.deepEqual(store.getCatalog(world).get('fish'), { ...origin, nick: 'new', alive: true, number: 1 });
  } finally { store.dispose(); }
});
test('the native app refreshes peer status independently of topology changes', () => {
  const app = readFileSync(new URL('../www/app.js', import.meta.url), 'utf8');
  assert.match(app, /await feed\.getPeers\(\)/);
  const connect = app.slice(app.indexOf("$('connectionForm').onsubmit"), app.indexOf("$('copyUrl').onclick"));
  assert.match(connect, /await trackCommand\(feed\.sendCommand\('connect', \{ invite: code \}\)\);[^\n]*\s+await refreshPeerStatus\(\)/);
});

test('native snapshots notify once for shared-root merges, not initial load, reload or reset', async () => {
  const { runInNewContext } = await import('node:vm');
  const app = readFileSync(new URL('../www/app.js', import.meta.url), 'utf8');
  const handler = app.slice(app.indexOf('function onState(next)'), app.indexOf('function onPose('));
  const notices = [], context = {
    feed: { identity: {}, histories: {}, peers: {} }, performance: { now: () => 0 },
    setPeerStatus() {}, archiveStore: {}, newArchiveStore: () => ({}), chatPanel: { invalidate() {} },
    stopObserving() {}, viewStore: { resetWorld() {} }, renderer: { worldChanged() {} },
    pageFrames: { setActive() {}, committed() {} }, renderChat() {}, update() {}, toast: text => notices.push(text)
  };
  runInNewContext('let previousRoot, previousRoots, previousChats, lastStateTick, world, identity, histories, progressAt, olderChats, chatLimit; ' + handler, context);
  for (const roots of [['a'], ['a'], ['a', 'b'], ['a', 'b'], ['c'], ['c', 'd'], ['d', 'c']]) {
    context.onState({ id: roots[0], roots, data: { chats: {} } });
  }
  assert.deepEqual(notices, ['两片海合流了', '两片海合流了']);
});

test('a pose for the just hydrated snapshot does not request a second default draw', async () => {
  const { runInNewContext } = await import('node:vm');
  const app = readFileSync(new URL('../www/app.js', import.meta.url), 'utf8');
  const handler = app.slice(app.indexOf('function onPose('), app.indexOf('function updateCameraLabels('));
  let commits = 0, presentations = 0;
  const world = { data: { tick: 500 } };
  const context = { world, lastStateTick: 500, selected: null,
    renderer: { presentSwims() { presentations++; } }, pageFrames: { committed() { commits++; } },
    updateHourProgress() {}, $: () => ({ open: false }) };
  runInNewContext(handler, context);
  context.onPose({});
  assert.equal(commits, 0);
  world.data.tick = 1000;
  context.onPose({});
  assert.equal(commits, 1);
  assert.equal(presentations, 2, 'all pose data still reaches the renderer');
});

test('periodic onState updates keep explicit frame-rate cadence without forcing pageFrames.refresh', async () => {
  const { runInNewContext } = await import('node:vm');
  const app = readFileSync(new URL('../www/app.js', import.meta.url), 'utf8');
  const slice = app.slice(app.indexOf('function syncSeaView('), app.indexOf('function updateNetworkLabels('));
  let commits = 0, refreshes = 0;
  const noopEl = () => ({ textContent: '', open: false });
  const context = {
    performance, Set, Math, Object,
    CONFIG: { shallow: 40 },
    feed: { identity: { actor: 'a', nick: 'n' }, histories: {}, peers: [] },
    setPeerStatus() {}, archiveStore: {}, newArchiveStore: () => ({}), chatPanel: { invalidate() {} },
    stopObserving() {}, viewStore: { resetWorld() {}, bindWorld() {}, getCounts: () => ({ fish: 1, scene: 1 }) },
    renderer: { worldChanged() {}, frameRate: 6, camera: { y: 10 }, scale: 1 },
    pageFrames: { setActive() {}, setRate() {}, committed() { commits++; }, refresh() { refreshes++; } },
    ArchiveStore: class {},
    renderChat() {}, updateNetworkLabels() {}, renderLife() {}, balance: () => 20,
    $: noopEl, selected: null, trackedFish: null, toast() {}
  };
  runInNewContext('let world, identity, histories, progressAt, olderChats, chatLimit; ' + slice, context);
  context.onState({ id: 'r1', roots: ['r1'], data: { tick: 500, chats: {} } });
  assert.equal(commits, 1);
  assert.equal(refreshes, 0, 'onState must not bypass SeaFrames.committed() by forcing pageFrames.refresh()');
  context.update();
  assert.equal(refreshes, 1, 'explicit UI/camera update() still requests a refresh');
});

test('Task 25b coverage inventory includes every test file once and references real Go tests', () => {
  const map = readFileSync(new URL('../tasks/test-coverage-map.md', import.meta.url), 'utf8');
  const rows = [...map.split('## Retired')[0].matchAll(/^\| `([^`]+)` \| `(KEEP|MIGRATED|COVERED_BY_GO|LEGACY_BROWSER|BENCH_OR_HELPER)` \| (.+) \|$/gm)];
  const testRoot = fileURLToPath(new URL('./', import.meta.url));
  const wwwRoot = fileURLToPath(new URL('../www/', import.meta.url));
  const files = readdirSync(testRoot, { recursive: true, withFileTypes: true })
    .filter(entry => entry.isFile()).map(entry => relative(testRoot, join(entry.parentPath, entry.name)).replaceAll('\\', '/')).sort();
  const mapped = rows.map(row => row[1]).sort();
  assert.deepEqual(mapped, files);
  const retired = [...map.split('## Retired')[1].matchAll(/^\| `([^`]+)` \| `(RETIRED)` \| (.+) \|$/gm)];
  assert.equal(new Set(retired.map(row => row[1])).size, retired.length);
  assert(retired.every(row => !files.includes(row[1])), 'retired files must not be present');
  for (const [, file, kind, description] of [...rows, ...retired]) {
    const references = [...description.matchAll(/\b(sim|store|profile|mesh|crypto|launcher)\.(Test\w+)/g)];
    if (kind === 'COVERED_BY_GO' || (kind === 'RETIRED' && file !== 'render-inbox.test.mjs')) assert(references.length, `${file} has no Go coverage citation`);
    for (const [, pkg, name] of references) {
      const directory = new URL(pkg === 'launcher' ? '../launcher/' : `../internal/${pkg}/`, import.meta.url);
      const sources = readdirSync(directory).filter(name => name.endsWith('_test.go')).map(file => readFileSync(new URL(file, directory), 'utf8'));
      assert(sources.some(source => source.includes(`func ${name}(`)), `${file}: missing ${pkg}.${name}`);
    }
    if ((kind === 'KEEP' || kind === 'MIGRATED') && file !== 'hot-update-legacy-windows.cjs' && /\.(?:cjs|mjs|js)$/.test(file)) {
      const source = readFileSync(join(testRoot, file), 'utf8');
      for (const [, specifier] of source.matchAll(/(?:\bfrom\s*|\bimport\s*\(\s*)['"]([^'"]+)['"]/g)) {
        let wwwRel = null;
        if (specifier.includes('/www/')) wwwRel = specifier.split('/www/')[1];
        else if (specifier.startsWith('../www/')) wwwRel = specifier.slice('../www/'.length);
        else if ((specifier.startsWith('./') || specifier.startsWith('/')) && specifier.endsWith('.js')) wwwRel = specifier.replace(/^\.?\/+/, '');
        if (!wwwRel) continue;
        assert(existsSync(join(wwwRoot, wwwRel)), `${file} (${kind}) imports missing www/${wwwRel}; fix import or reclassify as LEGACY_BROWSER`);
        assert(wwwRel !== 'network.js' && wwwRel !== 'storage.js', `${file} (${kind}) imports empty legacy stub www/${wwwRel}; fix import or reclassify as LEGACY_BROWSER`);
      }
      assert(!/route\s*===\s*['"]\/local\/events['"]/.test(source), `${file} (${kind}) mocks legacy /local/events without native /ws launcher; migrate or reclassify as LEGACY_BROWSER`);
    }
  }
});


test('every shipped JavaScript import resolves and the legacy launcher stubs stay empty', () => {
  const root = fileURLToPath(new URL('../www/', import.meta.url));
  const files = readdirSync(root, { recursive: true, withFileTypes: true })
    .filter(entry => entry.isFile() && entry.name.endsWith('.js'));
  for (const entry of files) {
    const file = join(entry.parentPath, entry.name), source = readFileSync(file, 'utf8');
    for (const [, specifier] of source.matchAll(/(?:\bfrom\s*|\bimport\s*(?:\(\s*)?)['"]([^'"]+)['"]/g)) {
      if (!specifier.startsWith('.')) continue;
      assert(existsSync(resolve(dirname(file), specifier)), file + ' imports missing ' + specifier);
      assert(!/\/(?:network|storage)\.js$/.test(specifier), file + ' imports a legacy stub');
    }
  }
  for (const name of ['network.js', 'storage.js']) {
    const source = readFileSync(join(root, name), 'utf8');
    assert.equal(source.trim(), '// Legacy C# hot-update stub.');
    assert(Buffer.byteLength(source) <= 32);
  }
});

test('本地嘴替 V2 契约：已移除小抄与本地假消息，包含双模型选择器且元素完整', () => {
  const html = readFileSync(new URL('../www/index.html', import.meta.url), 'utf8');
  const css = readFileSync(new URL('../www/style.css', import.meta.url), 'utf8');
  const app = readFileSync(new URL('../www/app.js', import.meta.url), 'utf8');
  const panel = readFileSync(new URL('../www/ai-panel.js', import.meta.url), 'utf8');

  const ids = new Set([...html.matchAll(/id="([^"]+)"/g)].map(match => match[1]));
  const panelIds = [...new Set([...panel.matchAll(/byId\('([^']+)'\)/g)].map(match => match[1]))];
  assert.deepEqual(panelIds.filter(id => !ids.has(id)), []);
  assert.ok(ids.has('aiBotModelSelect'));
  assert.equal(ids.has('aiBotRagToggle'), false);

  assert.doesNotMatch(html, /aiBotRagToggle|aiBotRagLabel/);
  assert.doesNotMatch(css, /aiBotRagLabel|\.aiLocal|\.aiTag/);
  assert.doesNotMatch(app, /localBotMessages|renderedLocalBotCount|mergeChatMessages|aiLocal|aiTag/);
  assert.doesNotMatch(panel, /aiBotRagToggle|setUseRag|localBot/);
});
