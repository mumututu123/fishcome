# Task List: 鱼来「改良路线 B'」五阶段可执行清单（终审定稿）

> 对应规格：[../spec/SPEC-route-b-prime.md](../spec/SPEC-route-b-prime.md) · 对应计划：[plan.md](plan.md)
> 注：Windows 本地默认 `CGO_ENABLED=0` 跑 `go test ./...`；竞态检测 `CGO_ENABLED=1 go test -race ./...` 在 Linux CI 强制执行。

---

## Phase M0: 冻结基线、升级铺路与止血（`update-runway`）

### Task 1: 冻结四段性能基线与并发拉包测量脚本（改动前先锁参照）
**Description:** 落地统一基线测量脚本 `tests/baseline-route-b.mjs` 与 Go 并发拉包基准。Node/Chromium 使用同一份备份（`--checkpoint=`）或确定性合成样本（默认 5,006 鱼，快速模式默认 2,000 鱼），记录参考提交 SHA 与 `gitDirty`。M0 实测模拟核、负载构造与编码压缩（`encodeGzipOnly`，不含网络传输及存盘）、CPU 绘制及动画帧回调间隔（`rafFrameIntervalMs`，非合成器呈现确认）；实际传输、存盘和合成器呈现需独立测量。

**Acceptance criteria:**
- [x] 单条命令产出含提交 SHA、工作区状态、同一初始样本计数和各项实际测量耗时的 JSON 报告（分布指标含 p50/p95/p99/max），支持 `--checkpoint` 外部备份与默认合成 5,006 鱼样本。
- [x] 覆盖跨整点、多字形（含彩色 Emoji）、CPU 软绘与 50 并发 `/download.zip` 峰值内存测量。
- [x] 基线脚本严格只读，不污染仓库文件。

**Verification:**
- [x] Tests pass: `node tests/baseline-route-b.mjs --quick`
- [x] Tests pass: `go test -v ./launcher/... -run TestDownloadConcurrency`
- [x] 同一测量脚本、同机快速模式（2,000 鱼、18,000 初始字格）：[M0 前原始 JSON](baseline-m0-pre.json)（独立干净检出 `ccabcc652cb6912eab9159c4a495ef8365dee402`，`gitDirty: false`）、[M0 后原始 JSON](baseline-m0-post.json)（当前未提交工作区，`gitDirty: true`）。用 `--repo-root=<干净检出目录>` 指定旧版源码，测量脚本与合成样本生成器保持不变。

**Dependencies:** None

**Files likely touched:**
- `tests/baseline-route-b.mjs`
- `launcher/server_test.go`

**Estimated scope:** Small (2 files)

---

### Task 2: 放宽热更新白名单、默认锁定官方仓库与内置 `www/release.sig` 轻量验签
**Description:** 收敛 `launcher/update_package.go:105` 的必需文件校验（移除对 `www/network.js` 和 `www/storage.js` 的硬依赖）；在 `launcher/update_source.go` 与 `www/update.js` 默认锁定 GitHub 仓库为 `mumututu123/fishcome`（支持 `-ldflags` 覆盖且环回 `127.0.0.1` 豁免，同步对齐硬编码测试仓库名）；通过 `scripts/packaging/main.go` 生成 `www/release.sig`（对 `exe` + 排序 `www/*` 排除 `release.sig` 的 Ed25519 签名），天然随 `www/*` 安装并打入同事 `/download.zip`，仅内嵌公钥时强制校验。

**Acceptance criteria:**
- [x] 不含 `www/network.js` 和 `www/storage.js` 的测试 ZIP 可通过 `update_package.go` 校验。
- [x] 非官方仓库 HTTPS 链接默认被拒（环回测试源与构建覆盖除外）；构建内嵌 `releasePubKey` 时篡改 1 字节的 GitHub 包与同事传包均被拒装，合法签名包通过且二次转传给第三台同事同样验签通过。
- [x] 无公钥的开发构建沿用原版本标记校验，`scripts/test-release.ps1` 与既有热更新测试全绿。

**Verification:**
- [x] Tests pass: `go test -v ./launcher/...`
- [x] Tests pass: `npm test`、`node tests/hot-update-launcher.cjs`（Windows PowerShell 5.1）、`go -C scripts/packaging test ./...`；临时匹配密钥构建及解压验签通过，不匹配密钥在写入输出前失败。
- [x] Build succeeds: `powershell -File ./build.ps1`

**Dependencies:** Task 1

**Files likely touched:**
- `launcher/update_package.go`
- `launcher/update_source.go`
- `scripts/packaging/main.go`
- `www/update.js`
- `.github/workflows/release.yml`（注：单测同步放在 `launcher/update_test.go` 与 `tests/update.test.mjs` 一并更新验证）

**Estimated scope:** Medium (5 core files + test fixture sync)

---

### Task 3: 热更新三段式正式路径交接重启与事务落盘重试加固
**Description:** 临时 `.update-<hex>` 进程持久化 `installing`，完成磁盘替换后转为 `handoff`，保留回滚目录且保持 `handoffReady=false` → 释放端口并拉起正式根目录程序携带 `--handoff-final --handoff-stage-pid=<pid> --handoff-nonce=<nonce>`（透传端口/`--headless`/`--loopback`/未来 `--data-dir`）→ 正式程序带 8s 重试绑定端口、跳过 `loadJoin(root, false)` 保持 `join.json` 字节不变、持久化 `committed` 后才确认接管并待临时进程退出后清理事务。未确认接管的中断按 `rolling_back` 恢复，启动恢复若替换了当前可执行文件则重新拉起恢复的版本；旧 Go 事务兼容无正式可执行文件备份的格式。同步为 `.tx-pending.json` 补 `Sync()` 及 Windows `os.Rename` ≤5 次短退避重试。

**Acceptance criteria:**
- [x] 热更新完成并刷新页面后，实际监听 `39241` 的进程路径为安装根目录正式可执行文件，`join.json` 字节 100% 未被改写。
- [x] 正式进程接管失败时自动回滚旧版并恢复服务，不白屏失联；连续两次热更新后无 `.update-*` 目录残留。
- [x] 补齐正式路径、二次更新与接管失败回滚单元测试。

**Verification:**
- [x] Tests pass: `go test -v ./launcher/...`（含真实 Windows 进程交接与中断恢复测试 `TestRealProcessCanonicalHandoff`、`TestRealProcessInterruptedHandoffRecovery`）
- [x] Tests pass: `node tests/hot-update-launcher.cjs`、`node --test tests/release-cleanup.test.cjs`、`node tests/hot-update.cjs`、`node tests/hot-update-legacy-windows.cjs`（Windows PowerShell 5.1，本机真实进程与浏览器验证）。
- [x] Build succeeds: `powershell -File ./build.ps1`

**Dependencies:** Task 2

**Files likely touched:**
- `launcher/update_install.go`
- `launcher/main.go`
- `launcher/update_test.go`
- `tests/hot-update-launcher.cjs`

**Estimated scope:** Medium (4 files)

---

