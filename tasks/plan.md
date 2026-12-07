# Implementation Plan: 鱼来浏览器端双模型嘴替（V2：去小抄 + 0.6B/4B 双模型 + 真实身份 10 条上下文）

Source spec: [SPEC-browser-wasm-bot.md](../spec/SPEC-browser-wasm-bot.md)

## Overview
基于已落地的 V1 浏览器端 WASM 推理与局域网优先资源同步框架，按 V2 规格实施三项收敛与升级：彻底移除 BM25 小抄（`ai-rag.js` / `ai-bank.json` 及面板开关），扩展 Go 启动器与前端控制器支持 `0.6B` / `4B` 双模型（含硬件推荐与手动切换），并将 AI 回复接入用户真实身份的正常聊天发送与广播链路，同时以最近 10 条对话（按时间序、从最旧截断）作为上下文输入。

## Architecture Decisions
1. **双模型共用同一套 `assetManager` 机制**：`launcher/assets.go` 已支持多 `assetSpec` 注册与按 `assetId` 路由，仅需将 `maxAssetBytes` 从 `1024 << 20` 提至 `4096 << 20`（4 GiB）并在 `defaultAssetCatalog()` 中追加 `fishcome-rzb-4b-q4_k_m`（`fishcome-rzb-4b-q4_k_m.gguf`，`2497280448` 字节，SHA-256 `478605c26a999b3b3cd00aa885e0ddcc953f9cc8f1e1c3c97b5560a0647ad200`），避免引入第二套下载接口。
2. **内存与上下文双重护栏防 32-bit WASM OOM**：`0.6B` 使用 `n_ctx: 1024, n_batch: 64`，`4B` 使用 `n_ctx: 768, n_batch: 32, timeoutMs: 45000`；上下文层统一限制最多 10 条消息、单条 <= 80 字、总长 <= 540 字（从最旧消息起丢弃），保证两档模型永不溢出上下文。
3. **统一聊天发送入口**：在 `www/app.js` 中将 `#chatForm` 发送逻辑抽取为 `sendChatText(text)`，AI 面板的“接一句”完成后直接调用该函数（自动裁切至 <= 160 字），与人工发言共用 `identity`、`updateFrozen`、`resumeAfterInactivity`、`world.addChat`、`save` 与 `network.broadcastEnvelope`，彻底删除 `localBotMessages` 与 `[本地]` 旁路。
4. **严格 YAGNI 清理**：直接删除 `www/ai-rag.js`、`www/ai-bank.json`、`mergeChatMessages` 及相关 DOM/CSS，不留兼容壳或废弃开关。

## Dependency Graph
```text
Task 1: Go 双模型注册与 4 GiB 上限 (launcher/assets.go + assets_test.go)
   │
   └──► Task 3: 前端面板双模型切换 + 硬件推荐 + 去小抄 UI (ai-panel.js + index.html + style.css)
           ▲
Task 2: 前端推理核心去 RAG + 双 profile + 硬件推荐 + 10 条上下文截断 (ai-bot.js + ai-bot.test.mjs + 删 ai-rag/ai-bank)
           │
           └──► Task 4: 真实身份聊天接入 + 清理 localBotMessages (app.js + ai-panel.js)
                   │
                   └──► Task 5: 全量回归与真实浏览器端到端冒烟验收
```
- Task 1 与 Task 2 互不依赖，可并行或顺序推进。
- Task 3 与 Task 4 依赖 Task 1/2 确定的 `assetId` 与 `AI_PROFILES` / `formatChatContext` 契约。

## Task List

### Phase 1: 后端双模型注册与前端核心重构（TDD）
- [x] Task 1: Go 启动器支持 0.6B/4B 双模型与 4 GiB 文件上限
- [x] Task 2: 前端 `ai-bot.js` 移除 RAG、新增双模型配置、硬件推荐与 10 条上下文截断

### Checkpoint 1: 核心契约与单测门禁
- [x] `go test ./launcher/...` 全绿
- [x] `node --test tests/ai-bot.test.mjs` 全绿
- [x] 仓库中不再存在 `www/ai-rag.js` 与 `www/ai-bank.json`

### Phase 2: 面板双模型交互与真实身份聊天接入
- [x] Task 3: 面板 `ai-panel.js` + `index.html` + `style.css` 移除小抄开关并支持 0.6B/4B 推荐与切换
- [x] Task 4: `www/app.js` 接入真实身份聊天发送与最近 10 条上下文，并彻底移除 `localBotMessages`

### Checkpoint 2: 全量回归与浏览器端到端验收
- [ ] `npm test` 与 `go test ./launcher/...` 全绿
- [ ] 真实浏览器验证：默认隐藏零请求、5 连击永久解锁、无小抄/无 `ai-bank.json` 请求、双模型推荐与切换、真实身份发言与时间序一致

## Risks and Mitigations
| Risk | Impact | Mitigation |
|------|--------|------------|
| 4B Q4_K_M（~2.5 GB）在 32-bit WASM 中分配过大 KV Cache 导致 OOM | High | 4B 严格限定 `n_ctx: 768`、`n_batch: 32`、`useCache: false`；默认仅在 `deviceMemory >= 8 && hardwareConcurrency >= 4 && crossOriginIsolated` 时推荐 4B，其余推荐 0.6B |
| 4B 文件超过旧 `maxAssetBytes`（1 GiB）导致校验/下载被拒 | High | Task 1 优先将 `maxAssetBytes` 提升至 `4096 << 20`（4 GiB）并加 Go 单测守护 |
| AI 回复超 160 字或空串导致 `world.addChat` 校验失败 | Med | 发送前统一 `stripThinkTags` → `.trim().slice(0, 160)`，空串兜底 `profile.fallbackReply`，并复用 `sendChatText` 错误提示 |
| 切换模型时旧 WASM Worker 未释放造成内存翻倍 | High | 切换模型前强制 `await bot.unload()` 释放旧 Worker，再切换 `profile` 并刷新新模型的 `/local/assets/scan` |

## Open Questions
- 无阻塞项（0.6B 与 4B 校验信息均已锁定；外网默认下载链接留空，等用户决定是否发布）。
