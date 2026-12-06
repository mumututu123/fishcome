import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

import {
  BOT_STATES,
  LocalAIBotController,
  RUOZHIBA_PROFILE,
  buildQwen3Prompt,
  canUseMultiThread,
  chooseThreadCount,
  createSecretTapUnlock,
  mergeChatMessages,
  stripThinkTags,
} from '../www/ai-bot.js';
import { MemeBankRetriever, formatRagBlock } from '../www/ai-rag.js';

test('stripThinkTags removes closed, unclosed, and im_end tags', () => {
  assert.equal(stripThinkTags('<think>abc\ndef</think>\n好笑的回复'), '好笑的回复');
  assert.equal(stripThinkTags('先说半句<think>没闭合的内心戏'), '先说半句');
  assert.equal(stripThinkTags('正文<|im_end|>多余'), '正文');
  assert.equal(stripThinkTags('<think>全是思考'), '');
});

test('buildQwen3Prompt pre-fills empty think block and embeds RAG examples', () => {
  const prompt = buildQwen3Prompt('失眠怎么办', {
    systemPrompt: RUOZHIBA_PROFILE.systemPrompt,
    ragExamples: [{ q: '睡不着', a: '闭眼装死' }],
  });
  assert.match(prompt, /参考风格/);
  assert.match(prompt, /<\|im_start\|>assistant\n<think>\n\n<\/think>\n$/);
});

test('thread selection respects crossOriginIsolated and caps threads for weak CPUs', () => {
  assert.equal(canUseMultiThread({ crossOriginIsolated: false, SharedArrayBuffer }), false);
  assert.equal(chooseThreadCount({ crossOriginIsolated: false, SharedArrayBuffer, navigator: { hardwareConcurrency: 16 } }), 1);
  assert.equal(chooseThreadCount({ crossOriginIsolated: true, SharedArrayBuffer, navigator: { hardwareConcurrency: 2 } }), 1);
  assert.equal(chooseThreadCount({ crossOriginIsolated: true, SharedArrayBuffer, navigator: { hardwareConcurrency: 8 } }), 2);
});

test('MemeBankRetriever loads real www/ai-bank.json, deduplicates query terms, and supports custom extractors', () => {
  const bankPath = path.resolve('www/ai-bank.json');
  const bank = JSON.parse(fs.readFileSync(bankPath, 'utf8'));
  assert.ok(bank.length >= 2000, `expected >= 2000 items, got ${bank.length}`);

  const retriever = new MemeBankRetriever(bank);
  const sampleQ = Array.isArray(bank[0]) ? bank[0][0] : bank[0].q;
  const hits = retriever.search(sampleQ, { k: 3 });
  assert.ok(hits.length > 0);
  assert.ok(hits.every(h => h.q !== sampleQ));
  assert.match(formatRagBlock(hits), /问：/);

  // Custom corpus extractor
  const lore = new MemeBankRetriever(
    [{ title: '海底火山喷发', body: '会落下岩浆' }, { title: '海草冒泡', body: '白色气泡' }],
    { textOf: item => item.title }
  );
  const loreHits = lore.search('火山岩浆', { k: 1 });
  assert.equal(loreHits[0].title, '海底火山喷发');
});

test('LocalAIBotController enforces default OFF, n_ctx=512, stream=true, profile injection, and clean unload', async () => {
  let loadedParams = null;
  let exitCalled = 0;
  let capturedOpts = null;

  const fakeWllama = {
    async loadModelFromUrl(url, params) {
      loadedParams = { url, ...params };
    },
    async createCompletion(opts) {
      capturedOpts = opts;
      opts.onData?.({ choices: [{ text: '<think>hidden</think>' }] });
      opts.onData?.({ choices: [{ text: '把闹钟砸了就不算迟到' }] });
    },
    async exit() {
      exitCalled++;
    },
  };

  const bot = new LocalAIBotController({
    wllamaFactory: async () => fakeWllama,
    fetchFn: async () => ({ ok: true, json: async () => [{ q: '迟到怎么办', a: '把表调慢' }] }),
    idleUnloadMs: 0,
  });

  assert.equal(bot.snapshot().state, BOT_STATES.OFF);
  assert.equal(loadedParams, null);

  await bot.load('/local/assets/fishcome-rzb-0.6b-q4_k_m', { n_threads: 1 });
  assert.equal(bot.snapshot().state, BOT_STATES.READY);
  assert.equal(loadedParams.n_ctx, 512);
  assert.equal(loadedParams.n_gpu_layers, 0);
  assert.equal(loadedParams.useCache, false);
  assert.equal(loadedParams.n_threads, 1);

  const reply = await bot.generate('上班老是迟到怎么办');
  assert.equal(reply, '把闹钟砸了就不算迟到');
  assert.equal(capturedOpts.stream, true);
  assert.match(capturedOpts.prompt, /<think>\n\n<\/think>\n$/);

  await bot.unload();
  assert.equal(bot.snapshot().state, BOT_STATES.OFF);
  assert.equal(exitCalled, 1);
});