### Task 4: `/download.zip` 零重压缩预缓存、单路由写超时与并发连接清理
**Description:** 在 `launcher/package.go` 实现按需构建的只读内存压缩模板（仅在 `app.update.available()` 后生成、版本变化自动失效、保留 Linux `0755` 权限与全部 `www/*` 含 `release.sig`），单次下载新建 `zip.Writer` 用标准库 `(*zip.Writer).Copy` 零重压缩直拷条目再写入本次 `join.json`；加并发信号量（上限 4，响应 `r.Context().Done()`），**不改 `http.Server.WriteTimeout`**，仅用 `http.NewResponseController(w).SetWriteDeadline(60s)` 限制 `/download.zip` 写超时；`www/update.js` 兼容流式未知总长进度；去全局 `Connection: close`，清理断开失活的 `app.clients`；`build.ps1` 加 `-s -w` 并在同步 `dist/鱼来/www` 前清理旧残留文件。

**Acceptance criteria:**
- [x] 50 并发 `/download.zip` 均输出各自携带正确邀请码且完整通过 CRC 校验的 ZIP，启动器常驻内存峰值 < 100 MB（`TestDownloadConcurrencySubprocessPeakMemory` 本轮 Windows 实测 43.60 MiB / 45,715,456 字节；模板构建 1 次由 `TestDownloadConcurrency` 验证）；慢客户端断开或超 60s 即释放资源，且不误断 `/local/events` 长连接。
- [x] 常规静态请求恢复 HTTP Keep-Alive；断线超时 `app.clients` 自动回收不泄漏内存。
- [x] 默认 4 个下载名额下，同一压缩模板只构建一次，等待模板的请求取消时及时退出，不阻塞正在构建的请求。
- [x] 构建产物含 `-s -w` 裁剪且不再残留已删除旧 `www/` 文件（本轮 `鱼来.exe` 8.26 MiB）；源目录、输出目录重叠或含目录联接时在清理前失败。

**Verification:**
- [x] Tests pass: `go test -v ./launcher/...`
- [x] Build succeeds: `powershell -File ./build.ps1` and `powershell -File ./build.ps1 -TargetOS linux -OutputDirectory ./dist/release-linux -ArchiveDirectory ./dist`

**Dependencies:** Task 2

**Files likely touched:**
- `launcher/package.go`
- `launcher/server.go`
- `launcher/server_test.go`
- `www/update.js`
- `build.ps1`

**Estimated scope:** Medium (5 files)

---

### Checkpoint M0-A: After Tasks 1–4
- [x] `go test -v ./launcher/...` 全绿；远端 Linux CI 已实测通过 `CGO_ENABLED=1 go test -race ./...`（PR #27 Run `48200065832`）。
- [x] 50 并发下载独立启动器进程峰值常驻内存 < 100 MB（见上述子进程测试），热更新后运行路径为正式根目录且 `join.json` 字节不变
- [x] Windows 与 Linux 发行包均可成功构建（Windows 3.99 MiB，Linux 4.69 MiB，ZIP 内 `fishcome` 权限实测 `0755`）

---

### Task 5: 前端 4 处精确止血（双代 `seen`、去切标签抢主、回声查表、高分屏精灵图合批）
**Description:** 同步修复 4 处低成本高收益前端痛点：`network.js` 将 `seen` 改为双代 Map 轮换（保留完整 120s TTL 并覆盖全部发送/接收入口，O(1) 无全扫尖峰）；全体活跃成员支持稳定选主时按节点 ID 排序，否则兼容旧版 `visible` 优先规则；`easter-eggs.js` 聊天回声改坐标索引查表零 `JSON.stringify`；`renderer.js` 与 `fish-sprites.js` 同步改按物理像素尺寸（`Math.round(size * dpr)`）缓存整鱼图并按当前精确逻辑尺寸绘制，修掉高分屏合批失效与缩放错位。

**Acceptance criteria:**
- [x] `seen` 双代 Map 保持 O(1)，同一 120s 窗口写入 200,002 条消息后，任何未到期消息均不提前淘汰。
- [x] 同版本双端切标签不触发选主重传；聊天回声零 `JSON.stringify` 调用且功能一致（5,000 鱼规模 649.7 ms → 5.3 ms）。
- [x] 125%/150%/200% DPR 下 2D 整鱼合批按物理位图复用，逻辑尺寸与坐标精确；相近分数缩放共享位图但独立计算绘制尺寸。

**Verification:**
- [x] Tests pass: `npm test`（530/530 全绿）
- [x] Tests pass: `node tests/browser-frame-rate.cjs` and `node tests/browser-easter-eggs.cjs`（以及 `tests/browser-bead-sea-3d.cjs`）
- [x] `tests/viewport.test.mjs` 验证高分屏精灵图逻辑尺寸，Node/Chromium 快速与完整基线均通过（同一初始样本、全部 12 个测试字素和鱼眼）；同口径快速基线留档：[改动前](baseline-m0-pre.json)、[改动后](baseline-m0-post.json)，均为实测原始 JSON。

**Dependencies:** Task 1

**Files likely touched:**
- `www/network.js`
- `www/app.js`
- `www/easter-eggs.js`
- `www/renderer.js`
- `www/fish-sprites.js`

**Estimated scope:** Medium (5 files)

---

### Checkpoint M0-Complete: After Task 5（M0 发版门禁）
- [x] `npm test`、`go test ./launcher/...` 与 `powershell -File ./scripts/test-release.ps1 -ArchivePath ./dist/fishcome-0.1.1-windows.zip`（含 Ed25519 签名包实测）全部通过
- [x] M0 过渡版具备向老客户端推送热更新及接收后续瘦身包的能力
- [ ] 提交人类审核并确认正式发版 M0，解锁 M1 与 M2 并行开发

---

## Phase M1: 前端拆解与 WebGL2 统一渲染（`webgl-viewport`）

### Task 6a: 拆出镜头控制器、增量视图状态并清理画布上方模糊合成
**Description:** 从 147KB `www/app.js` 拆出 `www/ui/store.js`（增量维护鱼数/造景/余额/我的鱼/近 24h 进食与鱼录，消灭每 500ms 全扫 5 万字元）与 `www/ui/viewport-controller.js`（补齐 `pointercancel`/`lostpointercapture`、`ResizeObserver` 缓存 `observationRect()` 消灭 240fps 强制回流）；移除 `www/style.css` 中覆盖在画布上的 `backdrop-filter: blur()` 及重复规则。

**Acceptance criteria:**
- [x] 240fps 跟随观察鱼时主线程零高频 `getBoundingClientRect()` 同步回流；拖动失焦或触屏中断后不卡死拖拽状态。
- [x] 500ms 步进不再触发全量 `fishCatalog` 重建与全海 50,000 字元扫描。

**Verification:**
- [x] Tests pass: `node tests/browser-frame-rate.cjs` and `node tests/browser-creator-keyboard.cjs`

**Dependencies:** Task 5

**Files likely touched:**
- `www/app.js`
- `www/ui/store.js`
- `www/ui/viewport-controller.js`
- `www/style.css`

**Estimated scope:** Medium (4 files)

---

### Task 6b: 高频 UI 面板虚拟化并同步界面契约检查
**Description:** 拆出 `www/ui/panels.js` 实现「我的鱼」视口虚拟滚动与共享单缩略图画布（消灭 500 个常驻 `<canvas>`）、聊天室增量追加不整表重建 DOM、以及「鱼谱」版本号判脏与视口裁剪；同步更新 `tests/ui-contract.test.mjs` 与 `tests/browser-release.cjs` 扫描 `www/ui/*.js` 保持完整元素覆盖。

