# Spec: 鱼来浏览器端 WebAssembly 弱智吧嘴替（双模型 0.6B/4B · 纯净对话上下文） — V2

## Objective
在鱼来（`www/` 浏览器端 P2P 水世界）聊天室中，提供一个**默认隐藏（连续点击 5 次聊天标题永久解锁）、默认关闭、零首屏开销、按需局域网优先同步**的纯浏览器端 WebAssembly 弱智吧嘴替，支持 **0.6B（轻量）与 4B（强梗）双模型按硬件推荐与手动切换**，并以**用户自身身份**将生成结果发进真实聊天室。

V2 相对 V1 的核心演进（严格贯彻 YAGNI，移除冗余复杂度）：
1. **彻底移除小抄（BM25 RAG）**：关闭并清理 `www/ai-rag.js`、`www/ai-bank.json`、面板“小抄”开关及所有检索逻辑，纯靠微调模型本身直接回复。
2. **双模型支持（0.6B + 4B）与硬件自适应推荐**：
   - 同时注册 `fishcome-rzb-0.6b-q4_k_m`（378.3 MB）与 `fishcome-rzb-4b-q4_k_m`（2,381.59 MB，精确 `2,497,280,448` 字节）；
   - 按客户端硬件能力（`navigator.deviceMemory`、`navigator.hardwareConcurrency`、`crossOriginIsolated`）自动推荐默认模型，同时允许用户在面板中手动切换。
3. **真实身份发言与最近 10 条聊天上下文**：
   - AI 生成的回复直接以**当前用户自身身份（`identity`）**走鱼来标准聊天链路（合入改良路线 B' 后统一经 `sendChatText` → `/ws` `feed.sendCommand('chat', { text, nick })` 提交给本机 Go 守护进程签名、持久化并经 TCP 39241 广播），与普通消息统一时间排序与持久化；彻底移除独立 `localBotMessages` 与 `[本地]` 假昵称机制；
   - 生成时读取聊天室按时间排序（`orderedChats`）的**最近 10 条消息**，格式化为 `昵称: 内容` 并严格从最旧消息起截断长度，确保不溢出 `n_ctx`。
4. **保留已有核心机制**：
   - 保留点击聊天标题 `#chatTitle` 连续 5 次（2 秒窗口）永久解锁入口；
   - 保留局域网同事优先探测与直连拉取，内网均无可用模型时自动回退到魔搭公开库匿名直链（`https://modelscope.cn/models/xfs1010/fishcome-rzb-gguf/resolve/master/...`，仍支持 `FISHCOME_AI_MODEL_URL` / `FISHCOME_AI_MODEL_4B_URL` 环境变量及手动填入任意合法 `http(s)://` 直链覆盖，靠 4 GiB 上限、重定向 <= 5 与写死的精确字节数 + SHA-256 强校验保证完整性）。

## Tech Stack
- **模型权重（双档位 `GGUF Q4_K_M`，均存放在 `www/` 之外的 `models/` 目录）**：
  - `fishcome-rzb-0.6b-q4_k_m`：`Qwen/Qwen3-0.6B` + `rzb_0.6b_v1` 合并量化，精确 `396,704,608` 字节（378.3 MB），SHA-256 `db9acfd5d2f74f3b103e8a617ff9834b83fbea7e71f59936710d7c2453579fe1`。
  - `fishcome-rzb-4b-q4_k_m`：`Qwen/Qwen3-4B` + 弱智吧微调合并量化，文件名 `fishcome-rzb-4b-q4_k_m.gguf`，精确 `2,497,280,448` 字节（2,381.59 MB），SHA-256 `478605c26a999b3b3cd00aa885e0ddcc953f9cc8f1e1c3c97b5560a0647ad200`。
  - 推理模板统一在 assistant 起始预填 `<think>\n\n</think>\n` 强制关闭思考链，并用 `stripThinkTags` 兜底清洗未闭合标签与控制符。
- **浏览器推理引擎**：`@wllama/wllama@4.0.0`（`www/vendor/wllama/` 本地静态分发，禁用外部 CDN 回退，确保离线/纯内网可用）。
- **双模型硬件推荐与内存安全边界（防 32-bit WASM OOM 与抢 CPU）**：
  - **硬件推荐函数 `recommendProfileId(env)`**：当 `crossOriginIsolated && SharedArrayBuffer 可用` 且 `navigator.deviceMemory >= 8` 且 `navigator.hardwareConcurrency >= 4` 时默认推荐 `ruozhiba-4b`，否则默认推荐 `ruozhiba-0.6b`（无法读取 `deviceMemory` 的浏览器保守推荐 `0.6B`）。用户可在面板下拉框随时手动覆盖。
  - **0.6B 推理参数**：`n_ctx: 1024`，`n_batch: 64`，`n_gpu_layers: 0`，`useCache: false`，`warmup: false`，`max_tokens: 48`，`timeoutMs: 25000`。
  - **4B 推理参数**：`n_ctx: 768`，`n_batch: 32`，`n_gpu_layers: 0`，`useCache: false`，`warmup: false`，`max_tokens: 48`，`timeoutMs: 45000`（将 KV Cache 与计算缓冲压在 ~200 MiB 以内，避免 ~2.5 GB 权重 + KV 突破 32-bit WASM 内存上限）。
  - **线程数**：默认 `1`；当 `crossOriginIsolated && SharedArrayBuffer` 可用且 `hardwareConcurrency >= 4` 时上限为 `2`，保证海景 500ms 模拟步进与渲染优先。
