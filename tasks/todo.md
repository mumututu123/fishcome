# 浏览器端 0.6B 弱智吧嘴替落地清单

- [x] 更新规格书 `spec/SPEC-browser-wasm-bot.md` 并记录全部拍板结论
- [x] 合并 `rzb_0.6b_v1` 权重并导出 `fishcome-rzb-0.6b-q4_k_m.gguf`（378.33 MB，SHA-256 `db9acfd5...`）与小抄库 `www/ai-bank.json`（2,055 条，230.8 KB）
- [x] 集成 `@wllama/wllama@4.0.0` 到 `www/vendor/wllama/`（`index.min.js` + `wllama.wasm`）
- [x] 改造 Go 启动器（`launcher/server.go`、`launcher/main.go`、`launcher/ai_model.go`、`launcher/ai_model_test.go`）：`.wasm`/`.mjs` MIME、COOP/COEP 响应头、局域网优先共享 `/ai/manifest` + `/ai/model.gguf`（HEAD/Range）、GitHub Release 兜底流式下载与 SHA-256 校验
- [x] 实现前端推理控制器 `www/ai-bot.js`、纯 JS BM25 检索 `www/ai-rag.js`、极简开关与本地消息合并（`www/index.html`、`www/style.css`、`www/app.js`）及单元测试 `tests/ai-bot.test.mjs`
- [x] 真浏览器 Playwright E2E 实测与全量回归（`go test ./launcher/...` 11/11、`npm test` 519/519、Chromium 真机 0.6B 加载 2.86s、回复 1.89s–2.40s、控制台 0 报错）
- [ ] （待你拍板后执行）将 `fishcome-rzb-0.6b-q4_k_m.gguf` 上传发布到 GitHub Release `ai-models-v1`
