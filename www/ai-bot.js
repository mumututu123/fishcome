// Generic browser-side WebAssembly (wllama) inference controller + profile registry.
// Default OFF: zero network/WASM/Worker cost until explicitly loaded.

import { MemeBankRetriever, formatRagBlock } from './ai-rag.js';

export const BOT_STATES = Object.freeze({
  OFF: 'off',
  LOADING: 'loading',
  READY: 'ready',
  THINKING: 'thinking',
  ERROR: 'error',
});

export const DEFAULT_LOAD_OPTIONS = Object.freeze({
  n_ctx: 512,
  n_batch: 64,
  n_gpu_layers: 0,
  useCache: false,
  warmup: false,
});

export const DEFAULT_GENERATE_OPTIONS = Object.freeze({
  max_tokens: 48,
  temperature: 0.75,
  top_p: 0.9,
  top_k: 40,
  penalty_repeat: 1.12,
  timeoutMs: 25000,
});

export function stripThinkTags(text) {
  return String(text || '')
    .replace(/<think>[\s\S]*?<\/think>/gi, '')
    .replace(/<think>[\s\S]*$/gi, '')
    .replace(/<\|im_end\|>[\s\S]*$/gi, '')
    .replace(/<\|endoftext\|>[\s\S]*$/gi, '')
    .trim();
}

export function buildQwen3Prompt(userText, { systemPrompt = '', ragExamples = [] } = {}) {
  const cleanUser = String(userText || '').trim().slice(0, 160);
  const ragBlock = formatRagBlock(ragExamples);
  const fullSystem = ragBlock ? `${systemPrompt}\n${ragBlock}` : systemPrompt;
  return (
    `<|im_start|>system\n${fullSystem}<|im_end|>\n` +
    `<|im_start|>user\n${cleanUser}<|im_end|>\n` +
    `<|im_start|>assistant\n<think>\n\n</think>\n`
  );
}

export const RUOZHIBA_PROFILE = Object.freeze({
  id: 'ruozhiba-0.6b',
  name: '弱智吧嘴替',
  assetId: 'fishcome-rzb-0.6b-q4_k_m',
  systemPrompt:
    '你是弱智吧老哥，擅长一本正经地说出荒诞反逻辑的冷幽默回复。回答极短（1-2句），直接抛梗，绝不说AI客套话。',
  bankUrl: '/ai-bank.json',
  stopTokens: Object.freeze(['<|im_end|>', '<|endoftext|>']),
  buildPrompt: buildQwen3Prompt,
  postProcess: stripThinkTags,
  loadOptions: DEFAULT_LOAD_OPTIONS,
  generateOptions: DEFAULT_GENERATE_OPTIONS,
  fallbackReply: '（脑子转冒烟了，一时没接上梗）',
  defaultSeedPrompt: '今天上班摸鱼被抓了怎么办',
});

export const AI_PROFILES = Object.freeze({
  [RUOZHIBA_PROFILE.id]: RUOZHIBA_PROFILE,
});

export function canUseMultiThread(env = globalThis) {
  return Boolean(env?.crossOriginIsolated && typeof env?.SharedArrayBuffer !== 'undefined');
}

export function chooseThreadCount(env = globalThis) {
  if (!canUseMultiThread(env)) return 1;
  const cores = Number(env?.navigator?.hardwareConcurrency || 2);
  // Keep CPU headroom for Fishcome's simulation worker + canvas renderer.
  return cores >= 4 ? 2 : 1;
}

export function mergeChatMessages(worldMessages, localBotMessages) {
  const merged = [...(worldMessages || []), ...(localBotMessages || [])];
  merged.sort((a, b) => (a.t || 0) - (b.t || 0) || String(a.id || '').localeCompare(String(b.id || '')));
  return merged;
}

export function createSecretTapUnlock({
  requiredTaps = 5,
  windowMs = 2000,
  storageKey = 'fishcome_ai_unlocked',
  storage = null,
  nowFn = () => Date.now(),
} = {}) {
  let taps = 0;
  let lastTapAt = 0;
  const store = storage || (typeof globalThis.localStorage !== 'undefined' ? globalThis.localStorage : null);

  function isUnlocked() {
    try {
      return store?.getItem(storageKey) === '1';
    } catch {
      return false;
    }
  }

  function unlock() {
    taps = 0;
    lastTapAt = 0;
    try {
      store?.setItem(storageKey, '1');
    } catch {
      // Ignore storage quota/privacy mode errors
    }
  }

  function tap() {
    if (isUnlocked()) return true;
    const now = nowFn();
    if (lastTapAt && now - lastTapAt > windowMs) {
      taps = 0;
    }
    taps += 1;
    lastTapAt = now;
    if (taps >= requiredTaps) {
      unlock();
      return true;
    }
    return false;
  }

  return { isUnlocked, tap, unlock };
}