- **最近 10 条上下文构建与截断**：
  - 从 `orderedChats({ ...olderChats, ...world.data.chats })` 取最近最多 **10 条**消息（按时间升序）；
  - 每条格式化为 `${nick}: ${text}`（换行压为空格，单条正文上限 `80` 字符）；
  - 若有输入框草稿（`#chatInput` 非空），追加为当前发言线索；
  - 历史总字符预算上限 **`540` 字符**（超出时**从最旧消息起整条丢弃**，单条仍超限时截断该条），确保连同 system prompt 与 `max_tokens: 48` 始终远低于 `n_ctx: 768`。
  - 最终输出经 `stripThinkTags` 清洗后，按 `www/chat.js` 校验规则裁切至 `<= 160` 字符再走标准发送。
- **Go 启动器支持（`launcher/assets.go`、`launcher/server.go`）**：
  - `maxAssetBytes` 从 `1024 << 20`（1 GiB）提升至 `4096 << 20`（4 GiB），支持 2.38 GB 的 4B `.gguf` 校验与流式传输；
  - `defaultAssetCatalog()` 注册 `fishcome-rzb-0.6b-q4_k_m` 与 `fishcome-rzb-4b-q4_k_m` 两项，默认外网回退直链分别指向魔搭公开库 `xfs1010/fishcome-rzb-gguf`（见上方第 4 条与 `launcher/assets.go`），同时支持通过环境变量 `FISHCOME_AI_MODEL_URL` / `FISHCOME_AI_MODEL_4B_URL` 覆盖；
  - 保持现有 `/assets/manifest`、`/assets/<id>`、`/local/assets/{status,scan,download,cancel,delete}`、`/local/assets/<id>/<filename>`（HEAD+Range）与 COOP/COEP + `.wasm`/`.mjs` MIME。

## Commands
- **前端单元测试**：`npm test`（聚焦单测：`node --test tests/ai-bot.test.mjs`）
- **Go 启动器测试**：`go test ./launcher/...`
- **构建便携包**：`.\build.ps1`

## Project Structure
```text
鱼来运行目录/
  鱼来.exe
  www/                     → 前端静态文件（含 vendor/wllama/，绝不放 .gguf，不再含 ai-rag.js / ai-bank.json）
  models/                  → Go 启动器管理的按需下载模型目录（独立于 www/，热更新保留）

本版本改动/删除文件：
launcher/
  assets.go                → 提升 maxAssetBytes 至 4 GiB；defaultAssetCatalog 注册 0.6B 与 4B 双模型
  assets_test.go           → 补充双模型注册、manifest 多资源返回、按 assetId 独立探测/下载/删除单测
www/
  ai-bot.js                → 移除 RAG 与 mergeChatMessages；注册 0.6B/4B 双 profile；新增 recommendProfileId、formatChatContext、动态切换 profile
  ai-panel.js              → 移除小抄开关与本地假消息回调；新增模型选择器（含硬件推荐标记与切换自动卸载）；接入真实聊天发送回调与最近 10 条历史读取
  app.js                   → 抽取统一 sendChatText(text) 供表单与 AI 共用；移除 localBotMessages、renderedLocalBotCount 与 [本地] 渲染分支
  index.html               → 移除 #aiBotRagToggle；在 #aiBotPanel 增加 #aiBotModelSelect
  style.css                → 移除 .aiBotRagLabel、.message.aiLocal、.aiTag；补充模型选择行紧凑样式
  ai-rag.js                → 删除（YAGNI 清理）
  ai-bank.json             → 删除（YAGNI 清理）
tests/
  ai-bot.test.mjs          → 移除 RAG/mergeChatMessages 用例；补充双 profile、硬件推荐、10 条上下文时间序与从旧截断、模型切换卸载与 160 字发送限制测试
```

## Code Style
遵循鱼来原生 ES Module、零构建、极简函数风格：
```js
export function recommendProfileId(env = globalThis) {
  const mem = Number(env?.navigator?.deviceMemory || 0);
  const cores = Number(env?.navigator?.hardwareConcurrency || 0);
  if (canUseMultiThread(env) && mem >= 8 && cores >= 4) {
    return 'ruozhiba-4b';
  }
  return 'ruozhiba-0.6b';
}

export function formatChatContext(messages = [], { maxMessages = 10, maxLineChars = 80, maxTotalChars = 540 } = {}) {
  const recent = (Array.isArray(messages) ? messages : []).slice(-maxMessages);
  const lines = [];
  for (const item of recent) {
    const text = String(item?.text ?? item?.body?.text ?? '').replace(/\s+/g, ' ').trim().slice(0, maxLineChars);
    if (!text) continue;
    const nick = String(item?.nick ?? item?.body?.nick ?? '匿名').replace(/\s+/g, ' ').trim().slice(0, 16);
    lines.push(`${nick}: ${text}`);
  }
  // Drop oldest lines first until within character budget
  while (lines.length > 1 && lines.join('\n').length > maxTotalChars) {
    lines.shift();
  }
  const joined = lines.join('\n');
  return joined.length > maxTotalChars ? joined.slice(-maxTotalChars) : joined;
}
```

