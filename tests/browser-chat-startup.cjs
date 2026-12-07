const assert = require('node:assert/strict');
const { test } = require('node:test');
const { setTimeout: pause } = require('node:timers/promises');
const { setup, invite } = require('./browser-network-fixture.cjs');

async function submitChat(page, text) {
  await page.locator('#chatInput').fill(text);
  await page.locator('#chatForm button').click();
}

function messages(page, text) {
  return page.locator('#chatMessages .message').filter({ hasText: text });
}

async function storedTexts(page) {
  return page.evaluate(async () => {
    const { get } = await import('/storage.js');
    const saved = await get('checkpoint', { observeCheckpoint: false });
    return Object.values(saved.world.chats).map(message => message.body.text);
  });
}

async function abortCheckpointWrites(page) {
  await page.evaluate(() => {
    const put = IDBObjectStore.prototype.put;
    window.restoreWriting = () => { IDBObjectStore.prototype.put = put; };
    IDBObjectStore.prototype.put = function (value, key) {
      const request = put.call(this, value, key);
      if (key === 'checkpoint-head') this.transaction.abort();
      return request;
    };
  });
  return () => page.evaluate(() => window.restoreWriting());
}

async function holdCheckpointWrites(page) {
  // Keep a real competing transaction open until the test releases the write lock.
  await page.evaluate(async () => {
    const { database } = await import('/storage.js');
    const db = await database();
    const tx = db.transaction('items', 'readwrite'), store = tx.objectStore('items');
    let locked = true;
    window.unlockChatStorage = () => { locked = false; };
    await new Promise(resolve => {
      function hold() {
        store.count('checkpoint-head').onsuccess = () => { resolve(); if (locked) hold(); };
      }
      hold();
    });
  });
  return () => page.evaluate(() => window.unlockChatStorage());
}

test('载入期间按钮和快捷键都不打开配对窗口，就绪后两处都能打开', async t => {
  const { launch, open, ready } = await setup(t);
  const { url } = await launch();
  const page = await open(url, '恢复玩家');
  // Pause the real startup request across a reload, keeping the saved world intact.
  let release, intercepted;
  const gate = new Promise(resolve => { release = resolve; });
  const pending = new Promise(resolve => { intercepted = resolve; });
  await page.route('**/local/meta', async route => { intercepted(); await gate; await route.continue(); });
  await page.reload({ waitUntil: 'domcontentloaded' });
  await pending;
  const connect = page.locator('#connect'), dialog = page.locator('#connectionDialog');
  try {
    const rect = await connect.boundingBox();
    await page.mouse.click(rect.x + rect.width / 2, rect.y + rect.height / 2);
    assert.equal(await dialog.isVisible(), false, '恢复完成前按钮应不能打开配对窗口');
    await page.keyboard.press('l');
    assert.equal(await dialog.isVisible(), false, '恢复完成前快捷键应不能打开配对窗口');
  } finally { release(); }
  await ready(page);
  await connect.click();
  assert(await dialog.isVisible());
  await page.locator('#closeConnection').click();
  await page.keyboard.press('l');
  assert(await dialog.isVisible());
});

async function conflictingTabs(t) {
  const { launch, open, ready } = await setup(t);
  const local = await launch(), remote = await launch();
  const page = await open(local.url, '双页玩家'), peer = await open(remote.url, '聊天伙伴');
  await invite(page, remote.url);
  await page.waitForFunction(() => Object.keys(tide.world.data.roots).length === 2);
  await peer.waitForFunction(() => Object.keys(tide.world.data.roots).length === 2);
  const other = await page.context().newPage();
  // Keep this tab local so its chat reaches the older tab only via the shared save.
  await other.route('**/local/probe', route => route.abort());
  await other.goto(local.url);
  await ready(other);
  const first = '另一页已保存的消息';
  await submitChat(other, first);
  const deadline = Date.now() + 5000;
  while (!(await storedTexts(other)).includes(first)) {
    assert(Date.now() < deadline, '第二个标签的消息应先写入共享存档');
    await pause(50);
  }
  return { page, peer, ready, first };
}

test('同账号另一个标签写入后，原页发言能送达伙伴并与另一个标签的消息一起保存', async t => {
  const { page, peer, ready, first } = await conflictingTabs(t);
  const second = '原页面送给伙伴的消息';
  await submitChat(page, second);
  await messages(peer, second).waitFor({ timeout: 8000 });
  const saved = await storedTexts(page);
  assert.equal(saved.filter(text => text === first).length, 1);
  assert.equal(saved.filter(text => text === second).length, 1);
  await page.reload();
  await ready(page);
  assert.equal(await messages(page, first).count(), 1);
  assert.equal(await messages(page, second).count(), 1);
});

