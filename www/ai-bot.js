// Generic browser-side WebAssembly (wllama) inference controller + profile registry.
// Default OFF: zero network/WASM/Worker cost until explicitly loaded.

export const BOT_STATES = Object.freeze({
  OFF: 'off',
  LOADING: 'loading',
  READY: 'ready',
  THINKING: 'thinking',
  ERROR: 'error',
});

export const DEFAULT_LOAD_OPTIONS = Object.freeze({
  n_ctx: 1024,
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

export const MAX_CHAT_REPLY_CHARS = 160;

const CONTROL_TOKEN_RE = /<\|(?:im_start|im_end|endoftext)\|>/gi;

function sanitizeControlTokens(text) {
  return String(text || '').replace(CONTROL_TOKEN_RE, '');
}

export function clipCodePoints(text, max) {
  if (max <= 0) return '';
  const chars = [...String(text || '')];
  return chars.length > max ? chars.slice(0, max).join('') : chars.join('');
}

function clipCodePointsEnd(text, max) {
  if (max <= 0) return '';
  const chars = [...String(text || '')];
  return chars.length > max ? chars.slice(-max).join('') : chars.join('');
}

export function stripThinkTags(text) {
  return String(text || '')
    .replace(/<think>[\s\S]*?<\/think>/gi, '')
    .replace(/<think>[\s\S]*$/gi, '')
    .replace(/<\|im_end\|>[\s\S]*$/gi, '')
    .replace(/<\|endoftext\|>[\s\S]*$/gi, '')
    .trim();
}

export function buildQwen3Prompt(userText, { systemPrompt = '', maxInputChars = 720 } = {}) {
  const cleanSys = sanitizeControlTokens(systemPrompt);
  const cleanUser = clipCodePoints(sanitizeControlTokens(userText).trim(), maxInputChars);
  return (
    `<|im_start|>system\n${cleanSys}<|im_end|>\n` +
    `<|im_start|>user\n${cleanUser}<|im_end|>\n` +
    `<|im_start|>assistant\n<think>\n\n</think>\n`
  );
}

const SHARED_SYSTEM_PROMPT =
  '你是弱智吧老哥，擅长一本正经地说出荒诞反逻辑的冷幽默回复。结合最近聊天接一句，回答极短（1-2句），直接抛梗，绝不说AI客套话。';

export const RUOZHIBA_PROFILE = Object.freeze({
  id: 'ruozhiba-0.6b',
  name: '弱智吧嘴替',
  label: '0.6B 轻量',
  assetId: 'fishcome-rzb-0.6b-q4_k_m',
  systemPrompt: SHARED_SYSTEM_PROMPT,
  stopTokens: Object.freeze(['<|im_end|>', '<|endoftext|>']),
  buildPrompt: buildQwen3Prompt,
  postProcess: stripThinkTags,
  loadOptions: DEFAULT_LOAD_OPTIONS,
  generateOptions: DEFAULT_GENERATE_OPTIONS,
  defaultSeedPrompt: '今天上班摸鱼被抓了怎么办',
});

export const RUOZHIBA_4B_PROFILE = Object.freeze({
  id: 'ruozhiba-4b',
  name: '弱智吧嘴替',
  label: '4B 强梗',
  assetId: 'fishcome-rzb-4b-q4_k_m',
  systemPrompt: SHARED_SYSTEM_PROMPT,
  stopTokens: Object.freeze(['<|im_end|>', '<|endoftext|>']),
  buildPrompt: buildQwen3Prompt,
  postProcess: stripThinkTags,
  loadOptions: Object.freeze({
    n_ctx: 768,
    n_batch: 32,
    n_gpu_layers: 0,
    useCache: false,
    warmup: false,
  }),
  generateOptions: Object.freeze({
    ...DEFAULT_GENERATE_OPTIONS,
    timeoutMs: 45000,
  }),
  defaultSeedPrompt: '今天上班摸鱼被抓了怎么办',
});

export const AI_PROFILES = Object.freeze({
  [RUOZHIBA_PROFILE.id]: RUOZHIBA_PROFILE,
  [RUOZHIBA_4B_PROFILE.id]: RUOZHIBA_4B_PROFILE,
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

export function recommendProfileId(env = globalThis) {
  const mem = Number(env?.navigator?.deviceMemory || 0);
  const cores = Number(env?.navigator?.hardwareConcurrency || 0);
  if (canUseMultiThread(env) && mem >= 8 && cores >= 4) {
    return RUOZHIBA_4B_PROFILE.id;
  }
  return RUOZHIBA_PROFILE.id;
}

export function formatChatContext(
  messages = [],
  { maxCount = 10, maxLineChars = 80, maxTotalChars = 540 } = {}
) {
  if (maxCount <= 0 || maxTotalChars <= 0) return '';
  const recent = (Array.isArray(messages) ? messages : []).slice(-maxCount);
  const lines = [];
  for (const item of recent) {
    const text = clipCodePoints(
      sanitizeControlTokens(item?.text ?? item?.body?.text ?? '').replace(/\s+/g, ' ').trim(),
      maxLineChars
    );
    if (!text) continue;
    const nick = clipCodePoints(
      sanitizeControlTokens(item?.nick ?? item?.body?.nick ?? '匿名').replace(/\s+/g, ' ').trim(),
      16
    ) || '匿名';
    lines.push(`${nick}: ${text}`);
  }
  while (lines.length > 1 && [...lines.join('\n')].length > maxTotalChars) {
    lines.shift();
  }
  const joined = lines.join('\n');
  return [...joined].length > maxTotalChars ? clipCodePointsEnd(joined, maxTotalChars) : joined;
}

export function buildReplyContextInput(
  recentChats = [],
  draftText = '',
  fallbackSeed = RUOZHIBA_PROFILE.defaultSeedPrompt,
  opts = {}
) {
  const maxCount = opts.maxCount ?? 10;
  const maxLineChars = opts.maxLineChars ?? 80;
  const maxTotalChars = opts.maxTotalChars ?? 540;
  const cleanDraft = clipCodePoints(
    sanitizeControlTokens(draftText).replace(/\s+/g, ' ').trim(),
    maxLineChars
  );
  const list = maxCount > 0 && Array.isArray(recentChats) ? recentChats.slice(-maxCount) : [];

  if (!list.length) {
    return cleanDraft || sanitizeControlTokens(fallbackSeed).trim();
  }

  const history = formatChatContext(list, { maxCount, maxLineChars, maxTotalChars });
  if (!cleanDraft) {
    return history || sanitizeControlTokens(fallbackSeed).trim();
  }
  if (!history) return cleanDraft;
  const draftBudget = Math.max(80, maxTotalChars - [...cleanDraft].length - 4);
  const trimmedHistory = formatChatContext(list, {
    maxCount,
    maxLineChars,
    maxTotalChars: draftBudget,
  });
  return trimmedHistory ? `${trimmedHistory}\n${cleanDraft}` : cleanDraft;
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

function resolveProfile(profileOrId) {
  if (typeof profileOrId === 'string') {
    const found = AI_PROFILES[profileOrId];
    if (!found) throw new Error(`未知的模型配置：${profileOrId}`);
    return found;
  }
  return profileOrId || RUOZHIBA_PROFILE;
}

export class LocalAIBotController {
  constructor({
    profile = RUOZHIBA_PROFILE,
    wasmUrl = '/vendor/wllama/wllama.wasm',
    wllamaModuleUrl = '/vendor/wllama/index.min.js',
    idleUnloadMs = 5 * 60 * 1000,
    generateTimeoutMs = null,
    wllamaFactory = null,
    onStateChange = () => {},
  } = {}) {
    this.profile = resolveProfile(profile);
    this.wasmUrl = wasmUrl;
    this.wllamaModuleUrl = wllamaModuleUrl;
    this.idleUnloadMs = idleUnloadMs;
    this._customTimeoutMs = generateTimeoutMs;
    this.generateTimeoutMs =
      generateTimeoutMs ?? this.profile.generateOptions?.timeoutMs ?? DEFAULT_GENERATE_OPTIONS.timeoutMs;
    this._wllamaFactory = wllamaFactory;
    this._onStateChange = onStateChange;

    this.state = BOT_STATES.OFF;
    this.error = '';
    this.progress = 0;
    this.threads = 1;
    this.lastLatencyMs = 0;

    this._wllama = null;
    this._loadingWllama = null;
    this._exited = new WeakSet();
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
      threads: this.threads,
      lastLatencyMs: this.lastLatencyMs,
      loaded: Boolean(this._wllama),
      profileId: this.profile.id,
      assetId: this.profile.assetId,
    };
  }

  _emit(patch = {}) {
    Object.assign(this, patch);
    this._onStateChange(this.snapshot());
  }

  async setProfile(profileOrId) {
    const next = resolveProfile(profileOrId);
    if (next.id === this.profile.id) return this.snapshot();
    if (this._wllama || this._loadingWllama || this.state !== BOT_STATES.OFF) {
      await this.unload();
    }
    this.profile = next;
    this.generateTimeoutMs =
      this._customTimeoutMs ?? next.generateOptions?.timeoutMs ?? DEFAULT_GENERATE_OPTIONS.timeoutMs;
    this._emit({ error: '', progress: 0, lastLatencyMs: 0 });
    return this.snapshot();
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
        if (this.state === BOT_STATES.READY) this.unload();
      }, this.idleUnloadMs);
    }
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
    if (!inst || this._exited.has(inst)) return;
    this._exited.add(inst);
    if (typeof inst.exit === 'function') {
      try {
        await inst.exit();
      } catch {
        // Ignore cleanup errors
      }
    }
  }

  async clearBrowserCache() {
    const inst = this._wllama || this._loadingWllama;
    const cm = inst?.cacheManager;
    if (cm && typeof cm.clear === 'function') {
      try {
        await cm.clear();
      } catch {
        // Ignore OPFS/cache clear failures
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
      this._exited.delete(wllama);
      this._loadingWllama = wllama;
      if (epoch !== this._lifecycleEpoch) {
        if (this._loadingWllama === wllama) this._loadingWllama = null;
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
        if (this._loadingWllama === wllama) this._loadingWllama = null;
        await this._exitInstance(wllama);
        return this.snapshot();
      }

      this._loadingWllama = null;
      this._wllama = wllama;
      this._emit({ state: BOT_STATES.READY, progress: 1, error: '' });
      this._resetIdleTimer();
      return this.snapshot();
    } catch (err) {
      if (this._loadingWllama === wllama) this._loadingWllama = null;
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

  async _fitPromptToContext(userText, profile, genOpts) {
    const buildPrompt = profile.buildPrompt || buildQwen3Prompt;
    const systemPrompt = profile.systemPrompt || '';
    const nCtx = Number(profile.loadOptions?.n_ctx || DEFAULT_LOAD_OPTIONS.n_ctx);
    const maxPromptTokens = Math.max(128, nCtx - Number(genOpts.max_tokens || 48) - 16);

    let candidate = userText;
    let prompt = buildPrompt(candidate, { systemPrompt });
    if (typeof this._wllama?.tokenize !== 'function') {
      return prompt;
    }

    try {
      let tokens = await this._wllama.tokenize(prompt, true);
      let guard = 0;
      while (Array.isArray(tokens) && tokens.length > maxPromptTokens && guard < 12) {
        guard++;
        const lines = candidate.split('\n');
        if (lines.length > 2) {
          // Drop oldest chat line while preserving header/footer
          lines.splice(1, 1);
          candidate = lines.join('\n');
        } else {
          const nextLen = Math.max(32, Math.floor([...candidate].length * 0.7));
          candidate = clipCodePointsEnd(candidate, nextLen);
        }
        prompt = buildPrompt(candidate, { systemPrompt });
        tokens = await this._wllama.tokenize(prompt, true);
      }
    } catch {
      // Fall back to char-bounded prompt if tokenize is unavailable or fails
    }
    return prompt;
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
      const postProcess = profile.postProcess || stripThinkTags;
      const genOpts = { ...DEFAULT_GENERATE_OPTIONS, ...(profile.generateOptions || {}) };
      const prompt = await this._fitPromptToContext(cleanInput, profile, genOpts);
      if (abortController.signal.aborted || taskId !== this._activeTaskId || epoch !== this._lifecycleEpoch) {
        return '';
      }

      let rawText = '';
      if (typeof this._wllama?.createCompletion !== 'function') {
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

      // Discard late completions if cancelled, timed out, or unloaded before resolving.
      if (abortController.signal.aborted || taskId !== this._activeTaskId || epoch !== this._lifecycleEpoch) {
        if (timedOut && epoch === this._lifecycleEpoch) {
          await this._safeExitWllama();
          this._emit({ state: BOT_STATES.ERROR, error: '生成超时，已自动释放模型避免卡顿' });
          throw new Error('生成超时，已自动释放模型避免卡顿');
        }
        if (taskId === this._activeTaskId && epoch === this._lifecycleEpoch) {
          this._activeAbort = null;
          if (this._wllama) {
            this._emit({ state: BOT_STATES.READY, error: '' });
            this._resetIdleTimer();
          } else {
            this._emit({ state: BOT_STATES.OFF, error: '' });
          }
        }
        return '';
      }

      const finalReply = clipCodePoints(postProcess(rawText), MAX_CHAT_REPLY_CHARS).trim();
      const elapsed = Date.now() - startedAt;
      this._activeAbort = null;
      this._emit({ state: BOT_STATES.READY, lastLatencyMs: elapsed, error: '' });
      this._resetIdleTimer();
      return finalReply;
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
    const active = this._wllama;
    const loading = this._loadingWllama;
    this._wllama = null;
    this._loadingWllama = null;
    await this._exitInstance(active);
    if (loading && loading !== active) {
      await this._exitInstance(loading);
    }
  }

  async unload() {
    this._lifecycleEpoch++;
    this.cancel();
    this._clearIdleTimer();
    await this._safeExitWllama();
    this._emit({
      state: BOT_STATES.OFF,
      progress: 0,
      error: '',
    });
  }
}