## Testing Strategy
- **Go 启动器单测（`go test ./launcher/...`）**：
  - `defaultAssetCatalog()` 同时包含 `fishcome-rzb-0.6b-q4_k_m` 与 `fishcome-rzb-4b-q4_k_m`；
  - `maxAssetBytes >= 4 GiB`；
  - `/assets/manifest` 返回所有已注册模型各自的 `ready` 状态；
  - 按 `assetId` 独立执行 `scan` / `download` / `delete` 互不干扰；`/download.zip` 仍不包含 `models/`。
- **前端单元测试（`node --test tests/ai-bot.test.mjs`）**：
  - `AI_PROFILES` 包含 `ruozhiba-0.6b`（`n_ctx: 1024`）与 `ruozhiba-4b`（`n_ctx: 768`），均不含 `bankUrl`/RAG 字段；
  - `recommendProfileId` 覆盖高配（>=8GB, >=4核, crossOriginIsolated）→ `4B`、低内存/低核/非隔离/缺失 `deviceMemory` → `0.6B`；
  - `formatChatContext` 覆盖：空列表、<=10 条保序、>10 条只取最新 10 条、单条超长裁切、总长超 540 字从最旧消息起丢弃、单条超预算兜底截断；
  - `LocalAIBotController` 覆盖：切换 profile 时自动卸载旧实例、无任何 `ai-bank.json` fetch 调用、闭合/未闭合 `<think>` 清洗、取消与超时保护；
  - `createSecretTapUnlock` 5 连击永久解锁保持通过。
- **全量回归与浏览器冒烟**：
  - `npm test` 与 `go test ./launcher/...` 全绿；
  - 真实浏览器验证：默认隐藏零请求 → 5 连击聊天标题解锁 → 模型下拉框显示推荐项且可切换 0.6B/4B → 不再有小抄开关与 `ai-bank.json` 请求 → 生成回复以当前用户真实昵称与身份发出，进入聊天记录并随时间序排列。

## Boundaries
- **Always**：
  - 严格执行 YAGNI：不保留死代码、不保留隐藏的 RAG 开关、不引入额外设置项；
  - 默认隐藏 + 默认关闭，未主动加载前零 `.wasm`/`.gguf` 请求、零推理 Worker；
  - 0.6B/4B 均严格限制 `n_ctx`（1024/768）、单并发、硬超时强杀与切后台/空闲自动卸载；
  - AI 发言走与人类输入完全一致的 `sendChatText`（原生 `/ws` `feed.sendCommand('chat', ...)`）链路，遵守 `<= 160` 字符校验、冷却/热更新冻结检查与世界状态完整性。
- **Ask first**：
  - 将 0.6B 或 4B `.gguf` 上传发布到公开 GitHub Release；
  - 任何 Git 提交、推送、打 tag 或创建 PR。
- **Never**：
  - 绝不将 `.gguf` 提交进 Git、放进 `www/` 或打入 `/download.zip`；
  - 绝不再把 `ai-rag.js` / `ai-bank.json` 引入活跃代码路径；
  - 绝不绕过 `validChatMessage` 或伪造他人 `actor` 发送消息；
  - 绝不因 AI 异常阻断正常聊天、海景渲染或 P2P 联机。

## Success Criteria
1. **RAG 彻底清理**：`www/ai-rag.js` 与 `www/ai-bank.json` 已删除，代码与 HTML/CSS 中零残留 `ai-rag`、`ai-bank`、`aiBotRagToggle` 引用，页面零 `ai-bank.json` 网络请求。
2. **双模型可用且硬件推荐准确**：Go 与前端均注册 0.6B 与 4B；面板按硬件能力自动选中并标注推荐模型，用户可手动切换；切换时自动卸载旧模型并刷新目标模型的磁盘与局域网源状态；4B 允许 >= 2.5 GB 文件体积校验与流式同步。
3. **真实身份 + 10 条截断上下文**：AI 回复直接以当前用户 `identity` 经标准聊天链路发送并广播，与所有消息统一按时间排序；无 `localBotMessages` 与 `[本地]` 标签；prompt 携带最近最多 10 条对话且严格从最旧起截断至安全字符预算内。
4. **测试与约束达标**：`go test ./launcher/...` 与 `npm test` 全绿；5 连击永久解锁与局域网优先可选同步源保持完好；无未授权的 commit/push/publish。

## Out of Scope (Deferred)
- 自动无人值守定时抢答（仍需用户主动点击“接一句”触发）。
- WebGPU（`Transformers.js` / `WebLLM`）引擎切换。
- 模型外网默认兜底直链已切换为魔搭公开库 `xfs1010/fishcome-rzb-gguf`（免登录匿名直链，0.6B 与 4B 的精确字节数与 SHA-256 均已锁定）。