test('LocalAIBotController cleans up worker on load failure and mid-load unload (no zombie leak)', async () => {
  let failExits = 0;
  const botFail = new LocalAIBotController({
    wllamaFactory: async () => ({
      async loadModelFromUrl() { throw new Error('boom'); },
      async exit() { failExits++; },
    }),
    idleUnloadMs: 0,
  });
  await assert.rejects(() => botFail.load('/local/assets/x'), /boom/);
  assert.equal(failExits, 1);
  assert.equal(botFail.snapshot().state, BOT_STATES.ERROR);

  // Mid-load unload must prevent zombie READY resurrection and exit the late worker
  let resolveLoad;
  let zombieExits = 0;
  const botRace = new LocalAIBotController({
    wllamaFactory: async () => ({
      loadModelFromUrl: () => new Promise(r => { resolveLoad = r; }),
      async exit() { zombieExits++; },
    }),
    idleUnloadMs: 0,
  });
  const loadPromise = botRace.load('/local/assets/x');
  await new Promise(r => setTimeout(r, 10));
  await botRace.unload('user cancelled');
  resolveLoad();
  await loadPromise;
  assert.equal(botRace.snapshot().state, BOT_STATES.OFF);
  assert.equal(botRace.snapshot().loaded, false);
  assert.equal(zombieExits, 1);
});

test('LocalAIBotController cancel mid-stream restores READY and timeout unloads worker', async () => {
  let exits = 0;
  const bot = new LocalAIBotController({
    generateTimeoutMs: 40,
    wllamaFactory: async () => ({
      async loadModelFromUrl() {},
      createCompletion({ abortSignal }) {
        return new Promise((resolve, reject) => {
          abortSignal.addEventListener('abort', () => {
            const err = new Error('aborted');
            err.name = 'AbortError';
            reject(err);
          });
        });
      },
      async exit() { exits++; },
    }),
    fetchFn: async () => ({ ok: true, json: async () => [] }),
    idleUnloadMs: 0,
  });

  await bot.load('/local/assets/x');

  // Manual cancel -> returns '' and restores READY
  const genPromise = bot.generate('你好');
  await new Promise(r => setTimeout(r, 5));
  bot.cancel();
  assert.equal(await genPromise, '');
  assert.equal(bot.snapshot().state, BOT_STATES.READY);
  assert.equal(exits, 0);

  // Timeout -> unloads worker and sets ERROR
  await assert.rejects(() => bot.generate('超时测试'));
  assert.equal(bot.snapshot().state, BOT_STATES.ERROR);
  assert.equal(exits, 1);
});

test('mergeChatMessages merges local bot replies without mutating world chat array', () => {
  const worldChats = [{ id: 'w1', t: 100, body: { text: '你好' } }];
  const localBot = [{ id: 'ai1', localBot: true, t: 150, body: { nick: '弱智吧嘴替', text: '你也好' } }];
  const merged = mergeChatMessages(worldChats, localBot);
  assert.equal(merged.length, 2);
  assert.equal(worldChats.length, 1);
  assert.equal(merged[1].localBot, true);
});

test('createSecretTapUnlock requires 5 consecutive taps within window and persists unlock', () => {
  const mem = new Map();
  const storage = { getItem: k => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, String(v)) };
  let now = 1000;
  const gate = createSecretTapUnlock({ requiredTaps: 5, windowMs: 2000, storage, nowFn: () => now });

  assert.equal(gate.isUnlocked(), false);
  for (let i = 0; i < 4; i++) {
    now += 200;
    assert.equal(gate.tap(), false);
  }
  assert.equal(gate.isUnlocked(), false);

  now += 3000;
  for (let i = 0; i < 4; i++) {
    now += 150;
    assert.equal(gate.tap(), false);
  }
  now += 150;
  assert.equal(gate.tap(), true);
  assert.equal(gate.isUnlocked(), true);

  const gate2 = createSecretTapUnlock({ requiredTaps: 5, windowMs: 2000, storage });
  assert.equal(gate2.isUnlocked(), true);
});
