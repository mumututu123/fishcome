# Spec: 鱼来浏览器端 WebAssembly 弱智吧小模型（可选按需加载） — V1

## Objective
在鱼来（`www/` 浏览器端 P2P 水世界）聊天室中，提供一个**默认关闭、零首屏开销、按需下载加载**的纯浏览器端 WebAssembly 弱智吧 AI 聊天伙伴（基于 `Qwen3-0.6B` 纯弱智吧微调模型 `rzb_0.6b_v1`，量化为 `Q4_K_M` 单文件 `.gguf`，约 380–420 MB）。

核心目标：
- **零侵入与零默认开销**：未开启该功能时，零模型下载、零 WASM 请求、零推理 Worker、零内存新增；不修改 P2P 协议、不改动 `world-hash.js`、不将 `.gguf` 打入便携启动包（`/download.zip`）或热更新包（受 64 MiB 限制）。
- **低配纯 CPU 机器可用且不拖垮鱼来**：使用 `wllama`（`llama.cpp` WASM 内核）在后台推理线程运行，严格限制上下文（`n_ctx: 512`）与线程数（默认 1 线程，4 核以上上限 2 线程），确保 **世界模拟（500ms 步长）与海景渲染 > 模型推理**。
- **按需下载与可靠离线缓存**：由本地 Go 启动器负责流式下载、断点续传、SHA-256 校验并存入独立目录 `models/`（位于 `www/` 之外，热更新不误删），通过同源 `/local/ai/model.gguf`（支持 `HEAD` 与 `Range`）提供给浏览器加载；同时支持无公网内网手动放入/导入 `.gguf`。
- **先验证再铺开（PoC 前置门禁）**：正式接入 UI 前，先用实导出的 `fishcome-rzb-0.6b-q4_k_m.gguf` + `wllama` 在联机海景同时运行下做真实耗时与内存冒烟测试。

## Tech Stack
- **模型权重**：`Qwen/Qwen3-0.6B` + `D:\Code\fishcome\trainer\saves\rzb_0.6b_v1` 合并导出的 `GGUF Q4_K_M`（~400 MB）。推理模板末尾预填 `<think>\n\n</think>\n` 强制关闭思考链，避免浪费算力与半截截断泄漏。
- **浏览器推理引擎**：`@wllama/wllama`（锁定包含 `llama.cpp >= b5092` 支持 `qwen3` 的已验证版本，如 `4.0.0`），复用其内置 Worker 推理与 OPFS 异步读取能力，必须配置本地静态资源地址（禁止回退外部 CDN，保证离线可用）。
- **推理参数基线（防 32-bit WASM OOM 与抢 CPU）**：
  - `n_ctx: 512`（FP16 KV Cache 约 56 MiB，严禁使用 Qwen3 默认 32,768 上下文以免直接 3.58 GiB OOM）
  - `n_batch: 32–64`，单次生成上限 `nPredict: 48` token，最大并发任务 `1`
  - 线程数：默认 `1`；当 `crossOriginIsolated && SharedArrayBuffer` 可用且 `hardwareConcurrency >= 4` 时允许上限 `2`
- **Go 启动器支持（`launcher/server.go`）**：
  - 响应头补充 `Cross-Origin-Opener-Policy: same-origin` 与 `Cross-Origin-Embedder-Policy: require-corp`（鱼来零外部跨域子资源，全浏览器支持多线程隔离）；
  - `static()` 补齐 MIME：`".wasm": "application/wasm"` 与 `".mjs": "text/javascript; charset=utf-8"`（避免 `nosniff` 拦截）；
  - 新增本地模型接口（仅限 `app.local(r)` 本机调用）：`/local/ai/status`、`/local/ai/download`（流式写临时文件 + 取消 + SHA-256 校验）、`/local/ai/delete`、以及支持 `HEAD` + `Range` 且豁免 `Connection: close` 的 `/local/ai/model.gguf`。