test('聊天存档事务中止时保留原文，重新发送只出现一次', async t => {
  const { launch, open } = await setup(t);
  const { url } = await launch();
  const page = await open(url, '草稿玩家');
  const message = '保存失败后我还想重发';
  const restore = await abortCheckpointWrites(page);
  try {
    await submitChat(page, message);
    await page.waitForFunction(() => document.querySelector('#toast').textContent.includes('失败'));
    assert.equal(await page.locator('#chatInput').inputValue(), message, '保存失败时应保留草稿');
    assert.equal(await messages(page, message).count(), 0, '没有成功存档的消息不应显示为已发送');
    assert(!(await storedTexts(page)).includes(message));
  } finally { await restore(); }
  await page.locator('#chatForm button').click();
  await messages(page, message).waitFor();
  assert.equal((await storedTexts(page)).filter(text => text === message).length, 1);
  assert.equal(await page.locator('#chatInput').inputValue(), '');
});

test('伙伴的消息到达旧标签时，也能与另一页先写入的聊天一起保存', async t => {
  const { page, peer, first } = await conflictingTabs(t);
  const incoming = '伙伴发给旧标签的消息';
  const rejected = await page.evaluate(() => tide.network.stats.rejected);
  await submitChat(peer, incoming);
  await messages(page, incoming).waitFor({ timeout: 8000 });
  const deadline = Date.now() + 8000;
  let saved;
  do {
    saved = await storedTexts(page);
    if (saved.includes(incoming)) break;
    const skipped = await page.evaluate(() => tide.network.stats.rejected);
    assert.equal(skipped, rejected, '存档版本冲突不应拒绝已收到的伙伴聊天');
    assert(Date.now() < deadline, '已收到的伙伴聊天应写入共享存档');
    await pause(50);
  } while (true);
  assert.equal(saved.filter(text => text === first).length, 1);
  assert.equal(saved.filter(text => text === incoming).length, 1);
});

test('上条消息保存期间输入了下一条，提交成功后保留新草稿', async t => {
  const { launch, open } = await setup(t);
  const { url } = await launch();
  const page = await open(url, '接着写');
  const first = '这条现在发送', next = '这是我的下一条';
  const unlock = await holdCheckpointWrites(page);
  try {
    await submitChat(page, first);
    await page.locator('#chatInput').fill(next);
  } finally { await unlock(); }
  await messages(page, first).waitFor();
  assert((await storedTexts(page)).includes(first));
  assert.equal(await page.locator('#chatInput').inputValue(), next);
});

test('嘴替等聊天存档后才显示，保存失败或期间输入新内容时保留草稿', async t => {
  const { launch, open } = await setup(t);
  const { url } = await launch();
  const page = await open(url, '嘴替玩家');
  const draft = '这是给嘴替的草稿', next = '我接着写的内容';
  const answer = '嘴替生成的消息';
  const longAnswer = '🐟'.repeat(79) + '海';
  await page.route('**/local/assets/scan', route => route.fulfill({ json: { ok: true, asset: { ready: true }, peers: [] } }));
  // Exercise the real panel and sender without downloading a model.
  await page.evaluate(async answer => {
    const { BOT_STATES, LocalAIBotController } = await import('/ai-bot.js');
    LocalAIBotController.prototype.load = async function () { this._emit({ state: BOT_STATES.READY }); };
    LocalAIBotController.prototype.generate = async () => window.modelReply;
    window.modelReply = answer;
  }, answer);
  const input = page.locator('#chatInput'), reply = page.locator('#aiBotReplyBtn');
  await page.locator('#chatTitle').click({ clickCount: 5 });
  await page.locator('#aiBotLoadBtn').click();
  await input.fill(draft);
  const restore = await abortCheckpointWrites(page);
  try {
    await reply.click();
    await page.waitForFunction(() => /聊天保存.*失败/.test(document.querySelector('#toast').textContent), null, { timeout: 5000 });
    assert.equal(await input.inputValue(), draft, '嘴替回复保存失败时应保留草稿');
    assert.equal(await messages(page, answer).count(), 0, '没有存档的嘴替回复不应显示');
    assert(!(await storedTexts(page)).includes(answer));
  } finally { await restore(); }

  await page.evaluate(async answer => {
    const { Network } = await import('/network.js');
    window.modelReply = answer;
    const makeEnvelope = Network.prototype.makeEnvelope;
    Network.prototype.makeEnvelope = async function (...args) {
      const message = await makeEnvelope.apply(this, args);
      const [kind] = args;
      if (kind === 'chat') window.replySigned = true;
      return message;
    };
  }, longAnswer + '🐟');
  const unlock = await holdCheckpointWrites(page);
  try {
    await reply.click();
    await page.waitForFunction(() => window.replySigned === true, null, { timeout: 5000 });
    assert.equal(await messages(page, longAnswer).count(), 0, '嘴替回复应等待存档事务结束');
    await input.fill(next);
  } finally { await unlock(); }
  await messages(page, longAnswer).waitFor();
  assert.equal((await storedTexts(page)).filter(text => text === longAnswer).length, 1);
  assert.equal(await input.inputValue(), next);
});
