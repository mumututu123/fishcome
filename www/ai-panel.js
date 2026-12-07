// Standalone UI controller for the optional, secret-unlocked local AI panel.
// Keeps www/app.js clean and decoupled from model asset sync and inference UI.

import {
  AI_PROFILES,
  BOT_STATES,
  LocalAIBotController,
  buildReplyContextInput,
  createSecretTapUnlock,
  recommendProfileId,
} from './ai-bot.js';

function formatBytesMB(bytes) {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 MB';
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function isActiveDownloadPhase(phase) {
  return phase === 'probing' || phase === 'downloading' || phase === 'verifying';
}

export function mountLocalAIPanel({
  getMeta,
  getPeerHints,
  getRecentChats,
  getDraftText,
  onSendReply,
  onToast = () => {},
  doc = document,
  env = globalThis,
} = {}) {
  const byId = id => doc.getElementById(id);
  const el = {
    chatTitle: byId('chatTitle'),
    toggle: byId('aiBotToggle'),
    panel: byId('aiBotPanel'),
    status: byId('aiBotStatus'),
    modelSelect: byId('aiBotModelSelect'),
    sourceWrap: byId('aiBotSourceWrap'),
    sourceSelect: byId('aiBotSourceSelect'),
    sourceInput: byId('aiBotSourceInput'),
    scanBtn: byId('aiBotScanBtn'),
    progressWrap: byId('aiBotProgressWrap'),
    progressBar: byId('aiBotProgressBar'),
    progressMeta: byId('aiBotProgressMeta'),
    downloadBtn: byId('aiBotDownloadBtn'),
    cancelDlBtn: byId('aiBotCancelDlBtn'),
    loadBtn: byId('aiBotLoadBtn'),
    replyBtn: byId('aiBotReplyBtn'),
    stopBtn: byId('aiBotStopBtn'),
    unloadBtn: byId('aiBotUnloadBtn'),
    deleteBtn: byId('aiBotDeleteBtn'),
  };
  if (!el.toggle || !el.panel || !el.chatTitle) return null;

  const recommendedId = recommendProfileId(env);
  let activeProfile = AI_PROFILES[recommendedId] || Object.values(AI_PROFILES)[0];
  let diskState = null;
  let pollTimer = null;
  let actionBusy = false;
  let panelEpoch = 0;
  let scanSeq = 0;
  let cancelledByUser = false;

  const unlockGate = createSecretTapUnlock({ requiredTaps: 5, windowMs: 2000 });
  const bot = new LocalAIBotController({
    profile: activeProfile,
    onStateChange: () => render(),
  });

  if (el.modelSelect) {
    el.modelSelect.replaceChildren();
    for (const p of Object.values(AI_PROFILES)) {
      const opt = doc.createElement('option');
      opt.value = p.id;
      opt.textContent = p.id === recommendedId ? `${p.label}（推荐）` : p.label;
      el.modelSelect.append(opt);
    }
    el.modelSelect.value = activeProfile.id;
  }

  if (unlockGate.isUnlocked()) {
    el.toggle.hidden = false;
  }

  async function postLocalAsset(path, extra = {}, assetId = activeProfile.assetId) {
    const meta = getMeta?.();
    if (!meta?.token) throw new Error('本地启动器未就绪');
    const res = await fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ token: meta.token, assetId, ...extra }),
    });
    let data = null;
    try {
      data = await res.json();
    } catch {
      data = null;
    }
    if (!res.ok || !data?.ok) {
      throw new Error(data?.error || `请求失败（HTTP ${res.status}）`);
    }
    return data;
  }

  function stopPoll() {
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
  }

  function schedulePoll() {
    stopPoll();
    if (el.panel.hidden || !isActiveDownloadPhase(diskState?.phase)) return;
    const epoch = panelEpoch;
    const assetId = activeProfile.assetId;
    pollTimer = setTimeout(async () => {
      pollTimer = null;
      await refreshStatus(epoch, assetId);
    }, 400);
  }

  function renderSourceOptions(peers, hasDefaultExt = false) {
    const list = Array.isArray(peers) ? peers : [];
    const prev = el.sourceSelect.value;
    el.sourceSelect.replaceChildren();

    const autoOpt = doc.createElement('option');
    autoOpt.value = '';
    const readyCount = list.filter(p => p.ready).length;
    autoOpt.textContent = readyCount > 0
      ? `自动（已发现 ${readyCount} 位内网同事有模型）`
      : (hasDefaultExt ? '自动（优先内网同事，无则走外网）' : '自动（优先内网同事，外网地址待定）');
    el.sourceSelect.append(autoOpt);

    for (const p of list) {
      const opt = doc.createElement('option');
      opt.value = p.url;
      opt.textContent = `内网同事 ${p.host}${p.ready ? ' · 已有模型' : ' · 暂无模型'}`;
      el.sourceSelect.append(opt);
    }

    const customOpt = doc.createElement('option');
    customOpt.value = '__custom__';
    customOpt.textContent = '手动输入同事邀请码或下载地址…';
    el.sourceSelect.append(customOpt);

    if ([...el.sourceSelect.options].some(o => o.value === prev)) {
      el.sourceSelect.value = prev;
    }
    el.sourceInput.hidden = el.sourceSelect.value !== '__custom__';
  }

  async function scanSources() {
    const seq = ++scanSeq;
    const epoch = panelEpoch;
    const reqAssetId = activeProfile.assetId;
    el.scanBtn.disabled = true;
    try {
      const data = await postLocalAsset('/local/assets/scan', { peers: getPeerHints?.() || [] }, reqAssetId);
      if (seq !== scanSeq || epoch !== panelEpoch || reqAssetId !== activeProfile.assetId) return;
      diskState = data.asset;
      renderSourceOptions(data.peers, Boolean(data.hasDefaultExt));
      render();
      schedulePoll();
    } catch (err) {
      if (seq !== scanSeq || epoch !== panelEpoch || reqAssetId !== activeProfile.assetId) return;
      el.status.textContent = `探测同步源失败：${err.message}`;
    } finally {
      if (seq === scanSeq) el.scanBtn.disabled = false;
    }
  }

  async function refreshStatus(epoch = panelEpoch, reqAssetId = activeProfile.assetId) {
    try {
      const data = await postLocalAsset('/local/assets/status', {}, reqAssetId);
      if (epoch !== panelEpoch || reqAssetId !== activeProfile.assetId) return;
      diskState = data.asset;
      render();
      schedulePoll();
    } catch (err) {
      if (epoch !== panelEpoch || reqAssetId !== activeProfile.assetId) return;
      stopPoll();
      el.status.textContent = `状态读取失败：${err.message}`;
    }
  }

  function render() {
    const snap = bot.snapshot();
    const disk = diskState;
    const downloading = isActiveDownloadPhase(disk?.phase);
    const readyOnDisk = Boolean(disk?.ready);

    let statusText = '默认关闭 · 不占内存';
    if (snap.state === BOT_STATES.THINKING) {
      statusText = `正在生成（${activeProfile.label} · ${snap.threads} 线程）…`;
    } else if (snap.state === BOT_STATES.READY) {
      statusText = `已就绪 · ${activeProfile.label} · ${snap.threads} 线程${snap.lastLatencyMs ? ` · 上次 ${(snap.lastLatencyMs / 1000).toFixed(1)}s` : ''}`;
    } else if (snap.state === BOT_STATES.LOADING) {
      statusText = `正在加载 ${activeProfile.label}… ${Math.round(snap.progress * 100)}%`;
    } else if (snap.state === BOT_STATES.ERROR) {
      statusText = `推理出错：${snap.error}`;
    } else if (downloading) {
      if (disk.phase === 'probing') statusText = disk.sourceLabel || '正在探测局域网同事资源…';
      else if (disk.phase === 'verifying') statusText = '正在校验 SHA-256…';
      else statusText = `正在从 ${disk.sourceLabel || '远端'} 下载…`;
    } else if (disk?.phase === 'error' && disk.error) {
      statusText = `下载失败：${disk.error}`;
    } else if (readyOnDisk) {
      statusText = `模型已缓存（${formatBytesMB(disk.bytes)}）· 未加载进内存`;
    } else if (disk) {
      statusText = `未下载模型（约 ${formatBytesMB(disk.bytes)}，优先内网同事）`;
    }

    el.status.textContent = statusText;
    if (el.modelSelect) {
      el.modelSelect.value = activeProfile.id;
      el.modelSelect.disabled = actionBusy || snap.state === BOT_STATES.THINKING || snap.state === BOT_STATES.LOADING;
    }

    const showProgress = Boolean(downloading || snap.state === BOT_STATES.LOADING);
    el.progressWrap.hidden = !showProgress;
    if (downloading) {
      const pct = disk.totalBytes > 0 ? Math.min(100, Math.round((disk.downloadedBytes / disk.totalBytes) * 100)) : 0;
      el.progressBar.value = pct;
      el.progressMeta.textContent = `${formatBytesMB(disk.downloadedBytes)} / ${formatBytesMB(disk.totalBytes)} (${pct}%)`;
    } else if (snap.state === BOT_STATES.LOADING) {
      const pct = Math.round(snap.progress * 100);
      el.progressBar.value = pct;
      el.progressMeta.textContent = `WASM 装载进度 ${pct}%`;
    }

    el.sourceWrap.hidden = readyOnDisk || downloading || snap.loaded;
    el.downloadBtn.hidden = readyOnDisk || downloading || snap.loaded;
    el.downloadBtn.disabled = actionBusy;
    el.cancelDlBtn.hidden = !downloading;
    el.cancelDlBtn.disabled = actionBusy;
    el.loadBtn.hidden = !readyOnDisk || snap.loaded || snap.state === BOT_STATES.LOADING;
    el.loadBtn.disabled = actionBusy;
    el.replyBtn.hidden = snap.state !== BOT_STATES.READY;
    el.stopBtn.hidden = snap.state !== BOT_STATES.THINKING;
    el.unloadBtn.hidden = !snap.loaded && snap.state !== BOT_STATES.LOADING;
    el.deleteBtn.hidden = !readyOnDisk || downloading || snap.loaded;
    el.deleteBtn.disabled = actionBusy;
  }

  function openPanel() {
    el.panel.hidden = false;
    el.toggle.hidden = false;
    el.toggle.setAttribute('aria-pressed', 'true');
    scanSources();
  }

  el.chatTitle.addEventListener('click', () => {
    const wasUnlocked = unlockGate.isUnlocked();
    if (unlockGate.tap() && !wasUnlocked) {
      openPanel();
      onToast(`已解锁${activeProfile.name}入口（本浏览器长期有效）`);
    }
  });

  el.toggle.addEventListener('click', () => {
    const open = el.panel.hidden;
    el.panel.hidden = !open;
    el.toggle.setAttribute('aria-pressed', String(open));
    if (open) scanSources();
    else stopPoll();
  });

  el.modelSelect?.addEventListener('change', async e => {
    if (actionBusy) return;
    const nextProfile = AI_PROFILES[e.target.value];
    if (!nextProfile || nextProfile.id === activeProfile.id) return;
    actionBusy = true;
    panelEpoch++;
    scanSeq++;
    stopPoll();
    activeProfile = nextProfile;
    diskState = null;
    render();
    try {
      await bot.setProfile(nextProfile);
      await scanSources();
    } catch (err) {
      onToast(err.message);
    } finally {
      actionBusy = false;
      render();
    }
  });

  el.sourceSelect.addEventListener('change', e => {
    el.sourceInput.hidden = e.target.value !== '__custom__';
  });
  el.scanBtn.addEventListener('click', () => scanSources());

  el.downloadBtn.addEventListener('click', async () => {
    if (actionBusy) return;
    const epoch = panelEpoch;
    const reqAssetId = activeProfile.assetId;
    actionBusy = true;
    render();
    try {
      const sel = el.sourceSelect.value;
      const sourceUrl = sel === '__custom__' ? el.sourceInput.value.trim() : sel;
      const data = await postLocalAsset(
        '/local/assets/download',
        { peers: getPeerHints?.() || [], sourceUrl },
        reqAssetId
      );
      if (epoch !== panelEpoch || reqAssetId !== activeProfile.assetId) return;
      diskState = data.asset;
      render();
      schedulePoll();
    } catch (err) {
      if (epoch === panelEpoch) onToast(err.message);
    } finally {
      actionBusy = false;
      render();
    }
  });

  el.cancelDlBtn.addEventListener('click', async () => {
    if (actionBusy) return;
    const epoch = panelEpoch;
    const reqAssetId = activeProfile.assetId;
    actionBusy = true;
    render();
    try {
      const data = await postLocalAsset('/local/assets/cancel', {}, reqAssetId);
      if (epoch !== panelEpoch || reqAssetId !== activeProfile.assetId) return;
      diskState = data.asset;
      stopPoll();
      render();
    } catch (err) {
      if (epoch === panelEpoch) onToast(err.message);
    } finally {
      actionBusy = false;
      render();
    }
  });

  el.loadBtn.addEventListener('click', async () => {
    if (actionBusy) return;
    actionBusy = true;
    render();
    try {
      await bot.load(
        diskState?.localUrl || `/local/assets/${activeProfile.assetId}/${activeProfile.assetId}.gguf`
      );
    } catch (err) {
      onToast('模型加载失败：' + err.message);
    } finally {
      actionBusy = false;
      render();
    }
  });

  el.replyBtn.addEventListener('click', async () => {
    const draftAtClick = String(getDraftText?.() || '').trim();
    cancelledByUser = false;
    try {
      const recent = (await getRecentChats?.()) || [];
      const promptInput = buildReplyContextInput(recent, draftAtClick, activeProfile.defaultSeedPrompt);
      const reply = await bot.generate(promptInput);
      if (!reply) {
        if (!cancelledByUser) onToast('嘴替一时没接上梗，可以再试一次');
        return;
      }
      await onSendReply?.(reply, { draftAtClick });
    } catch (err) {
      onToast(err.message);
    }
  });

  el.stopBtn.addEventListener('click', () => {
    cancelledByUser = true;
    bot.cancel();
  });
  el.unloadBtn.addEventListener('click', () => bot.unload());

  el.deleteBtn.addEventListener('click', async () => {
    if (actionBusy) return;
    const epoch = panelEpoch;
    const reqAssetId = activeProfile.assetId;
    actionBusy = true;
    render();
    try {
      await bot.clearBrowserCache();
      await bot.unload();
      const data = await postLocalAsset('/local/assets/delete', {}, reqAssetId);
      if (epoch !== panelEpoch || reqAssetId !== activeProfile.assetId) return;
      diskState = data.asset;
      render();
    } catch (err) {
      if (epoch === panelEpoch) onToast(err.message);
    } finally {
      actionBusy = false;
      render();
    }
  });

  doc.addEventListener('visibilitychange', () => {
    if (doc.hidden && bot.snapshot().loaded) bot.unload();
  });
  globalThis.addEventListener?.('pagehide', () => {
    if (bot.snapshot().loaded) bot.unload();
  });
}