- **可选轻量真梗检索（BM25）**：2,070 条纯弱智吧语料精简 JSON（~220 KB gzip），前端纯 JS 毫秒级检索（可开关，默认 0-shot 最快）。

## Commands
- **合并并导出 GGUF（训练机执行）**：
  ```powershell
  . D:\Code\fishcome\trainer\scripts\env.ps1
  D:\Code\fishcome\trainer\.venv\Scripts\llamafactory-cli.exe export D:\Code\fishcome\trainer\configs\export_rzb_0.6b.yaml
  # 用 llama.cpp convert_hf_to_gguf.py + llama-quantize 转为 Q4_K_M -> D:\Code\fishcome\trainer\exports\fishcome-rzb-0.6b-q4_k_m.gguf
  ```
- **前端单元测试**：`npm test`（`node --test tests/*.test.mjs`）
- **Go 启动器测试**：`go test ./launcher/...`
- **构建便携包**：`.\build.ps1`

## Project Structure
```text
鱼来运行目录/
  鱼来.exe
  www/                     → 现有前端静态文件（含 vendor/wllama/ 与 ai-bank.json，绝不放 .gguf）
  models/                  → Go 启动器管理的按需下载模型目录（独立于 www/，热更新保留）

仓库新增/改动文件：
www/
  vendor/wllama/           → 随前端分发的 @wllama/wllama 运行时（ESM + .wasm）
  ai-bank.json             → 2,055 条纯弱智吧小抄库（约 231 KB）
  ai-bot.js                → 推理生命周期控制器（状态机、加载/生成/取消/超时/空闲卸载、复用 wllama 内置 Worker）
  ai-rag.js                → 可选轻量纯 JS BM25 检索器（~60 行）
  index.html               → 聊天面板极简入口（默认关闭、下载进度/取消/删除与小抄开关）
  app.js                   → 挂载 ai-bot 控制器；维护独立 localBotMessages 并在 renderChat() 合并渲染（绝不污染 world.data.chats）
launcher/
  server.go                → 补齐 .wasm/.mjs MIME、COOP/COEP 响应头、HEAD+Range 支持与 /ai/*、/local/ai/* 路由
  ai_model.go              → 局域网优先探测共享节点 + GitHub Release 兜底流式下载、SHA-256 校验、删除与磁盘状态查询
tests/
  ai-bot.test.mjs          → 单元测试（状态机、防重入、未闭合 <think> 清洗、BM25、不污染 world.data.chats）
```

## Code Style
遵循鱼来现有原生 ES Module、零构建工具、轻量无框架风格（参考 `www/chat.js`、`www/app.js`）：
```js
export const BOT_STATES = Object.freeze({
  OFF: 'off',
  DOWNLOADING: 'downloading',
  LOADING: 'loading',
  READY: 'ready',
  THINKING: 'thinking',
  ERROR: 'error',
});

export function stripThinkTags(text) {
  return String(text || '')
    .replace(/<think>[\s\S]*?<\/think>/gi, '')
    .replace(/<think>[\s\S]*$/gi, '')
    .trim();
}
```

## Testing Strategy
- **前置 PoC 实测**：使用真实导出的 `fishcome-rzb-0.6b-q4_k_m.gguf`，在 `wllama`（`n_ctx=512`，1 线程）与正常运行的鱼来海景并行实测首字延迟、总耗时、内存峰值与模拟步进积压。
- **前端单元测试（`node --test tests/ai-bot.test.mjs`）**：状态机流转、单槽防重入与取消、闭合/未闭合 `<think>` 清洗、空回复兜底、`renderChat()` 重绘不丢失 `localBotMessages`、确认不写入 `world.data.chats`。
- **Go 启动器测试（`go test ./launcher/...`）**：验证 `.wasm`/`.mjs` MIME、COOP/COEP 头、`HEAD`/`Range` 分段读取、SHA-256 校验失败拒绝启用、以及 `/download.zip` 不包含 `models/`。
- **浏览器回归与端到端验收（Playwright）**：默认关闭零请求零 Worker；联机/邀请/热更新回归无破坏；加载→生成→停止→卸载重复 10 次无内存泄漏与崩溃。