**Acceptance criteria:**
- [x] 打开「我的鱼」「鱼谱」「观察面板」与聊天室时，500ms 更新无整表 DOM 销毁重建与 `JSON.stringify` 全表判脏。
- [x] `tests/ui-contract.test.mjs` 完整覆盖 `www/app.js` 及 `www/ui/*.js` 全部元素绑定。

**Verification:**
- [x] Tests pass: `node --test tests/ui-contract.test.mjs`
- [x] Tests pass: `node tests/browser-fish-profile.cjs` and `node tests/browser-chat.cjs`

**Dependencies:** Task 6a

**Files likely touched:**
- `www/app.js`
- `www/ui/panels.js`
- `www/pedigree.js`
- `tests/ui-contract.test.mjs`
- `tests/browser-release.cjs`

**Estimated scope:** Medium (5 files)

---

### Task 7: 实现多页动态 RGBA 光栅字形图集（epoch 回收，防单帧溢出）
**Description:** 构建面向 WebGL2 的多页动态 `2048×2048 RGBA8` 字形图集（按 DPR 分档自适应槽位，动态扩容至最多 8 页），直接用离屏 Canvas `fillText` 光栅化汉字、扩展字、组合字符簇与完整彩色 Emoji 写入槽位；采用极简本帧 epoch 回收非本帧槽位（单帧极端超限时先提交当前批次再重置页，绝不花屏），并提供显式 `dispose()`。

**Acceptance criteria:**
- [x] 汉字、生僻扩展字（`𠮷`）、组合字符（`é`）与彩色 Emoji（`👨‍👩‍👧‍👦`/`👩‍🚀`）全部原色清晰呈现。
- [x] 5,000+ 不重复字形同时可见时触发自动扩页或分批刷新，零错位、零花屏、零纹理泄漏。

**Verification:**
- [x] Tests pass: `node --test tests/glyph-atlas.test.mjs`

**Dependencies:** None

**Files likely touched:**
- `www/render/glyph-atlas-rgba.js`
- `tests/glyph-atlas.test.mjs`

**Estimated scope:** Small (2 files)

---

### Task 8: 建立纯视图渲染契约、实现 WebGL2 2D 实例化渲染器与局部网格命中
**Description:** 定义完全脱离 `engine.js`/`simulation-rows.js` 的纯数据视图适配层 `www/render/view-adapter.js`（同时服务 WebGL2 与保留的 CPU 兜底）；实现 WebGL2 2D 平面海景实例化渲染器（水深背景、网格、折线海底、鱼、造景、食物、海草、气泡、天气、事件、异象）；用带画面版本与实体有效性校验的局部网格（保留最近 4 帧插值位姿）取代每帧写 5 万点位数组。

**Acceptance criteria:**
- [x] 5,006 鱼 1080p（含 150%/200% DPR）下 WebGL2 2D 单帧耗时 < 2 ms，画面与原 2D 语义一致。
- [x] 240fps 与默认 2fps 下点击鱼、造景、海底旧聊天字、漂流瓶精准命中且校验目标未换属。
- [x] `view-adapter.js` 与 `webgl2-renderer.js` 零引用 `engine.js` 或 `simulation-rows.js`。

**Verification:**
- [x] Tests pass: `node --test tests/hit-grid.test.mjs tests/viewport.test.mjs`
- [x] Manual check: 对比海缘 1000 格接缝、缩放与点选一致性

**Dependencies:** Task 7

**Files likely touched:**
- `www/render/view-adapter.js`
- `www/render/webgl2-renderer.js`
- `www/render/hit-grid.js`
- `tests/hit-grid.test.mjs`

**Estimated scope:** Medium (4 files)

---

### Checkpoint M1-A: After Tasks 6a–8
- [x] `npm test` 通过，`ui-contract` 覆盖全部拆分模块
- [x] WebGL2 2D 单帧绘制 < 2 ms，汉字与彩色 Emoji 图集测试全绿

---

### Task 9a: 实现 WebGL2 3D 静态场景层（10 带海床、多面体岩石、焦散与光柱）
**Description:** 在 `www/render/webgl2-3d-scene.js` 中用静态顶点缓冲与实例化 Pass 重现既有 `scene-3d.js` 的 3D 立体环境：10 带 500×10 透视海床网格、~580 块带光照阴影的多面体 3D 岩石、水面波纹焦散、体积光柱与 3 层视差水尘，消除冷启动 CPU Voronoi 卡顿与平移 1px 重绘全地形问题。

**Acceptance criteria:**
- [x] 3D 静态场景（海床、岩石、焦散、光柱、水尘）在拖动与缩放时零 CPU 重绘尖峰，冷启动无卡顿。
- [x] 视觉层级与原 `scene-3d.js` 风格一致，遵守系统「减少动态效果」静止选项。

**Verification:**
- [x] Manual check: 在 1080p 与缩放区间核对 3D 海床、岩石阴影、焦散和光柱呈现（含 Canvas 3D vs WebGL2 3D 并排像素核对与 `terrainBuildCount === 1` 验证）

**Dependencies:** Task 8

**Files likely touched:**
- `www/render/webgl2-3d-scene.js`
- `www/render/webgl2-renderer.js`

**Estimated scope:** Small (2 files)

---

### Task 9b: 实现 WebGL2 3D 动态实体层（果冻拼豆、连桥与挤出立体字）
**Description:** 在 `www/render/jelly-shader.js` 与 `www/render/webgl2-3d-entities.js` 中实现 3D 动态元素：实例化果冻拼豆（片元解析透光/高光/鱼眼发光，叠加 RGBA 字形不拉伸）、实例化鱼体柔性连桥（GPU 顶点计算波浪摆动与换向弹性，彻底淘汰 7 万次 CPU `stroke()`）、造景圆形拼豆与非果冻字符 3D 挤出厚度字，及投放预览。

**Acceptance criteria:**
- [x] 5,006 鱼 1080p 下完整 3D 立体海景单帧耗时 < 2 ms（实测 p50 1.2 ms、p95 1.5 ms、18 次绘制调用），无 512 缓存溢出退化。
- [x] 果冻连桥、波浪摆动、呼吸收敛、文字不拉伸、造景柔光与减弱动态效果全部完整保留。

**Verification:**
- [x] Tests pass: `node tests/browser-bead-sea-3d.cjs`、`node --test tests/webgl2-3d.test.mjs`、`node tests/browser-webgl2.cjs`
- [x] Manual check: 反复切换 2D/3D（20 次）验证无显存泄漏与视觉瑕疵

**Dependencies:** Task 9a

**Files likely touched:**
- `www/render/jelly-shader.js`
- `www/render/webgl2-3d-entities.js`
- `www/render/webgl2-renderer.js`

**Estimated scope:** Medium (3 files)

---

