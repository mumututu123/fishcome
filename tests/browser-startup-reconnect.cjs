const assert = require('node:assert/strict');
const { withNativeLaunchers, ready, connect, chat } = require('./native-browser.cjs');

withNativeLaunchers(async ({ launch, browser }) => {
  const first = await launch(), second = await launch(), third = await launch();
  const chromium = await browser(), errors = [];
  async function open(node, nick) {
    const page = await chromium.newPage();
    page.on('pageerror', error => errors.push(error.message));
    await ready(page, node, nick);
    return page;
  }
  const a = await open(first, '隔离甲'), b = await open(second, '隔离乙');
  await a.evaluate(() => {
    window.mergeNotices = 0;
    new MutationObserver(records => {
      if (records.some(({ target }) => target.textContent === '两片海合流了')) window.mergeNotices++;
    }).observe(document.querySelector('#toast'), { childList: true });
  });
  await connect(b, first);
  await a.waitForFunction(() => mergeNotices === 1 && Object.keys(tide.world.data.roots).length === 2);
  await b.waitForFunction(() => Object.keys(tide.world.data.roots).length === 2);
  // Referral reward E2E (legacy address-only invite awards first connected peer A: 20 -> 30).
  await a.waitForFunction(() => tide.balance() === 30);
  assert.equal(await b.evaluate(() => tide.balance()), 20);
  const state = page => page.evaluate(() => ({ actor: tide.identity.actor, roots: Object.keys(tide.world.data.roots).sort() }));
  const expected = await state(b);
  assert.deepEqual(Object.keys((await second.query('snapshot')).roots).sort(), expected.roots);
  const initialNode = await b.evaluate(() => tide.network.node);
  const expectedChats = ['首次合流的消息', '首次合流的回复'];
  await chat(b, a, expectedChats[0]); await chat(a, b, expectedChats[1]);
  for (let i = 0; i < 2; i++) {
    await b.reload(); await b.waitForFunction(() => window.tide);
    assert.deepEqual(await state(b), expected);
    assert.equal(await b.evaluate(() => tide.network.node), initialNode, 'browser reload does not replace the TCP node');
    assert.equal(await a.evaluate(() => tide.balance()), 30, 'reload must not double-award referral');
    const snapshot = await second.query('snapshot');
    assert.deepEqual(Object.keys(snapshot.roots).sort(), expected.roots);
    const saved = Object.values(snapshot.chats).map(c => c.body.text);
    for (const message of expectedChats) {
      assert(saved.includes(message), 'native reload lost chat: ' + message);
      await b.locator('#chatMessages .message').filter({ hasText: message }).waitFor();
    }
    const sent = '重连后发出消息' + i, reply = '仍能收到回复' + i;
    await chat(b, a, sent);
    await chat(a, b, reply);
    expectedChats.push(sent, reply);
    assert.equal(await a.evaluate(() => mergeNotices), 1);
  }
  // Referral reward E2E (actor-bound YL1 invite copied from B's UI awards B: 20 -> 30).
  const bInvite = await b.locator('#myUrl').inputValue();
  assert(bInvite.startsWith('YL1.'), 'expected actor-bound YL1 invite');
  const c = await open(third, '隔离丙');
  await c.locator('#connect').click();
  await c.locator('#peerUrl').fill(bInvite);
  await c.locator('#connectionForm .primary').click();
  await c.locator('#connectionDialog').waitFor({ state: 'hidden', timeout: 35000 });
  await a.waitForFunction(() => Object.keys(tide.world.data.roots).length === 3 && mergeNotices === 2);
  await b.waitForFunction(() => tide.balance() === 30);
  assert.equal(await c.evaluate(() => tide.balance()), 20);
  await chat(c, a, '新来的一片海');
  assert.equal(await a.evaluate(() => mergeNotices), 2);

  // No-reload launcher restart E2E: keep tab B open without reload or manual connect.
  await second.stop();
  const offlineMessage = '伙伴重启期间保存的消息';
  await chat(a, a, offlineMessage);
  await second.start();
  const restartedNode = (await second.query('peers')).nodeId;
  assert.notEqual(restartedNode, initialNode);
  await b.waitForFunction(id => tide.network.node === id && tide.network.peers.length > 0, restartedNode, { timeout: 20000 });
  await b.locator('#chatMessages .message').filter({ hasText: offlineMessage }).waitFor();
  await chat(a, b, '无刷新重启自动重连消息');
  // HTTP endpoints (diagnostics scan) must succeed with the auto-refreshed launcher token.
  await b.keyboard.press('Control+Shift+D');
  await b.locator('#diagnosticsDialog').waitFor({ state: 'visible', timeout: 10000 });
  await b.locator('#diagScanBtn').click();
  await b.waitForFunction(() => document.querySelector('#diagSummary').textContent.includes('条鱼'));
  await b.locator('#closeDiagnostics').click();

  // Multi-browser profile isolation, non-default mesh/invite routing, and local profile recovery UI on the same launcher (first).
  const aActor = await a.evaluate(() => tide.identity.actor);
  assert.equal(await a.evaluate(() => tide.profileId), 'default');
  const fourth = await launch();
  const d = await open(fourth, '隔离丁');
  const ctx2 = await chromium.newContext();
  try {
    const p2 = await ctx2.newPage();
    p2.on('pageerror', error => errors.push(error.message));
    await p2.goto(first.base);
    await p2.locator('#welcomeDialog').waitFor({ state: 'visible', timeout: 10000 });
    await p2.locator('#recoverProfileBox').waitFor({ state: 'visible', timeout: 5000 });
    await p2.locator('#nickInput').fill('同机二号');
    await p2.locator('#welcomeForm .primary').click();
    await p2.waitForFunction(() => window.tide);
    assert.notEqual(await p2.evaluate(() => tide.profileId), 'default');
    assert.notEqual(await p2.evaluate(() => tide.identity.actor), aActor);
    assert.equal(await p2.evaluate(() => Object.keys(tide.world.data.roots).length), 1);
    const p2Invite = await p2.locator('#myUrl').inputValue();
    assert(p2Invite.startsWith('YL1.'), 'expected actor-bound YL1 invite for non-default profile');
    // Colleague D connects via p2's actor-bound invite -> must route to p2 (not default A).
    await d.locator('#connect').click();
    await d.locator('#peerUrl').fill(p2Invite);
    await d.locator('#connectionForm .primary').click();
    await d.locator('#connectionDialog').waitFor({ state: 'hidden', timeout: 35000 });
    await p2.waitForFunction(() => Object.keys(tide.world.data.roots).length === 2);
    await d.waitForFunction(() => Object.keys(tide.world.data.roots).length === 2);
    await chat(d, p2, '副号浏览器直连消息');
    assert.equal(await a.evaluate(() => Object.keys(tide.world.data.roots).length), 3);
    assert.equal(await a.evaluate(() => Object.values(tide.world.data.chats).some(m => m.body.text === '副号浏览器直连消息')), false);
  } finally { await ctx2.close(); }

  const ctx3 = await chromium.newContext();
  try {
    const p3 = await ctx3.newPage();
    p3.on('pageerror', error => errors.push(error.message));
    await p3.goto(first.base);
    await p3.locator('#welcomeDialog').waitFor({ state: 'visible', timeout: 10000 });
    await p3.locator('#recoverProfileSelect').selectOption('default');
    await p3.locator('#recoverProfileBtn').click();
    await p3.waitForFunction(() => window.tide);
    assert.equal(await p3.evaluate(() => tide.profileId), 'default');
    assert.equal(await p3.evaluate(() => tide.identity.actor), aActor);
  } finally { await ctx3.close(); }

  assert.deepEqual(errors, []);
  console.log('Native merge, referrals, no-reload restart reconnect, multi-profile isolation and recovery passed.');
}).catch(error => { console.error(error); process.exitCode = 1; });