export class LocalAIBotController {
  constructor({
    profile = RUOZHIBA_PROFILE,
    wasmUrl = '/vendor/wllama/wllama.wasm',
    wllamaModuleUrl = '/vendor/wllama/index.min.js',
    idleUnloadMs = 5 * 60 * 1000,
    generateTimeoutMs = null,
    wllamaFactory = null,
    fetchFn = null,
    onStateChange = () => {},
  } = {}) {
    this.profile = profile;
    this.wasmUrl = wasmUrl;
    this.wllamaModuleUrl = wllamaModuleUrl;
    this.idleUnloadMs = idleUnloadMs;
    this.generateTimeoutMs = generateTimeoutMs ?? profile.generateOptions?.timeoutMs ?? DEFAULT_GENERATE_OPTIONS.timeoutMs;
    this._wllamaFactory = wllamaFactory;
    this._fetch = fetchFn || ((...args) => globalThis.fetch(...args));
    this._onStateChange = onStateChange;

    this.state = BOT_STATES.OFF;
    this.error = '';
    this.progress = 0;
    this.sourceLabel = '';
    this.useRag = Boolean(profile.bankUrl);
    this.threads = 1;
    this.lastLatencyMs = 0;

    this._wllama = null;
    this._retriever = null;
    this._retrieverUrl = '';
    this._activeAbort = null;
    this._activeTaskId = 0;
    this._lifecycleEpoch = 0;
    this._idleTimer = null;
  }

  snapshot() {
    return {
      state: this.state,
      error: this.error,
      progress: this.progress,
      sourceLabel: this.sourceLabel,
      useRag: this.useRag,
      threads: this.threads,
      lastLatencyMs: this.lastLatencyMs,
      loaded: Boolean(this._wllama),
      profileId: this.profile.id,
    };
  }

  _emit(patch = {}) {
    Object.assign(this, patch);
    this._onStateChange(this.snapshot());
  }

  setUseRag(enabled) {
    this._emit({ useRag: Boolean(enabled) });
  }

  _clearIdleTimer() {
    if (this._idleTimer) {
      clearTimeout(this._idleTimer);
      this._idleTimer = null;
    }
  }

  _resetIdleTimer() {
    this._clearIdleTimer();
    if (this.idleUnloadMs > 0 && this._wllama && this.state === BOT_STATES.READY) {
      this._idleTimer = setTimeout(() => {
        if (this.state === BOT_STATES.READY) this.unload('空闲自动释放内存');
      }, this.idleUnloadMs);
    }
  }

  async ensureBankLoaded(bankUrl = this.profile.bankUrl) {
    if (!bankUrl) return null;
    if (this._retriever && this._retrieverUrl === bankUrl) return this._retriever;
    const res = await this._fetch(bankUrl);
    if (!res.ok) throw new Error(`小抄库加载失败（HTTP ${res.status}）`);
    const items = await res.json();
    this._retriever = new MemeBankRetriever(items);
    this._retrieverUrl = bankUrl;
    return this._retriever;
  }

  async _createWllama() {
    if (this._wllamaFactory) return this._wllamaFactory();
    const mod = await import(this.wllamaModuleUrl);
    const Wllama = mod.Wllama || mod.default?.Wllama || mod.default;
    if (!Wllama) throw new Error('无法加载本地 WASM 推理引擎');
    const instance = new Wllama(
      { default: this.wasmUrl },
      { suppressNativeLog: true, allowOffline: true }
    );
    if (typeof instance.setCompat === 'function') {
      instance.setCompat(null);
    }
    return instance;
  }

  async _exitInstance(inst) {
    if (inst && typeof inst.exit === 'function') {
      try {
        await inst.exit();
      } catch {
        // Ignore cleanup errors
      }
    }
  }

  async load(modelUrl = `/local/assets/${this.profile.assetId}/${this.profile.assetId}.gguf`, { n_threads } = {}) {
    if (this.state === BOT_STATES.LOADING || this.state === BOT_STATES.THINKING) {
      return this.snapshot();
    }
    if (this._wllama && this.state === BOT_STATES.READY) {
      this._resetIdleTimer();
      return this.snapshot();
    }

    const epoch = ++this._lifecycleEpoch;
    const threads = n_threads || chooseThreadCount();
    this._emit({ state: BOT_STATES.LOADING, error: '', progress: 0, threads });

    let wllama = null;
    try {
      wllama = await this._createWllama();
      if (epoch !== this._lifecycleEpoch) {
        await this._exitInstance(wllama);
        return this.snapshot();
      }

      const loadParams = {
        ...DEFAULT_LOAD_OPTIONS,
        ...(this.profile.loadOptions || {}),
        n_threads: threads,
        progressCallback: ({ loaded, total }) => {
          if (epoch === this._lifecycleEpoch && total > 0) {
            this._emit({ progress: Math.min(1, loaded / total) });
          }
        },
      };
      await wllama.loadModelFromUrl(modelUrl, loadParams);

      if (epoch !== this._lifecycleEpoch) {
        await this._exitInstance(wllama);
        return this.snapshot();
      }

      this._wllama = wllama;
      if (this.useRag && this.profile.bankUrl) {
        try {
          await this.ensureBankLoaded(this.profile.bankUrl);
        } catch {
          // Non-fatal: fall back to 0-shot if bank fetch fails
        }
      }
      if (epoch !== this._lifecycleEpoch) {
        await this._safeExitWllama();
        return this.snapshot();
      }

      this._emit({ state: BOT_STATES.READY, progress: 1, error: '' });
      this._resetIdleTimer();
      return this.snapshot();
    } catch (err) {
      await this._exitInstance(wllama);
      if (this._wllama === wllama) this._wllama = null;
      if (epoch === this._lifecycleEpoch) {
        this._emit({
          state: BOT_STATES.ERROR,
          error: err?.message || '模型加载失败',
          progress: 0,
        });
      }
      throw err;
    }
  }