### Task 10: 接入双 Canvas CPU 2D/3D 自动回退、6000×606 CPU 全景合影与帧率协同
**Description:** 新增统一渲染装配层 `www/render/index.js`：采用双 Canvas / 重建切换机制严格隔离 WebGL2 上下文与 CPU 2D/3D 上下文，遇到无 WebGL2、`webglcontextlost` 或显式软绘时自动平滑回退到解耦后的 CPU 2D 与 3D `Scene3D` 软件绘制（清理旧 Worker 与接续未完成点击）；6000×606 全景合影固定走 CPU 离屏绘制（避开 4096 纹理上限）；统一接入 1–240fps 帧率滑杆并适配 `tests/browser-frame-rate.cjs`。

**Acceptance criteria:**
- [x] 禁 WebGL2 或触发 `webglcontextlost` 后自动切至独立 CPU `<canvas>`，2D 与 3D 全部画面与点击无缝可用，无上下文冲突报错。
- [x] 6000×606 全景合影在低配/SwiftShader 环境下稳定产出且通过 `checkpoint-picture.test.mjs`。
- [x] 既有 CPU `renderer.js` / `scene-3d.js` 经 `view-adapter.js` 解耦对 `engine.js` 的强依赖。

**Verification:**
- [x] Tests pass: `node --test tests/frame-rate.test.mjs tests/checkpoint-picture.test.mjs`
- [x] Tests pass: `node tests/browser-frame-rate.cjs` and `node tests/browser-bead-sea-3d.cjs`

**Dependencies:** Task 6b, Task 9b

**Files likely touched:**
- `www/render/index.js`
- `www/app.js`
- `www/renderer.js`
- `www/scene-3d.js`
- `tests/browser-frame-rate.cjs`

**Estimated scope:** Medium (5 files)

---

### Task 11: 补齐三浏览器 WebGL2 与 CPU 降级回归并接入 CI
**Description:** 新增 `tests/browser-webgl2.cjs` 自动覆盖 WebGL2 2D/3D、多字形彩色 Emoji、局部点击命中、上下文丢失降级及 5,006 鱼帧时采样，并接入 `.github/workflows/check.yml`。

**Acceptance criteria:**
- [x] 自动回归覆盖 WebGL2 主路径与强制 CPU 降级路径下的 2D/3D 绘制与点选。
- [x] CI 检查流绿灯且总耗时可控（PR #27 Run `48200065832`：`Verify (windows)` 17m29s、`Verify (linux)` 19m4s、`Test release selection` 14s 全绿）。

**Verification:**
- [x] Tests pass: `node tests/browser-webgl2.cjs`
- [x] Tests pass: `node tests/baseline-route-b.mjs --quick`

**Dependencies:** Task 10

**Files likely touched:**
- `tests/browser-webgl2.cjs`
- `.github/workflows/check.yml`

**Estimated scope:** Small (2 files)

---

### Checkpoint M1-Complete: After Tasks 9a–11（M1 发版门禁）
- [ ] Chrome / Edge / Firefox 核验 WebGL2 与双 Canvas CPU 软绘全部通过（Chromium、Edge 实页已通过；Firefox 153 无界面启动发生 SWGL 帧缓冲错误，待可运行环境核验）
- [x] 5,006 鱼 1080p 2D/3D 稳态提交耗时 < 2 ms（Chromium SwiftShader：2D P50 0.5–1.3 ms / P95 0.8–1.7 ms；3D P50 1.2 ms / P95 1.4 ms；`baseline-route-b.mjs --quick` 通过）
- [ ] 提交人类审核并可独立发版 M1

---

## Phase M2: Go 多租户原生存储与 TCP 39241 底座（`native-storage-net`）

> M2 仅交付独立验证通过的 Go 后端底座，不编写一次性的“浏览器 JS 模拟 ↔ Go 网格/存储”过渡网桥，由 M3 一次性切流。

### Task 12: 实现 `internal/crypto`（raw 64B P-256 验签与原字节归档 SHA-256）
**Description:** 在 `internal/crypto` 实现与前端 `www/storage.js` 及 `www/archive.js` 100% 字节一致的密码学原语：JWK P-256 公钥转 `actorId`、**64 字节 IEEE P1363 raw `(r||s)`** ECDSA P-256 签名与验签（直接对原始字节流验签，不重排 JSON 键序）、以及**未压缩原始 JSON 字节 SHA-256** 归档内容哈希核验。

**Acceptance criteria:**
- [x] 用前端 `www/storage.js` 生成的真实 P-256 签名与 `www/archive.js` 生成的真实归档块测试，Go 端 100% 验签和哈希通过，篡改 1 字节即拒收。
- [x] 零第三方加密依赖，仅用 Go 标准库 `crypto/ecdsa`、`crypto/elliptic`、`crypto/sha256`。

**Verification:**
- [x] Tests pass: `go test -v ./internal/crypto/...`（语句覆盖率 93.3%）

**Dependencies:** Task 2

**Files likely touched:**
- `internal/crypto/p256.go`
- `internal/crypto/archive_hash.go`
- `internal/crypto/crypto_test.go`

**Estimated scope:** Small (3 files)

---

### Task 13: 实现 `internal/store`（带 `commitSeq` 原子快照、CRC32 追加 WAL 与原字节冷归档）
**Description:** 用 Go 标准库实现单 Profile 事务存储：每个快照带严格单调 `commitSeq`（原子 `tmp → Sync → Rename`）；WAL 帧记录 `[u32 len][u32 crc32][u64 seq][u8 kind][payload]`，后台压实时新写平滑切入下一代 WAL 不丢失；资产变更（造鱼/造景/投食/聊天/归档/退网）走 50ms 组提交 `Sync()`，被动游动异步缓冲；归档段以原始 `.gz` 字节落盘绝不重编码；启动恢复严格区分正常末尾残帧（安全截断）与中段损坏（报警并回退最近有效快照）。

**Acceptance criteria:**
- [x] 5,006 鱼增量帧追加写 < 2 ms（实测 0.012 ms/次、1 alloc/op），后台压实快照期间写入阻塞 0 ms，冷启动读回 5,006 鱼快照 < 50 ms（实测 1.84 ms）。
- [x] 末尾截断单测自动无损恢复，中段篡改、损坏 `commitSeq`、备份失败与回退后 WAL 断号单测精确报警并回退上一有效快照。
- [x] 归档原字节透传读回后与 `internal/crypto` 校验 100% 匹配。

**Verification:**
- [x] Tests pass: `go test -v ./internal/store/...`（语句覆盖率 84.3%，Linux 交叉编译通过）
- [x] Benchmark check: `go test '-bench=.' -benchmem ./internal/store/...`

**Dependencies:** Task 12

**Files likely touched:**
- `internal/store/wal.go`
- `internal/store/snapshot.go`
- `internal/store/archive.go`
- `internal/store/store_test.go`

**Estimated scope:** Medium (4 files)

---

### Task 14: 实现 `internal/profile` 目录文件锁、多租户隔离与流式 `tide-backup-1` 兼容
**Description:** 实现多租户 Profile 管理器：默认目录 `%LOCALAPPDATA%\Fishcome\profiles\<profileId>\`（Linux `$XDG_DATA_HOME/fishcome/profiles/<profileId>\`），支持 `--data-dir` 显式覆盖且非默认端口（`!=39241`）自动隔离端口子目录防测试撞库；为每个 Profile 目录加跨进程 OS 文件锁（`LockFileEx`/`flock`）；提供次要「恢复本机已有身份」列表接口（不打断默认 `#nickInput` 注册流程）；流式读写既有 `tide-backup-1` JSON（含仅有身份无世界检查点的旧备份），不发明第二套备份格式。

