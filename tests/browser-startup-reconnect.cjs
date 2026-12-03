const assert = require('node:assert/strict');
const { test } = require('node:test');
const { setTimeout: pause } = require('node:timers/promises');
const { setup, prepareInvite, invite, chat } = require('./browser-network-fixture.cjs');

test('真实合流只提醒一次，同一身份刷新两次后仍能双向同步', async t => {
  const { launch, open, ready, errors } = await setup(t);
  const first = await launch(), second = await launch();
  const a = await open(first.url, '隔离甲'), b = await open(second.url, '隔离乙');
  await a.evaluate(() => {
    window.mergeNotices = 0;
    new MutationObserver(records => {
      if (records.some(({ target }) => /^(已接入伙伴，两个世界正在合流|两片海合流了)$/.test(target.textContent))) window.mergeNotices++;
    }).observe(document.querySelector('#toast'), { childList: true });
  });
  await invite(b, first.url);
  await a.waitForFunction(() => mergeNotices === 1 && Object.keys(tide.world.data.roots).length === 2);
  await b.waitForFunction(() => Object.keys(tide.world.data.roots).length === 2);
  const state = page => page.evaluate(() => ({ actor: tide.identity.actor, roots: Object.keys(tide.world.data.roots).sort() }));
  const expected = await state(b);
  await b.waitForFunction(async roots => {
    const { get } = await import('/storage.js');
    const saved = await get('checkpoint', { observeCheckpoint: false });
    const storedRoots = Object.keys(saved?.world?.roots ?? {});
    return storedRoots.length === roots.length && roots.every(root => storedRoots.includes(root));
  }, expected.roots, { polling: 50 });

  for (let i = 0; i < 2; i++) {
    const priorNode = await b.evaluate(() => tide.network.node);
    await b.reload();
    await ready(b);
    assert.deepEqual(await state(b), expected, '刷新后应从本地存档恢复已合流的世界');
    const currentNode = await b.evaluate(() => tide.network.node);
    assert.notEqual(currentNode, priorNode);
    await a.waitForFunction(node => tide.network.peers.some(peer => peer.node === node), currentNode);
    await chat(b, a, '重连后发出消息' + i);
    if (i === 1) await chat(a, b, '仍能收到回复');
    assert.deepEqual(await state(b), expected);
    assert.equal(await a.evaluate(() => mergeNotices), 1, '重连不应重复提示合流');
  }
  const c = await open((await launch()).url, '隔离丙');
  await invite(c, second.url);
  await a.waitForFunction(() => Object.keys(tide.world.data.roots).length === 3 && mergeNotices === 2);
  await chat(c, a, '新来的一片海');
  assert.equal(await a.evaluate(() => mergeNotices), 2, '经伙伴转发的合流也只应提醒一次');
  assert.deepEqual(errors, []);
});

test('两位玩家同时邀请对方后只建立一条直连，两边都能继续聊天', async t => {
  const { launch, open } = await setup(t);
  const first = await launch(), second = await launch();
  const a = await open(first.url, '相邀甲'), b = await open(second.url, '相邀乙');
  await Promise.all([prepareInvite(a, second.url), prepareInvite(b, first.url)]);

  // Delay only the outbound offers so each player has started dialing when
  // the other player's offer arrives. All signaling and WebRTC remain real.
  const offers = [];
  for (const page of [a, b]) {
    await page.route('**/local/relay', async route => {
      if (route.request().postDataJSON().signal.type !== 'offer') return route.continue();
      offers.push(route);
      if (offers.length === 2) await Promise.all(offers.map(offer => offer.continue()));
    });
  }
  await Promise.all([a, b].map(page => page.locator('#connectionForm .primary').click()));
  for (const page of [a, b]) {
    await page.waitForFunction(() => !document.querySelector('#connectionDialog').open ||
      document.querySelector('#toast').textContent.includes('无法接受连接'));
    assert.equal(await page.locator('#connectionDialog').isVisible(), false,
      '双方同时提交邀请后，每一端都应完成配对');
    await page.waitForFunction(() => tide.network.peers.length === 1 && Object.keys(tide.world.data.roots).length === 2);
  }
  await chat(a, b, '两端同时邀请后发出');
  await chat(b, a, '收到对方的回复');
});

test('启动器原端口重启后，已打开的页面重新登记并接受新邀请', async t => {
  const { launch, open } = await setup(t);
  const first = await launch(), second = await launch();
  const a = await open(first.url, '重启甲'), b = await open(second.url, '重启乙');
  const node = await a.evaluate(() => tide.network.node);
  await first.stop();
  await launch(first.port);
  let clients;
  const deadline = Date.now() + 15000;
  do {
    clients = (await (await fetch(first.url + '/status')).json()).clients;
    if (clients.some(client => client.id === node)) break;
    await pause(200);
  } while (Date.now() < deadline);
  assert(clients.some(client => client.id === node), '启动器重开后，原页面应重新出现在在线玩家列表');
  await invite(b, first.url);
  await b.waitForFunction(() => tide.network.peers.length === 1 && Object.keys(tide.world.data.roots).length === 2);
  await chat(b, a, '重启后收到新邀请');
  await chat(a, b, '原页面仍能回复');
});