  async generate(userText, { onToken = null, profile = this.profile } = {}) {
    const cleanInput = String(userText || '').trim();
    if (!cleanInput) return '';
    if (!this._wllama || this.state !== BOT_STATES.READY) {
      throw new Error('模型尚未就绪');
    }

    const taskId = ++this._activeTaskId;
    const epoch = this._lifecycleEpoch;
    const abortController = new AbortController();
    this._activeAbort = abortController;
    this._clearIdleTimer();

    this._emit({ state: BOT_STATES.THINKING, error: '' });
    const startedAt = Date.now();
    let timedOut = false;
    const timeoutHandle = setTimeout(() => {
      timedOut = true;
      abortController.abort();
    }, this.generateTimeoutMs);

    try {
      let ragExamples = [];
      if (this.useRag && profile.bankUrl) {
        try {
          const retriever = await this.ensureBankLoaded(profile.bankUrl);
          if (retriever) ragExamples = retriever.search(cleanInput, { k: 3 });
        } catch {
          ragExamples = [];
        }
      }

      const buildPrompt = profile.buildPrompt || buildQwen3Prompt;
      const postProcess = profile.postProcess || stripThinkTags;
      const genOpts = { ...DEFAULT_GENERATE_OPTIONS, ...(profile.generateOptions || {}) };
      const prompt = buildPrompt(cleanInput, {
        systemPrompt: profile.systemPrompt || '',
        ragExamples,
      });

      let rawText = '';
      if (typeof this._wllama.createCompletion !== 'function') {
        throw new Error('当前推理引擎不支持文本补全');
      }

      // Always stream=true so wllama checks abortSignal between tokens (enables instant cancel & timeout).
      const res = await this._wllama.createCompletion({
        prompt,
        max_tokens: genOpts.max_tokens,
        temperature: genOpts.temperature,
        top_p: genOpts.top_p,
        top_k: genOpts.top_k,
        penalty_repeat: genOpts.penalty_repeat,
        stop: [...(profile.stopTokens || ['<|im_end|>', '<|endoftext|>'])],
        abortSignal: abortController.signal,
        stream: true,
        onData: chunk => {
          const piece = chunk?.choices?.[0]?.text || '';
          if (piece) {
            rawText += piece;
            if (onToken) {
              const cleaned = postProcess(rawText);
              if (cleaned) onToken(cleaned);
            }
          }
        },
      });
      if (!rawText && res?.choices?.[0]?.text) {
        rawText = res.choices[0].text;
      }

      const finalReply = postProcess(rawText);
      const elapsed = Date.now() - startedAt;
      if (taskId === this._activeTaskId && epoch === this._lifecycleEpoch) {
        this._activeAbort = null;
        this._emit({ state: BOT_STATES.READY, lastLatencyMs: elapsed, error: '' });
        this._resetIdleTimer();
      }
      return finalReply || profile.fallbackReply || '';
    } catch (err) {
      const isAbort =
        abortController.signal.aborted ||
        err?.name === 'AbortError' ||
        err?.name === 'WllamaAbortError';
      if (taskId === this._activeTaskId && epoch === this._lifecycleEpoch) {
        this._activeAbort = null;
        if (timedOut) {
          await this._safeExitWllama();
          this._emit({ state: BOT_STATES.ERROR, error: '生成超时，已自动释放模型避免卡顿' });
        } else if (isAbort) {
          if (this._wllama) {
            this._emit({ state: BOT_STATES.READY, error: '' });
            this._resetIdleTimer();
          } else {
            this._emit({ state: BOT_STATES.OFF, error: '' });
          }
          return '';
        } else {
          this._emit({ state: BOT_STATES.ERROR, error: err?.message || '生成失败' });
        }
      }
      if (isAbort && !timedOut) return '';
      throw err;
    } finally {
      clearTimeout(timeoutHandle);
    }
  }

  cancel() {
    if (this._activeAbort) {
      this._activeAbort.abort();
      this._activeAbort = null;
    }
  }

  async _safeExitWllama() {
    const inst = this._wllama;
    this._wllama = null;
    await this._exitInstance(inst);
  }

  async unload(reason = '') {
    this._lifecycleEpoch++;
    this.cancel();
    this._clearIdleTimer();
    await this._safeExitWllama();
    this._emit({
      state: BOT_STATES.OFF,
      progress: 0,
      error: '',
      sourceLabel: reason || '',
    });
  }
}