**Acceptance criteria:**
- [x] 同机双进程尝试写同一 Profile 目录时文件锁明确拦截防毁库；多浏览器配置完全隔离且换解压包保留原存档。
- [x] 30 天大归档流式导出 `tide-backup-1` 内存峰值 < 16 MB（64 块 / 42.42 MiB 实测导出 3.30 MiB、导入 6.47 MiB，且流式上限防异常大归档 OOM），且能完整导入既有含世界或仅含身份的旧备份。

**Verification:**
- [x] Tests pass: `go test -v ./internal/profile/...`（覆盖率 79.0%，含真实跨进程锁、流式内存与 240h 休眠/回拨租约测试）
- [x] Build succeeds: `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./internal/...`

**Dependencies:** Task 13

**Files likely touched:**
- `internal/profile/manager.go`
- `internal/profile/lock_windows.go`
- `internal/profile/lock_unix.go`
- `internal/profile/backup.go`
- `internal/profile/manager_test.go`

**Estimated scope:** Medium (5 files)

---

### Checkpoint M2-A: After Tasks 12–14
- [x] `go test -cover ./internal/crypto/... ./internal/store/... ./internal/profile/...` 全绿（93.3% / 84.3% / 79.0%）
- [x] 真实前端 P-256 签名/归档哈希交叉验证、WAL 断电恢复、文件锁与流式 `tide-backup-1` 全过

---

### Task 15: 引入 `coder/websocket` 实现 `/ws`、精简在线租约与 240h 休眠/复活契约
**Description:** 在 `go.mod` 引入零传递依赖纯 Go 库 `github.com/coder/websocket`，于 `launcher/ws.go` 开放本机 `/ws` 通道（严格校验 `IsLoopback + Host + Origin`）；在 `internal/profile/lease.go` 实现精简两项状态模型：`onlineLease`（同 `profileId` 活跃连接计数 + 正常 5s / 热更新 20s 宽限 + `wallDelta - monoDelta > 90s` 或 `wallDelta > 90s` 休眠防刷时长）与 `worldDeadline`（墙钟 240h 湮灭 + 磁盘只读 `prior-world.snap` 支撑跨刷新旧根复活）。

**Acceptance criteria:**
- [x] 跨站或非本机 `Origin` 访问 `/ws` 被直接拒绝；关闭同身份最后标签 5s 内冻结在线时长并刷盘 `lastOnlineAt`，仅启动器常驻绝不累加在线奖励。
- [x] 热更新 20s 交接窗口不误退网；休眠 >90s 不计入在线时长；本地 240h 湮灭后跨刷新重连存活老世界可凭 `prior-world.snap` 恢复。

**Verification:**
- [x] Tests pass: `go test -v ./internal/profile/... ./launcher/... -run "TestLease|TestWS"`
- [x] Build succeeds: `pwsh -File ./build.ps1`（确认 `CGO_ENABLED=0` 零影响）

**Dependencies:** Task 14

**Files likely touched:**
- `go.mod`
- `internal/profile/lease.go`
- `internal/profile/lease_test.go`
- `launcher/ws.go`
- `launcher/server.go`

**Estimated scope:** Medium (5 files)

---

### Task 16: 实现幂等 IndexedDB 冻结校验原子迁移接口（`/local/migrate`）
**Description:** 实现从浏览器 `IndexedDB('tide-world-v1')` 向 `internal/store` 的幂等分片迁移通道：完整涵盖分页检查点、`saveGeneration`、旧版分叉历史与全部引用归档块；Go 端经 `internal/crypto` 核验身份、签名与归档哈希后按单提交序号原子落盘并支持重复调用幂等确认；前端 `www/ui/migrate.js` 冻结本地写并保留原 IndexedDB 只读不删（待 M3 切流激活，M2 用专用浏览器迁移测试独立验收）。

**Acceptance criteria:**
- [x] 完整迁移分页检查点、旧版分支与全部归档后，身份、鱼数、余额、历史卡与归档哈希 100% 匹配。
- [x] 迁移中途刷页或 Go 已提交但前端未记标记时，重开页面幂等收口不重复导入、不损坏原 IndexedDB。

**Verification:**
- [x] Tests pass: `go test -v ./launcher/... -run TestMigrate`
- [x] Tests pass: `node tests/browser-migrate-native.cjs`

**Dependencies:** Task 15

**Files likely touched:**
- `launcher/migrate.go`
- `www/ui/migrate.js`
- `tests/browser-migrate-native.cjs`
- `launcher/server_test.go`

**Estimated scope:** Medium (4 files)

---

### Task 17: 实现复用 TCP 39241 二进制连接池与动态多网卡 `YL1` 选址修复
**Description:** 在现有 `39241` 监听端口上通过 HTTP `Upgrade: fishcome-p2p/1` 建立全双工长度前缀二进制长连接（`[u32 len][u8 kind][payload]`），零新增防火墙端口，与现有 HTTP 静态/状态/下载路由共存；同步修复 `launcher/invite.go` 动态刷新活跃网卡并过滤 WSL/Docker/Hyper-V 虚拟网桥与 `169.254.0.0/16` APIPA。

**Acceptance criteria:**
- [x] 两个 Go 节点仅凭现有 `YL1` 邀请码在 TCP 39241 上建立二进制长连接，双向背压限流正常且不干扰 `/status` 与 `/download.zip`。
- [x] 切换网卡或过滤虚拟网桥后，邀请码自动更新为有效局域网地址。

**Verification:**
- [x] Tests pass: `go test -v ./internal/mesh/... ./launcher/... -run "TestTransport|TestInvite"`

**Dependencies:** Task 15

**Files likely touched:**
- `internal/mesh/transport.go`
- `internal/mesh/frame.go`
- `internal/mesh/transport_test.go`
- `launcher/invite.go`
- `launcher/server.go`

**Estimated scope:** Medium (5 files)

---

### Task 18: 实现度 6–8 弹性去重网、拉取补缺、守护进程选主与 500 进程压测
**Description:** 按 YAGNI 原则在 `internal/mesh` 实现度 6–8 弹性随机邻接网（补邻居跳过满载节点）、带 120s TTL 的 O(1) 分代去重、缺失序号拉取补齐与守护进程心跳租约选主（仅面向在线身份，故障 3–5s 接替）；编写 500 进程本地同步与批量下线压测（暂不做 Plumtree 剪枝，实测达标即收口）。

**Acceptance criteria:**
- [x] 500 节点模拟 15 KB/步、2 步/秒负载下，单节点平均带宽 < 300 KB/s，消息扩散 P99 < 150 ms。
- [x] 任意时刻同时杀掉 20% 节点（含主节点），5 秒内自愈拓扑并完成切主，零死锁与零内存泄漏。

**Verification:**
- [x] Tests pass: `go test -v ./internal/mesh/...`

**Dependencies:** Task 17

**Files likely touched:**
- `internal/mesh/gossip.go`
- `internal/mesh/leader.go`
- `internal/mesh/gossip_test.go`
- `internal/mesh/scale_test.go`

**Estimated scope:** Medium (4 files)

---

