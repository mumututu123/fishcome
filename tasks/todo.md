# 鱼来浏览器端双模型嘴替 V2 任务清单

对应计划：[plan.md](./plan.md) · 对应规格：[SPEC-browser-wasm-bot.md](../spec/SPEC-browser-wasm-bot.md)

## Task 1: Go 启动器支持 0.6B/4B 双模型与 4 GiB 文件上限

**Description:** 更新 `launcher/assets.go`，将单文件体积上限 `maxAssetBytes` 从 `1024 << 20` 提升至 `4096 << 20`（4 GiB）以容纳 2,381.59 MB 的 4B GGUF 模型，并在 `defaultAssetCatalog()` 中同时注册：
- `fishcome-rzb-0.6b-q4_k_m`（`fishcome-rzb-0.6b-q4_k_m.gguf`，`396704608` 字节，SHA-256 `db9acfd5d2f74f3b103e8a617ff9834b83fbea7e71f59936710d7c2453579fe1`）
- `fishcome-rzb-4b-q4_k_m`（`fishcome-rzb-4b-q4_k_m.gguf`，`2497280448` 字节，SHA-256 `478605c26a999b3b3cd00aa885e0ddcc953f9cc8f1e1c3c97b5560a0647ad200`）
外网默认地址留空，分别支持环境变量 `FISHCOME_AI_MODEL_URL` / `FISHCOME_AI_MODEL_4B_URL`。按 TDD 先在 `launcher/assets_test.go` 补充双模型注册、manifest 多项返回与按 `assetId` 独立同步/删除的测试，再修改实现。

**Acceptance criteria:**
- [x] `maxAssetBytes` 为 `4096 << 20`（4 GiB），不再拦截 2.38 GB 的 4B 模型
- [x] `defaultAssetCatalog()` 返回 0.6B 与 4B 两项及各自精确字节数与 SHA-256，`GET /assets/manifest` 同时列出两者各自的 `ready` 状态
- [x] 按 `assetId` 独立调用 `/local/assets/{status,scan,download,delete}` 互不影响，`/download.zip` 仍排除 `models/`

**Verification:**
- [x] Tests pass: `go test -v ./launcher/...`
- [x] Build succeeds: `go build ./launcher`

**Dependencies:** None

**Files likely touched:**
- `launcher/assets.go`
- `launcher/assets_test.go`

**Estimated scope:** Small (2 files)

---

## Task 2: 前端推理核心去 RAG、注册双模型、硬件推荐与 10 条上下文截断

**Description:** 彻底删除 `www/ai-rag.js` 与 `www/ai-bank.json`；重构 `www/ai-bot.js`：移除 `ai-rag.js` 引用、`bankUrl`、`useRag`、`setUseRag`、`ensureBankLoaded` 与 `mergeChatMessages`；在 `AI_PROFILES` 中注册 `ruozhiba-0.6b`（`n_ctx: 1024, n_batch: 64, timeoutMs: 25000`）与 `ruozhiba-4b`（`n_ctx: 768, n_batch: 32, timeoutMs: 45000`）；实现 `recommendProfileId(env)`、`formatChatContext(messages, opts)`（最多 10 条、单条 <= 80 字、总长 <= 540 字从最旧丢弃）以及控制器 `setProfile(profile)`（切换前自动卸载旧实例）。按 TDD 先更新 `tests/ai-bot.test.mjs` 再改实现。

**Acceptance criteria:**
- [x] `www/ai-rag.js` 与 `www/ai-bank.json` 已删除，`www/ai-bot.js` 零 RAG/小抄逻辑与 fetch 调用
- [x] `AI_PROFILES` 包含 `ruozhiba-0.6b` 与 `ruozhiba-4b`；`recommendProfileId` 在高配（`crossOriginIsolated && deviceMemory >= 8 && hardwareConcurrency >= 4`）返回 `ruozhiba-4b`，否则返回 `ruozhiba-0.6b`
- [x] `formatChatContext` 严格保留时间序、最多取最新 10 条、超长时从最旧消息起截断并保证总字符数 <= 预算
- [x] `LocalAIBotController.setProfile` 在已加载模型时自动 `unload()` 释放旧 Worker 再切换 profile

**Verification:**
- [x] Tests pass: `node --test tests/ai-bot.test.mjs`

**Dependencies:** None

**Files likely touched:**
- `www/ai-bot.js`
- `tests/ai-bot.test.mjs`
- `www/ai-rag.js` (delete)
- `www/ai-bank.json` (delete)

**Estimated scope:** Medium (4 files)

---

## Checkpoint 1: After Tasks 1-2
- [x] `go test ./launcher/...` 全绿
- [x] `node --test tests/ai-bot.test.mjs` 全绿
- [x] 确认 `www/ai-rag.js`、`www/ai-bank.json` 已删除且无残留导入

---