## Boundaries
- **Always**：
  - 默认关闭；刷新页面也不自动加载；未启用时零下载、零 WASM 请求、零推理线程；
  - 严格锁定 `n_ctx: 512`、单并发、生成硬超时（取消失败时直接终止 Worker）、页面隐藏或空闲超时自动卸载释放内存；
  - 优先级：**世界模拟 / 联机 / 界面 > 模型推理**（模拟持续积压或热更新时主动取消推理并释放模型）；
  - 未经用户手动确认发送的生成内容仅本地展示，绝不写入 `world.data.chats`、不改 `world-hash`、不进海底沉积。
- **Ask first**：
  - `.wasm` 运行时文件（压缩后约 1.5–3 MB）放 `www/` 随便携包分发，还是随 `.gguf` 按需下载；
  - 模型公网托管源（GitHub Release / ModelScope / 内网 HTTP）；
  - 触发方式（手动点击/`@` 触发 vs 每句自动回复）。
- **Never**：
  - 绝不将 `.gguf` 提交进 Git、放进 `www/`、或打入 `/download.zip` 与热更新包；
  - 绝不让前端通过 POST 上传 400 MB 文件给 Go（`ReadTimeout: 15s`）；本地导入直接浏览器读 `File` 对象或放到 `models/` 目录；
  - 绝不因 AI 推理异常影响鱼来聊天室、海景渲染或 P2P 联机。

## Success Criteria
1. **默认零成本**：未启用时 `.wasm`/`.gguf` 请求数为 0，推理 Worker 数为 0，`/download.zip` 与热更新包不含 `.gguf`。
2. **弱机可用且不拖垮海景**：在纯 CPU 环境下 `Qwen3-0.6B Q4_K_M`（`n_ctx=512`）可正常加载并回复，推理期间世界 500ms 模拟步进无持续积压、不掉线；点击停止后 1 秒内响应。
3. **下载与离线可靠**：支持进度显示、取消、SHA-256 校验与一键删除；断网后已缓存模型仍可正常离线推理。
4. **质量与兼容门禁**：闭合与未闭合 `<think>` 均零泄漏；未安装模型的旧客户端联机 100% 兼容；`npm test` 与 `go test ./launcher/...` 全绿。

## Out of Scope (Deferred to V2)
- 自动以虚拟 P2P 成员身份向全房间广播回复（涉及跨端防抢答协议与世界规则版本升级）。
- 同事间 P2P 局域网互传 `.gguf`（V1 仅支持 HTTP 按需下载 + 本地目录/文件导入）。
- WebGPU（`Transformers.js` / `WebLLM`）双引擎自动切换。

## Approved Decisions（已拍板）
1. **`.wasm` 运行时分发**：直接放 `www/vendor/wllama/` 随应用分发，确保局域网/离线环境拿到 `.gguf` 即可开箱即用。
2. **模型下载优先级（局域网优先、无需手动发文件）**：
   - 本地 Go 启动器对外暴露 `GET /ai/manifest` 与 `GET/HEAD /ai/model.gguf`（支持 `Range` 分段读取）；
   - 点击下载时，本地 Go 启动器先探测当前联机分享节点（或已知局域网在线节点）是否已有通过 SHA-256 校验的模型文件，有则直接从局域网节点拉取；
   - 局域网无可用源时，自动回退到 **GitHub Release** 由 Go 后台流式下载并做 SHA-256 校验后原子落盘到 `models/`。
3. **轻量真梗小抄（BM25）**：V1 直接带上 `www/ai-bank.json`（2,055 条纯弱智吧，约 231 KB）与 `www/ai-rag.js`，并保留开关。
4. **触发与展示方式**：V1 先提供极简可控入口与本地预览展示，不改动 `world.data.chats`、`world-hash` 与联机协议；后续交互形态按实测体验再细化。