### Checkpoint M2-Complete: After Tasks 15–18（M2 原生底座门禁）
- [x] Windows 本地 `go test ./launcher/... ./internal/...` 与远端 Linux CI `CGO_ENABLED=1 go test -race ./...` 全绿（PR #27 Run `48200065832`）
- [x] 500 节点压测（聚合 TX+RX 231.6 KB/s < 300 KB/s、p99 10.2 ms < 150ms、切主 3.45s < 5s）与 `tests/browser-migrate-native.cjs` 全绿
- [x] 零破坏现有用户运行（M2 底座随 M3 一并上线，暂不发版）

---

## Phase M3: 全栈 Go 101×1000 SoA 模拟引擎与一体化切流（`go-soa-engine`）

### Task 19a: 实现 101×1000 扁平网格、稀疏重叠表、地形与 UTF-16 码点 FNV-1a
**Description:** 在 `internal/sim` 建立核心底层结构：`1000 × 101 = 101,000` 格 `GridOwner [101000]uint16`（哨兵 `0xFFFF` 指向稀疏 `Overlaps` 溢出表承载历史/合流重叠鱼）、`GridFlags [101000]uint8`、`SceneryDist [101000]uint8`（变更时多源 BFS 更新）、`FoodBits [1579]uint64`、周期折线海底与 `WorldHashUTF16`（严格复刻 `www/world-hash.js` UTF-16 码点含未配对代理项 FNV-1a）。

**Acceptance criteria:**
- [x] `y = 0..100`（含纪念碑底行 `y = 100`）全部合法零越界；重叠格支持任意数量旧档重叠鱼无丢失。
- [x] `WorldHashUTF16` 与海底折线生成对 1,000 组含 Emoji/孤立代理项样本与 JS 输出 100% 比特一致。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestGrid|TestHash|TestTerrain"`

**Dependencies:** Task 12

**Files likely touched:**
- `internal/sim/grid.go`
- `internal/sim/hash.go`
- `internal/sim/terrain.go`
- `internal/sim/grid_test.go`

**Estimated scope:** Medium (4 files)

---

### Task 19b: 实现 8 方向增量前沿游动、轮廓共享与游动影子回放
**Description:** 在 `internal/sim` 实现预分配槽位鱼表（自由链表回收）、共享 `HullPool`（8 方向前沿/离格增量更新）、转身扫格、旧档小数坐标冷分支与有界空位搜索；搭建首个游动影子回放测试与 JS 输出逐步比对。

**Acceptance criteria:**
- [x] 5,006 鱼纯游动与逐格碰撞单步 < 0.8 ms，热循环趋近 `0 allocs/op`，火山/重叠/新生鱼全部走全速路径不退化。
- [x] 游动影子回放对比 `scripts/replay-swimming.mjs` 核心夹具（普通游动、跨界、小数坐标）0 差异。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestSwim"`
- [x] Benchmark check: `go test -bench=BenchmarkSwim5000 -benchmem ./internal/sim/...`

**Dependencies:** Task 19a

**Files likely touched:**
- `internal/sim/swim.go`
- `internal/sim/hull.go`
- `internal/sim/swim_test.go`
- `internal/sim/testdata/shadow-*.json.gz` (Task 25b frozen historical JS output)

**Estimated scope:** Medium (4 files)

---

### Task 20: 实现进食冷却、饥饿抑郁掉块、公母繁殖与精准运动统计（附影子回放）
**Description:** 实现眼元视野寻食（浅 20/深 10）、大鱼优先争食、60 分钟连续进食冷却、24h 饥饿掉外轮廓与最大连通块保留、公母贴合 5s 结伴 1h 合体与分裂出生（含眼位保障、归属、鱼谱与祖传字路径）、以及按北京时间自然日累计的精准运动量（转头、碰壁与合流纠偏不计），并接入对应影子回放测试。

**Acceptance criteria:**
- [x] 进食冷却、争食、饥饿断裂、公母繁殖遗传与运动统计全部通过对照旧规则测试与影子回放等价核对。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestFeeding|TestBreeding|TestStatus"`

**Dependencies:** Task 19b

**Files likely touched:**
- `internal/sim/feeding.go`
- `internal/sim/breeding.go`
- `internal/sim/status.go`
- `internal/sim/lifecycle_rules_test.go`

**Estimated scope:** Medium (4 files)

---

### Checkpoint M3-A: After Tasks 19a–20
- [x] 网格、游动、进食、繁殖与运动统计单测与分块影子回放全绿
- [x] `BenchmarkSwim5000` 达到单步 < 0.8 ms 与极低堆分配

---

### Task 21a: 实现创世初始鱼、海草生长摇摆、生态调节与气泡（附影子回放）
**Description:** 实现新世界创世规则（`genesis.js` 内置海洋账号、1% 初始草与 2–10 条初始鱼确定性凭据）、海草整点发芽/向上生长/2s 摇摆/72–120h 寿命与枯萎脱落、31×31 生态密度反馈、自然沉积风化以及海草气泡生成与每 25 格方阵扩张，确保 200h 离线到期结算耗时 < 15 ms。

**Acceptance criteria:**
- [x] 创世、海草、生态密度、沉积风化与气泡全部匹配既有规则单测与影子回放；离线 200h 恢复按到期规则结算（不补演已消失历史气泡）且总耗时 < 15 ms。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestGenesis|TestSeaweed|TestEcology|TestBubbles"`

**Dependencies:** Task 19b

**Files likely touched:**
- `internal/sim/genesis.go`
- `internal/sim/seaweed.go`
- `internal/sim/ecology.go`
- `internal/sim/bubbles.go`
- `internal/sim/ecology_test.go`

**Estimated scope:** Medium (5 files)

---

### Task 21b: 实现抑郁抽签康复、NPC 食肉鱼与海底火山岩石（附影子回放）
**Description:** 实现全海 ≥300 鱼抑郁整点抽签、每小时掉块与「乐」字康复；>200 鱼最多 4 条 NPC 食肉鱼视野 24 格捕食与冷却；每 30 分钟 25% 抽签（间隔 ≥6h）海底火山预警、最多 32 个「浆」与 10 分钟冷却为「岩」（全海上限 2,000 块）；严格遵守全员离线不补演规则。

**Acceptance criteria:**
- [x] 整点 1,000 条抑郁鱼结算、4 条食肉鱼巡逻与火山喷发凝岩全部通过规则与影子回放核对，且单步无长尾尖峰。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestPopulation"`

**Dependencies:** Task 20

**Files likely touched:**
- `internal/sim/depression.go`
- `internal/sim/predator.go`
- `internal/sim/volcano.go`
- `internal/sim/population_test.go`

**Estimated scope:** Medium (4 files)

---

### Task 21c: 实现鱼生社交、天气浮游、六大彩蛋、8 种随机事件与 3 大异象（附影子回放）
**Description:** 实现鱼小性格、熟鱼（45s 相处/重逢暗号）、常去造景记忆与搬迁重逢、3 分钟天气（轻水流/光带/最多 10 颗浮游食物）、最近 512 条鱼生片段、8 种随机事件（6 分钟 45% 抽签）与克苏鲁/哥斯拉/幽灵船三大稀有异象（严格遵守离线不补演与到期先结算消失规则）。