## Task 3: 面板移除小抄开关并增加 0.6B/4B 硬件推荐与手动切换

**Description:** 更新 `www/index.html`、`www/style.css` 与 `www/ai-panel.js`：移除 `#aiBotRagToggle` 及 `.aiBotRagLabel`；在 `#aiBotPanel` 顶部增加模型下拉选择器 `#aiBotModelSelect`，初始化时调用 `recommendProfileId()` 选中并标注“（推荐）”；用户切换模型时自动卸载当前已加载模型、切换控制器 `profile`、更新 `postLocalAsset` 使用的 `assetId` 并重新 `scanSources()` 刷新该模型的磁盘缓存与局域网同事源状态。保留 5 连击 `#chatTitle` 永久解锁与可选同步源地址交互。

**Acceptance criteria:**
- [x] 面板不再出现“小抄”复选框与任何 RAG 状态绑定
- [x] 模型下拉框列出 `0.6B` 与 `4B`，默认选中硬件推荐项并带有“推荐”提示；手动切换时若当前有已加载模型会先卸载再刷新新模型状态与同事源
- [x] 5 连击 `#chatTitle` 永久解锁与局域网优先同步源选择/手动输入地址流程保持可用

**Verification:**
- [x] Tests pass: `node --test tests/ai-bot.test.mjs tests/ui-contract.test.mjs`
- [x] Manual check: 检查 `index.html` / `ai-panel.js` / `style.css` 零残留 `aiBotRag` / `ai-rag` / `ai-bank`

**Dependencies:** Task 1, Task 2

**Files likely touched:**
- `www/index.html`
- `www/style.css`
- `www/ai-panel.js`

**Estimated scope:** Medium (3 files)

---

## Task 4: 接入用户真实身份聊天发送与最近 10 条上下文，清理 `localBotMessages`

**Description:** 在 `www/app.js` 中将聊天表单的发送逻辑抽取为统一的 `sendChatText(text)`（复用 `identity`、`updateFrozen`、`resumeAfterInactivity`、`network.makeEnvelope('chat', ...)`、`world.addChat`、`renderChat`、`save`、`network.broadcastEnvelope`），并确保正文裁切在 160 字以内；移除 `localBotMessages`、`renderedLocalBotCount`、`mergeChatMessages` 导入以及 `chatLine` 中 `[本地]` / `.aiLocal` 分支与 `www/style.css` 中 `.message.aiLocal` 样式。将 `mountLocalAIPanel` 的回调改为提供 `getRecentChats()`（返回按时间序排列的最近 10 条聊天，含解析后的昵称）与 `onSendReply(text)`（调用 `sendChatText`）。

**Acceptance criteria:**
- [x] `www/app.js` 与 `www/style.css` 零残留 `localBotMessages`、`mergeChatMessages`、`.aiLocal`、`[本地]`
- [x] 点击“接一句”时读取最新聊天室最近最多 10 条消息（按时间序）与可选输入框草稿构建上下文，生成后以当前用户真实 `identity` 经标准聊天链路写入 `world.data.chats` 并向联机同事广播
- [x] AI 发出的消息与人类发言在聊天室中完全一致地按时间排序、持久化与同步，且自动遵守 160 字符长度上限

**Verification:**
- [x] Tests pass: `npm test`
- [x] Manual check: 确认 `www/` 中零残留 `localBot` / `aiLocal` / `mergeChatMessages`

**Dependencies:** Task 2, Task 3

**Files likely touched:**
- `www/app.js`
- `www/ai-panel.js`
- `www/style.css`

**Estimated scope:** Medium (3 files)

---

## Task 5: 全量回归与真实浏览器端到端冒烟验收

**Description:** 运行全量 Go 测试与前端测试，并在真实浏览器中验证默认隐藏零请求、5 连击永久解锁、无小抄/无 `ai-bank.json` 请求、0.6B/4B 硬件推荐与切换（含切换时自动卸载）、以及以真实身份发送带最近 10 条截断上下文的回复。

**Acceptance criteria:**
- [ ] `go test ./launcher/...` 与 `npm test` 全部通过
- [ ] 浏览器冒烟确认：默认隐藏且零 `.wasm`/`.gguf`/`ai-bank.json` 请求；解锁后模型推荐与切换正常；生成回复以真实昵称进入聊天室并正常排序

**Verification:**
- [ ] Tests pass: `go test ./launcher/...`
- [ ] Tests pass: `npm test`
- [ ] Manual check: Playwright / 真实浏览器端到端冒烟

**Dependencies:** Task 1, Task 2, Task 3, Task 4

**Files likely touched:**
- 无（验证与回归阶段）

**Estimated scope:** XS (0 files)

---

## Checkpoint 2: Complete
- [ ] `go test ./launcher/...` 与 `npm test` 全绿
- [ ] 所有 V2 规格成功标准全部满足
- [ ] 未执行任何未授权的 git commit / push / publish / PR
