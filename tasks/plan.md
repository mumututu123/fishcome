# Implementation Plan: 鱼来浏览器端 WebAssembly 弱智吧小模型（V1）

对应规格：[SPEC-browser-wasm-bot.md](../spec/SPEC-browser-wasm-bot.md)

## Milestone 1（前置 PoC 门禁）：模型导出与浏览器真机跑通
1. **合并与量化**：合并 `Qwen/Qwen3-0.6B` + `rzb_0.6b_v1` LoRA → 转换为 `fishcome-rzb-0.6b-q4_k_m.gguf`（~400 MB，存 D 盘 `trainer/exports/`），计算 SHA-256 与文件大小。
2. **导出轻量小抄库**：将 `trainer/data/train.jsonl`（2,070 条纯弱智吧）精简为 `www/ai-bank.json`（仅 `[[q, a], ...]`，去掉 system prompt 冗余）。
3. **引入 `wllama` 运行时**：锁定支持 `qwen3`（`llama.cpp >= b5092`）的 `@wllama/wllama` 版本，vendoring ESM 与 `.wasm` 到 `www/vendor/wllama/`。
4. **PoC 实测验证**：在 `launcher/server.go` 补齐 `.wasm`/`.mjs` MIME 与 `COOP/COEP` 响应头，在 Playwright 真实 Chromium 中用 `wllama`（`n_ctx=512`，1 线程）加载真实 `fishcome-rzb-0.6b-q4_k_m.gguf`，测首字延迟、生成耗时、内存与无 `<think>` 泄漏。

## Milestone 2：Go 启动器局域网优先 + GitHub 兜底模型服务
1. **`launcher/ai_model.go`**：
   - 模型清单常量（文件名、版本号、字节大小、SHA-256、GitHub Release 默认 URL）。
   - 独立存储目录 `filepath.Join(app.root, "models")`（严禁在 `www/` 内，热更新保留）。
   - 局域网共享读接口：`GET /ai/manifest`、`GET/HEAD /ai/model.gguf`（`http.ServeContent` 原生支持 `Range` 与 `HEAD`，豁免 `Connection: close`）。
   - 本机管理接口（仅 `app.local(r)` 鉴权）：`/local/ai/status`、`/local/ai/download`（优先遍历在线同事 hints 探测 `/ai/manifest` 命中即局域网拉取，否则回退 GitHub Release；写 `.tmp` 支持取消与进度上报，校验 SHA-256 后原子 rename）、`/local/ai/cancel`、`/local/ai/delete`。
2. **Go 单测 (`launcher/ai_model_test.go`)**：覆盖 MIME、COOP/COEP、HEAD+Range、局域网同事命中优先、同事无文件自动回退公网源、SHA-256 损坏拒绝启用、以及 `/download.zip` 不包含 `models/`。

## Milestone 3：前端控制器、BM25 小抄与最小聊天接入
1. **`www/ai-rag.js`**：纯 JS 字符 1/2-gram BM25 检索器（零外部依赖，防原话照抄）。
2. **`www/ai-bot.js`**：显式状态机（`off/downloading/loading/ready/thinking/error`），封装 `wllama` 加载（`n_ctx: 512`, `n_threads` 限 1–2, 预填 `<think>\n\n</think>\n` + 兜底清洗）、单槽防重入、停止/硬超时强杀、页面隐藏与空闲自动卸载。
3. **`www/index.html` + `www/app.js`**：聊天栏极简开关 + 下载进度/取消/清缓存面板；独立 `localBotMessages` 在 `renderChat()` 合并渲染（绝不碰 `world.data.chats`）。
4. **单测 + Playwright 端到端验收**：`tests/ai-bot.test.mjs`、`npm test`、`go test ./launcher/...`、真实浏览器默认零请求 + 加载生成 + 刷新复用 + 联机回归全绿。