**Acceptance criteria:**
- [x] 5,006 鱼全规则完整单步（含全套生态、事件、异象）中位 < 1.5 ms、P99 < 3 ms，且全量规则与影子回放一致。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestLife|TestEvents|TestLegends"`
- [x] Benchmark check: `go test -bench=BenchmarkFullStep5000 -benchmem ./internal/sim/...`

**Dependencies:** Task 21a, Task 21b

**Files likely touched:**
- `internal/sim/life.go`
- `internal/sim/random_events.go`
- `internal/sim/legends.go`
- `internal/sim/life_events_test.go`

**Estimated scope:** Medium (4 files)

---

### Task 22a: 实现配额账本、推广奖励、造景全操作与 UAX #29 聊天沉积
**Description:** 引入零传递依赖纯 Go 库 `github.com/rivo/uniseg`，实现完整账号配额账本（初始 20 + 在线每小时 +1 + 推广 +10 单新号仅奖一次）、人工操作经 `internal/crypto` 校验 P-256 签名（拒绝改鱼与退款）、造景搬动/90°旋转/2×放大与 0.5×缩小/改字/删除及费用碰撞校验，以及 240h 湮灭聊天按 UAX #29 字素簇拆字沉积海底（100% 保留组合字与 ZWJ 彩色 Emoji）。

**Acceptance criteria:**
- [x] 推广奖励防重、造景全部编辑操作、历史 P-256 操作验签以及含 `👨‍👩‍👧‍👦`/`👩‍🚀`/`é` 的聊天海底沉积 100% 通过单测。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestLedger|TestScenery|TestChat"`

**Dependencies:** Task 12, Task 20

**Files likely touched:**
- `go.mod`
- `internal/sim/ledger.go`
- `internal/sim/scenery.go`
- `internal/sim/chat.go`
- `internal/sim/ledger_chat_test.go`

**Estimated scope:** Medium (5 files)

---

### Task 22b: 实现完整业务级 `MergeWorld`、240h 湮灭与旧根复活纠错
**Description:** 在 `internal/sim/merge.go` 实现完整业务级世界合流与合法性校验（独立世界合流稳定择优海底、重叠鱼与造景整体移至最近空位、满海保留待安置不丢作品、同身份初始 20 只认一次允许负余额、冲突进食/繁殖/抑郁/异象/聊天合并去重），以及发现旧根存活时撤销误沉积并修正纪念卡。

**Acceptance criteria:**
- [x] 两个独立 2,500 鱼世界合流、长时分区合流与满海合流均零作品丢失，余额与血缘口径 100% 与原规则一致。
- [x] 240h 假湮灭后重逢旧根正确撤销沉积、恢复聊天并修正纪念卡。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestMerge|TestAnnihilation"`

**Dependencies:** Task 21c, Task 22a

**Files likely touched:**
- `internal/sim/merge.go`
- `internal/sim/annihilation.go`
- `internal/sim/merge_test.go`

**Estimated scope:** Medium (3 files)

---

### Task 23: 全量真实 5,006 鱼两步影子回放验收与 `WORLD_RULES` 升级
**Description:** 分两步完成最终等价与升级门禁：
- **Step A（旧规则 0 差异）**：用外部真实 5,006 鱼备份 + 仓库合成夹具跑连续 100 步（含跨整点、投喂、归档、合流）完整影子回放，核对新旧引擎全字段语义 0 差异；
- **Step B（独立规则升级）**：在 `www/rules.js` 升级规则版本（新增 `"transport": 2` 标明原生 TCP 协议隔离旧 WebRTC 客户端并触发友好升级提示），并独立验收 4 项既定规则缺陷修复（普通饥饿解除繁殖、抑郁致死补 `cause: 'depression'`、过期食物有界 BFS、UTF-8 排序）。

**Acceptance criteria:**
- [x] Step A 连续 100 步全量影子回放 0 差异通过；Step B 4 项修复与 `"transport": 2` 协议不兼容提示单测全绿。
- [x] 5,006 鱼全规则单步中位 < 1.5 ms、P99 < 3 ms，30 天逐小时生态压力测试内存有界稳态。

**Verification:**
- [x] Tests pass: `go test -v ./internal/sim/... -run "TestShadowReplay|TestV2Rules"`
- [x] Benchmark check: `go test -bench=BenchmarkFullStep5000 -benchmem ./internal/sim/...`

**Dependencies:** Task 22b

**Files likely touched:**
- `internal/sim/shadow_test.go`
- `www/rules.js`
- `internal/sim/testdata/shadow-*.json.gz` (Task 25b frozen historical JS output)

**Estimated scope:** Small (3 files)

---

### Checkpoint M3-B: After Tasks 21a–23
- [x] 全量 Go SoA 引擎 5,006 鱼中位 < 1.5 ms、P99 < 3 ms
- [x] 两步影子回放验收全绿，具备一次性切流条件

---

### Task 24: 一体化 `/ws` 切流（二进制增量帧、位姿流与前端只读查询契约）
**Description:** 正式将 Go 端的 `sim + store + mesh` 组装进 `internal/profile/runtime.go`，通过 `/ws` 向浏览器视口直推二进制位姿与变更流，并在节点间通过 TCP 39241 广播紧凑二进制增量帧（≤15 KB/步）；同时提供轻量化只读查询与命令接口支撑 60fps 投放预览、观察面板、鱼谱、归档查看器、诊断扫描修复与测试用 `window.tide` 契约，并激活 Task 16 的首次 IndexedDB 幂等迁移。

**Acceptance criteria:**
- [x] 浏览器不再运行 JS 模拟、WebRTC 或 IndexedDB 日常写入，全部操作（造鱼/造景/投食/聊天/备份/观察/诊断）与 2D/3D WebGL2/CPU 渲染均由 Go 守护进程经 `/ws` 驱动。
- [x] 5,006 鱼节点间稳态增量帧 ≤ 15 KB（压缩后，实测 11,077 B），本地 `/ws` 推送与前端解码均 < 1 ms（Go 0.15 ms / 前端 0.32–0.52 ms）；首次从旧版升级自动完成 IndexedDB 无损迁移。

**Verification:**
- [x] Tests pass: `go test ./launcher/... ./internal/...`
- [x] Tests pass: `node tests/browser-webgl2.cjs`, `node tests/browser-migrate-native.cjs`, and `node tests/browser-smoke.cjs`

**Dependencies:** Task 10, Task 16, Task 18, Task 23

**Files likely touched:**
- `internal/sim/delta.go`
- `internal/profile/runtime.go`
- `launcher/ws.go`
- `www/render/binary-feed.js`
- `www/app.js`

**Estimated scope:** Medium (5 files)

---

### Task 25a: 建立旧测试覆盖映射并迁移强绑定旧模块的 CI 测试
**Description:** 按“不丢失原覆盖点”原则建立旧 JS 测试到 Go 单元测试 / 原生 Playwright E2E 的完整映射表；改造依赖旧 Mock Node / IndexedDB / `simulation-worker.js` 的核心 CI 浏览器测试（`browser-frame-rate.cjs`, `browser-bead-sea-3d.cjs`, `hot-update.cjs`, `browser-startup-reconnect.cjs`, `browser-release.cjs`）使其通过真实 Go 守护进程与 `/ws` 验收，并在 Linux CI 加入 `CGO_ENABLED=1 go test -race ./...`。

**Acceptance criteria:**
- [x] `tests/` 全部文件覆盖状态已建账并接入机械守卫检查：已建立 [测试覆盖映射](test-coverage-map.md)，将 23 个未接入 CI 的历史旧模块浏览器脚本明确标为 `LEGACY_BROWSER`（不计入活跃覆盖），并在 `tests/ui-contract.test.mjs` 守卫全部 `KEEP`/`MIGRATED` 测试无缺失/占位模块引用；未迁移的自动归档淘汰与合影覆盖项已在映射表如实标注。
- [x] 双平台 CI 工作流（含 Windows 旧版 C# 热更新测试与 Linux `-race` 竞态检测）全绿（PR #27 Run `48200065832` 远端 Windows 与 Linux 全量验证通过）。

**Verification:**
- [x] 本机验证：`go test ./internal/... ./launcher/...`
- [x] 本机验证：`npm.cmd test` and `node tests/hot-update-legacy-windows.cjs`

**Dependencies:** Task 24

**Files likely touched:**
- `package.json`
- `.github/workflows/check.yml`
- `.github/actions/verify-package/action.yml`
- `tests/hot-update.cjs`
- `tests/browser-startup-reconnect.cjs`（以及 `tests/browser-release.cjs` 等受影响入口）

**Estimated scope:** Medium (5 files)

---

### Task 25b: 清理废弃前端管道与旧 WASM 桥接（保留 60B C# 兼容占位）
**Description:** 在 Task 25a 全量回归绿灯后，直接删除已被 Go 引擎替代的旧前端模拟/复制/锁步/分页管道文件与 `native/*.c` / `scripts/build-swimming.mjs`（不再保留双栈死代码）；**保留 `www/network.js` 与 `www/storage.js` 为仅含一行注释（~30 B）的占位文件**，零成本保证旧版 Windows C# 启动器直升热更新 CI（`tests/hot-update-legacy-windows.cjs`）继续 100% 通过。

**Acceptance criteria:**
- [x] 所列废弃前端管道已删除，全部前端模块导入检查无死引用，发行 ZIP 中保留两个 31 B 占位文件以兼容 C# 热更新白名单。
- [x] `build.ps1` 双平台零 CGO 构建、`scripts/test-release.ps1 -ArchivePath ...` 与本次指定的 12 项本机验证全部通过。

**Verification:**
- [x] Build succeeds: `pwsh -File ./build.ps1` and `pwsh -File ./build.ps1 -TargetOS linux -OutputDirectory ./dist/release-linux -ArchiveDirectory ./dist`
- [x] Tests pass: `pwsh -File ./scripts/test-release.ps1 -ArchivePath ./dist/fishcome-<ver>-windows.zip`

**本机与 CI 验收：** [M3 清理后实测基线与命令结果](baseline-m3-post.json)。远端 Linux `CGO_ENABLED=1 go test -race ./...` 与双平台发布包验收已于 PR #27 Run `48200065832` 全绿；仍待补齐的 V2 原生覆盖项（自动冷归档淘汰与无界面合影）见 [测试覆盖映射](test-coverage-map.md)。

**Dependencies:** Task 25a

**Files likely touched:**
- `www/`（删除废弃管道，留 2 个 30B 占位文件）
- `native/`（清理旧 C 源码）
- `scripts/build-swimming.mjs`
- `internal/sim/testdata/shadow-*.json.gz`
- `tasks/baseline-m3-post.json`
- `tasks/test-coverage-map.md`

**Estimated scope:** Medium (cleanup-only, zero new logic)

---

### Checkpoint M3-Complete: After Tasks 24–25b（M3 发版门禁）
- [x] 5,006 鱼全规则单步中位 < 1.5 ms / P99 < 3 ms，四段性能对比 Task 1 基线留档
- [x] 双平台发布包验收、Linux `-race` 与旧 C# 直升测试全部通过（PR #27 Run `48200065832`）
- [ ] 提交人类审核后进入 M4

---

## Phase M4: 真实办公内网分级验收（`lan-rollout`）

### Task 26: 执行 50→200→500 人真实办公内网分级压测与混沌核验
**Description:** 编写分级压测验收脚本并在真实企业办公网按 50 → 200 → 500 节点实测，覆盖跨 VLAN/Wi-Fi、低配核显与无 GPU 机、Chrome/Edge/Firefox 混连、批量关机下线、长时分区合流、双独立世界合流与热更新传播，记录四段实测指标至 `验证记录.md`。

**Acceptance criteria:**
- [x] 已落地可复测分级验收脚本 `scripts/lan-scale-verify.ps1`（支持 `-Mode local` 与 `-Mode lan`）并完成本机 50 → 200 → 500 Go 原生组网分级压测、5,006 鱼全规则与协议核验、以及真实 6 进程发行包集群故障切主/重启重连/20 并发下载实测，数据已写入 `验证记录.md`。
- [ ] 真实多台企业办公电脑 50 → 200 → 500 节点跨 VLAN/Wi-Fi、多浏览器与低配机现场验收无 OOM、无 120 秒停摆、无丢档（受单台开发机物理条件限制，待在企业内网运行 `scripts/lan-scale-verify.ps1 -Mode lan` 补齐现场数据）。

**Verification:**
- [x] 本机复测通过：`powershell -ExecutionPolicy Bypass -File ./scripts/lan-scale-verify.ps1 -Mode local -ReportPath ./test-output/lan-scale-verify-local.json`（产出已写入 `验证记录.md`）
- [ ] 企业内网真机运行：`powershell -ExecutionPolicy Bypass -File ./scripts/lan-scale-verify.ps1 -Mode lan -Peers <节点列表>`

**Dependencies:** Task 25b

**Files likely touched:**
- `internal/mesh/scale_test.go`
- `scripts/lan-scale-verify.ps1`
- `验证记录.md`

**Estimated scope:** Small (3 files)

---

### Task 27: 收口产品文档与发布说明
**Description:** 按 M0–M4 实际落地的实现与实测结论，更新 `README.md` 与 `鱼来世界开发规格.md`，清除已淘汰的 WebRTC 8 邻居/30 秒全量快照等旧说明，并将可选增强项（播树剪枝、`FCD1` 结构化直编、原生自动冷归档淘汰与无界面合影）记入 V2 备选池。

**Acceptance criteria:**
- [x] `README.md` 与 `鱼来世界开发规格.md` 100% 反映当前真实实现与实测边界，无旧架构说法残留，V2 可选增强备选池已归档。

**Verification:**
- [x] 全仓检索旧机制关键词（`WebRTC`/`TURN`/`EventSource`/`IndexedDB`/`8 个直接邻居`/`30 秒`/`swimming.c`/`Zig`/`www/engine.js` 等）核对文档一致性通过

**Dependencies:** Task 26

**Files likely touched:**
- `README.md`
- `鱼来世界开发规格.md`

**Estimated scope:** Small (2 files)

---

### Checkpoint M4-Final: Complete（最终推广门禁）
- [ ] M0–M4 本机工程验收与远端双平台 CI（含 Linux `-race`）均已全绿；待补齐真实企业办公内网 50→200→500 多机现场试跑
- [ ] 提交人类审核并准予提交发版 / 全员正式推广
