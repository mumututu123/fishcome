# Spec: 鱼来「改良路线 B'」全栈 Go 原生节点与薄 WebGL2 视口重构 — V1（终审定稿）

> 关联能力地图：[capability-map.md](capability-map.md) · 原产品规格：[../鱼来世界开发规格.md](../鱼来世界开发规格.md) · 热更新设计：[../热更新设计.md](../热更新设计.md) · 帧率规格：[../SPEC-sea-frame-rate.md](../SPEC-sea-frame-rate.md)

## 前置假设与已拍板决策（Assumptions & Finalized Choices）

1. **受信任办公内网模型（放松安全、严守 YAGNI）**：联机限定于同公司/团队局域网。不做 mTLS、不做局域网逐包加密、不做拜占庭防作弊、不做本地 Cookie 会话吊销或 PKI 证书轮换；保留本机环回 `Host`/`Origin` 校验（含 `/ws`）与游戏账本必需的 ECDSA P-256 业务操作签名。
2. **已拍板 — M0 保留极简 `www/release.sig` 单静态公钥 Ed25519 验签**：签名文件置于 `www/release.sig`（而非压缩包根目录），天然随 `www/*` 一起解包、安装并打入同事 `/download.zip`，彻底贯通 GitHub 与同事局域网两条更新链路且零额外分发胶水；仅用 Go 标准库 `crypto/ed25519` 校验单静态公钥（构建时由 `-ldflags` 注入，未注入公钥的开发构建沿用版本标记校验），并默认锁定官方仓库为 `mumututu123/fishcome`（本地环回测试与构建覆盖豁免）。
3. **已拍板 — M2 本机 WebSocket 引入 `github.com/coder/websocket`**：零传递依赖、纯 Go、`CGO_ENABLED=0` 无影响（约 +150 KB），避免手写 RFC 6455 在 100–160 KB 高频二进制帧分片、并发写、关闭握手与背压上踩坑；M3 聊天字素簇切分引入零传递依赖纯 Go 库 `github.com/rivo/uniseg`（UAX #29，保障组合字与 ZWJ 彩色 Emoji 不拆碎）。开工时核验许可证并固定版本。
4. **已拍板 — M2 独立交付原生底座、M3 一次性切流（真正零返工）**：M2 在 Go 内建成并压测通过存储、多租户租约、迁移工具与 TCP 39241 网格，**不为 M2 编写一次性“JS 模拟 ↔ Go 网格/存储”过渡网桥**；M3 完成 Go SoA 模拟引擎与逐块影子回放验收后，通过 `/ws` 一次性同步切流存储+网络+模拟。
5. **纯 Go 1.25（`CGO_ENABLED=0` 发行）**：本地持久化采用 Go 标准库二进制快照 + CRC32 追加日志（WAL）+ 原字节冷归档段，不引入 SQLite/CGO 驱动；流式读写既有 `tide-backup-1` JSON 格式，不新造第二套用户备份格式。
6. **单 GPU 后端（WebGL2）+ 完整 CPU 2D/3D 兜底**：不做 WebGPU 双后端；通过双 Canvas 切换机制保证 WebGL2 与 CPU 2D/3D 兜底无缝切换，并由独立纯数据视图层彻底解耦 CPU 渲染与 `engine.js`。
7. **范围边界**：未跟踪的 `trainer/` 目录是独立小模型实验，不纳入本规格；内部替换验收后直接清理旧代码，不留长期生产双引擎开关（仅保留 2 个 ~30 B 空注释占位文件兼容旧版 Windows C# 启动器直升 CI，直至正式停止支持 C# 迁移）。

---

## 1. Objective（目标与分段验收口径）

将「鱼来」从“胖浏览器沙箱 + 瘦启动器”演进为“**全栈 Go 多租户原生守护进程 + 薄 WebGL2 浏览器视口**”，在不牺牲任何既有玩法、历史备份/存档兼容与便携免安装体验的前提下，彻底打破模拟算力、500 人局域网同步、3D/2D 渲染和本地持久化的架构瓶颈。

### 四段式性能度量口径（严防口径漂移）
遵循 [鱼来世界开发规格.md](../鱼来世界开发规格.md) 的端到端严格刷新视角，同时拆开四段独立归因（不拿局部指标冒充整体 100×）：
1. **Go 模拟内核耗时（M3）**：5,006 活鱼 / 45,464 字符真实存档全规则单步中位 **< 1.5 ms**、P99 **< 3 ms**（含跨整点、火山、异象、归档；热循环趋近 `0 allocs/op`）。
2. **编码、传输与落盘耗时（M2–M3）**：节点间单步二进制增量 **≤ 15 KB（压缩后）**，500 进程模拟/内网压测下单节点带宽 **< 300 KB/s**，扩散 P99 **< 150 ms**，故障切主 **< 5 秒**；本地 WAL 增量落盘 **< 2 ms**（资产操作组提交 `fsync`，纯游动异步缓冲），归档停游 **0 ms**，冷启动 5,006 鱼 **< 50 ms**。
3. **GPU 绘制耗时（M1）**：1080p（含 125%–200% DPR）5,006 鱼 2D 与 3D 立体海景单帧绘制均 **< 2 ms**；无 GPU 环境完整回退 CPU 2D/3D 软件绘制。
4. **浏览器合成器端到端呈现**：如实记录并持续追踪原规格双端 20ms 呈现目标（承认 60Hz 下 Chromium 合成器自身 ~16–22ms 物理下限，优先消灭一切应用层额外抖动与漏步）。
5. **启动器分发与更新（M0）**：50 并发拉取 `/download.zip` 峰值内存 **< 100 MB**，热更新完成后稳定运行于安装目录正式路径。

---

## 2. Tech Stack（技术栈与依赖）

| 层级 | 选型 | 说明（YAGNI 原则） |
| --- | --- | --- |
| **原生守护进程 & 模拟引擎** | **Go 1.25.0**（发行构建 `CGO_ENABLED=0`） | 沿用现有 `launcher/`；标准库覆盖 HTTP、TCP 二进制帧、Ed25519、ECDSA P-256、Gzip、CRC32、WAL/快照 |
| **Go 第三方依赖** | 保留 `systray`、`godbus/dbus/v5`；M2 引入 `github.com/coder/websocket`；M3 引入 `github.com/rivo/uniseg`（UAX #29 字素簇） | 全纯 Go、零传递依赖膨胀、零 CGO、不引 SQLite 驱动与重型共识框架 |
| **前端视口与 UI** | **原生 ES Modules（零打包构建器）+ WebGL2 + 既有 Canvas 2D/3D CPU 兜底** | 三浏览器（Chrome / Edge / Firefox）通用，无外置字体包 |
| **测试与验证** | 本地 Windows：`go test ./...`；Linux CI（`CGO_ENABLED=1`）：`go test -race ./...`；`npm test`；Playwright `1.62.1` | 保护并平滑迁移现有 105 个测试文件；按模块建立影子回放等价核对 |
| **构建与发行** | `build.ps1` + `scripts/packaging` + GitHub Actions（Win/Linux x64） | M0 起加 `-s -w` 裁剪；M3 切流验收后清理 `native/*.c` 与 Zig 编译链 |

---

## 3. Commands（精确可执行命令）

> **环境注意**：本机 Windows 默认 `CGO_ENABLED=0` 且无 `gcc`，本地跑 `go test ./...`；竞态检测 `go test -race ./...` 作为 **Linux CI（`ubuntu-latest` + `CGO_ENABLED=1`）强制门禁**。`scripts/test-release.ps1` 的 `-ArchivePath` 为必填参数。

```powershell
# 1. Go 单元测试（Windows 本地；Linux CI 额外跑 CGO_ENABLED=1 go test -race ./...）
go test -cover ./launcher/...
# M2/M3 新增 internal/ 后：
go test -cover ./launcher/... ./internal/...

# 2. JS 规则单元测试（匹配 tests/*.test.mjs）
npm test

# 3. 本地构建便携发行包（-OutputDirectory 为解压目录，-ArchiveDirectory 为 ZIP 输出目录）
pwsh -File ./build.ps1
pwsh -File ./build.ps1 -Version 0.2.0 -TargetOS linux -OutputDirectory ./dist/release-linux -ArchiveDirectory ./dist

# 4. 发行包端到端验收（必填 -ArchivePath）
pwsh -File ./scripts/test-release.ps1 -ArchivePath ./dist/fishcome-0.1.1-windows.zip

# 5. 核心浏览器回归与压测（原生主线均使用 Playwright Chromium；旧 JS 栈脚本已归类为 LEGACY_BROWSER/BENCH_OR_HELPER，见 tasks/test-coverage-map.md）
node tests/browser-smoke.cjs
node tests/hot-update-launcher.cjs
node tests/browser-frame-rate.cjs
node tests/browser-webgl2.cjs
powershell -ExecutionPolicy Bypass -File ./scripts/lan-scale-verify.ps1 -Mode local
go test -bench=. -benchmem ./internal/sim/...

# 6. 当前本地统一验证入口（详见 SPEC-ci-verify-split.md）
npm run verify:quick
npm run verify:full
npm run verify:release

# 7. M3 影子回放（需传外部真实备份路径或使用仓库合成夹具）
go test -v ./internal/sim/... -run TestShadowReplay
```

M0 的 `baseline-route-b.mjs` 已退役，仅能在清理旧 JS 栈之前的代码版本中运行；当前验证入口见 [CI 验证分层规格](SPEC-ci-verify-split.md)。

---

## 4. Project Structure（目标目录结构）

```text
d:\Code\fishcome\
├── spec/
│   ├── capability-map.md           # 能力地图与单向依赖
│   └── SPEC-route-b-prime.md       # 本规格书
├── tasks/
│   ├── plan.md                     # 五阶段实施计划
│   └── todo.md                     # 细粒度可执行任务清单
├── launcher/                       # 入口、HTTP/WS 路由、托盘、热更新、预缓存便携包分发
│   ├── main.go / server.go / ws.go / migrate.go
│   ├── package.go                  # 只读预压缩模板 + zip.Writer.Copy 流式拼 join.json
│   ├── update*.go                  # www/release.sig 轻量验签、正式路径三段交接、事务落盘重试
│   ├── invite.go                   # 动态多网卡刷新 + 过滤虚拟网桥与 APIPA
│   └── desktop*.go
├── internal/                       # M2–M3 纯 Go 零 CGO 原生核心包
│   ├── crypto/                     # Raw 64B (r||s) P-256 验签、JWK→actorId、未压缩 JSON 归档 SHA-256
│   ├── store/                      # 带 commitSeq 的原子快照 + CRC32 追加 WAL + 原字节 .gz 冷归档段
│   ├── profile/                    # 目录文件锁、多租户隔离、流式 tide-backup-1、精简租约与 240h 恢复
│   ├── mesh/                       # 复用 TCP 39241 二进制帧流、度 6-8 去重弹网、拉取补缺与守护进程选主
│   └── sim/                        # M3 全栈 Go 101×1000 扁平 SoA 模拟内核、完整业务规则与 MergeWorld
├── www/                            # 薄前端视口与交互界面
│   ├── index.html / style.css / rules.js / update.js / release.sig
│   ├── app.js                      # 薄装配入口
│   ├── ui/                         # store / panels / viewport-controller / migrate
│   └── render/                     # index / view-adapter / glyph-atlas-rgba / webgl2-renderer / webgl2-3d / hit-grid / binary-feed
└── tests/                          # 前端契约/渲染单测、原生 E2E、基准与覆盖映射（详见 tasks/test-coverage-map.md）
```

---

## 5. 模块契约与分阶段规格（M0 → M4）

### M0：`update-runway`（先锁基线 + 升级铺路 + 止血）
1. **先冻结基线（Task 1，改动前即跑）**：建立 `tests/baseline-route-b.mjs`，支持 `--checkpoint=<真实备份.json>` 与确定性 5,006 鱼合成样本（快速模式默认 2,000 鱼），Node 与 Chromium 使用相同初始样本；记录参考提交 SHA、工作区是否有改动、单步耗时分布、跨整点、多字形 2D/3D（含彩色 Emoji）、CPU 软绘与 50 并发 `/download.zip` 内存峰值。其中 `encodeGzipOnly` 只测负载构造、编码和压缩，不含实际传输及存盘；`rafFrameIntervalMs` 只测相邻动画帧回调间隔，不代表合成器已呈现。未跨整点时该项记为 `null`。
2. **放宽热更新白名单 + 轻量 `www/release.sig` 单公钥验签**：
   - `launcher/update_package.go:105` 必选文件收敛为 `executableName()`, `www/index.html`, `www/app.js`, `www/rules.js`, `www/update.js`, `www/style.css`（不再硬校验 `network.js`/`storage.js`）。
   - `launcher/update_source.go` 与 `www/update.js` 默认锁定 GitHub 仓库为 `mumututu123/fishcome`（支持 `-ldflags -X main.releaseRepo=...` 覆盖，并通过 `/local/meta` 同步给前端，**显式豁免本地 `127.0.0.1` 环回测试源**）。
   - 发行签名固定落盘在 **`www/release.sig`**（对 `exe` 与排序后的 `www/*` 排除 `www/release.sig` 与 `join.json` 做 SHA-256 清单的 64 字节 Ed25519 签名）：构建时必须同时提供匹配的公私钥或均不提供；签名随 `www/*` 安装并带入同事 `/download.zip`。正式包解压验证时校验签名及实际文件，内嵌 `releasePubKey` 时强制更新验签（含同事局域网来源），开发构建无公钥时沿用原版本标记校验。签名密钥不进入无签名热更新测试。
3. **正式路径三段安全交接重启**（`launcher/update_install.go`, `launcher/main.go`）：
   - 阶段 1：临时 `.update-<hex>` 进程接管端口，等旧父进程退出，执行原地替换（Windows `os.Rename` 最多 5 次短退避总计 ≤1s，`.tx-pending.json` 写后 `Sync()`），**此时保留回滚目录且 `handoffReady` 保持 `false`**；
   - 阶段 2：安装日志从 `installing` 持久化为 `handoff`，记录临时进程 PID 和安装内容摘要，再释放监听端口，拉起正式路径程序并传 `--handoff-final --handoff-stage-pid=<pid> --handoff-nonce=<nonce>`（原样透传 `--port`/`--headless`/`--loopback` 与未来 `--data-dir`）；活跃交接期间重复启动不得清理事务或争抢端口；
   - 阶段 3：正式程序带 **8 秒端口重试**绑定端口、**跳过 `loadJoin(root, false)` 保持 `join.json` 字节 100% 不变**，持久化事务状态 `committed` 后才置 `handoffReady = true` 并确认接管，等待匹配的 `stage-pid` 退出（≤5s）后清理事务。正式接管失败先持久化 `rolling_back`，保留备份直到文件恢复完成，启动旧程序并在 8s 内确认旧版 `/health`；回滚或旧程序启动失败时，临时程序恢复监听并如实报告失败，不分发不完整包。启动恢复只清理已提交事务；非活跃、未提交的新事务必须回滚，旧 Go 日志按原有最后一次可执行文件替换语义兼容恢复。恢复若替换了运行中的可执行文件，则退出并重新启动恢复后的版本。
4. **`/download.zip` 零重压缩预缓存与并发清理**（`launcher/package.go`, `launcher/server.go`, `launcher/main.go`）：
   - 仅在 `app.update.available()` 且按需时构建只读内存预压缩模板（覆盖可执行文件含 Linux `0755` 权限与全部 `www/*`，版本变化即失效重建，失败不永久缓存错误）；每次请求新建 `zip.Writer`，通过标准库 `(*zip.Writer).Copy(f)` 零重压缩直拷模板条目，再写入本次 `join.json` 并关闭输出完整中央目录。
   - 并发信号量（上限 4，尊重 `r.Context().Done()` 提前取消）；**严禁改 `http.Server.WriteTimeout`**（防杀 SSE/`/ws`），仅在 `/download.zip` 路由使用 `http.NewResponseController(w).SetWriteDeadline(60s)`；`www/update.js` 兼容无 `Content-Length` 流式进度展示。
   - 去掉全局 `Connection: close`；每 30 秒清理断开后超宽限期的 `app.clients`，浏览器事件流断开后退避重注册；`build.ps1` 增加 `-s -w` 裁剪体积并在校验目录安全后清理 `dist/鱼来/www` 旧残留文件。
5. **前端 4 处精确止血**：
   - `www/network.js`：`seen` 改为双代 Map 轮换（保留完整 120s TTL，覆盖全部收发入口，O(1) 无全扫尖峰）；
   - `www/app.js` + `www/network.js`：全体活跃成员声明 `stableLeader: 1` 时只按稳定节点 ID 选主，否则继续使用旧版 `visible` 优先规则，混合版本选主一致；
   - `www/easter-eggs.js`：聊天回声改用直接坐标索引查表，零 `JSON.stringify`；
   - `www/renderer.js` + `www/fish-sprites.js`：同步改为按物理像素尺寸（`Math.round(size * dpr)`）生成精灵图并以逻辑宽高 `drawImage(..., dWidth, dHeight)` 绘制，修掉高分屏合批失效与缩放错位。

### M1：`webgl-viewport`（前端解耦 + 纯视图契约 + WebGL2 + 完整 CPU 兜底）
1. **建立脱离 `engine.js` 的纯渲染视图契约**（`www/render/view-adapter.js`）：所有 2D/3D 渲染器（含保留的 CPU 兜底）只消费纯视图快照/TypedArray，不再直接 `import engine.js` 或 `simulation-rows.js`，保证 M3 删除旧前端管道时 CPU 软件绘制完好无损。
2. **拆解 147KB `app.js` 与面板虚拟化**：拆为增量 `www/ui/store.js`、`www/ui/viewport-controller.js`（补 `pointercancel`/`lostpointercapture`、`ResizeObserver` 缓存、去画布上方 `backdrop-filter`）、虚拟化 `www/ui/panels.js`（我的鱼虚拟滚动+共享缩略图、聊天增量追加、鱼谱版本号判脏与裁剪），并同步更新 `tests/ui-contract.test.mjs` 与 `tests/browser-release.cjs` 扫描 `www/ui/*.js`。
3. **多页动态 RGBA 光栅字形图集**（`www/render/glyph-atlas-rgba.js`）：`2048×2048 RGBA8` 页（按 DPR 分档自适应槽位，最多动态扩至 8 页），由离屏 Canvas `fillText` 按需写入汉字、生僻扩展字、组合字符与完整彩色 Emoji；页满按本帧 epoch 回收非本帧槽位，极端单帧超限则先提交当前批次再重置页，零花屏且无复杂 LRU 链表。
4. **WebGL2 统一 2D/3D 管线 + 双 Canvas 完整 CPU 兜底**：
   - 2D 实例化渲染全部世界元素；3D 分两步构建：（a）静态顶点缓冲绘制 10 带透视海床网格 + ~580 块带光照多面体岩石 + 焦散/光柱/3 层水尘；（b）实例化绘制果冻拼豆（片元解析透光/高光/发光）、鱼体连桥、非果冻 3D 挤出文字、波浪摆动与减弱动态效果。
   - **6000×606 全景合影**（`1000 × 101 × 6`）统一走 CPU 离屏绘制（避开低配核显/SwiftShader `MAX_TEXTURE_SIZE = 4096` 限制），保证存档合影像素契约不变。
   - **双 Canvas / 重建切换**：WebGL2 画布与 CPU 2D/3D 画布互不复用同一 `<canvas>` 上下文；检测无 WebGL2 或 `webglcontextlost` 时销毁旧上下文并切换/重建 CPU Canvas（保留完整 2D 与 3D `Scene3D` 软件绘制），清晰接管 `render-owner.js` 生命周期与待处理点击。
   - **带版本校验的局部网格命中**：点击时按实际呈现画面版本 + 最近 4 帧插值位姿在视口局部网格命中，并校验目标实体仍存在且未换属。

### M2：`native-storage-net`（独立建成 Go 多租户持久化与 TCP 39241 底座，零过渡网桥）
1. **底层密码学与原始字节兼容包**（`internal/crypto/`）：在 M2 即完整实现 JWK→`actorId`、**64 字节 IEEE P1363 raw `(r||s)`** ECDSA P-256 验签（校验原始签名 JSON 字节）与**未压缩原始 JSON 字节 SHA-256** 归档哈希核验，确保迁移校验与历史备份 100% 闭环。
2. **事务一致的纯 Go 存储引擎**（`internal/store/`）：
   - 目录结构：`identity.json`、`known.json`、`histories/<cardId>.{json,webp}`、`archives/<sha256>.gz`（原字节透传绝不重编码）、`snapshot.bin` / `snapshot.prev.bin`（原子 `tmp → Sync → Rename`）、`wal-<gen>.log`。
   - **事务契约**：每个快照记录严格单调 `commitSeq`；后台压实期间新写落入下一代 WAL 不丢失；玩家资产变更（造鱼/造景/投食/聊天/归档/退网）走 50ms 组提交 `Sync()`，被动游动异步缓冲写；启动恢复能区分正常末尾残帧（安全截断）与中段损坏（报警并回退最近有效快照）。
3. **多租户 Profile 容器、目录锁与无痛身份恢复**（`internal/profile/`）：
   - 默认目录 `%LOCALAPPDATA%\Fishcome\profiles\<profileId>\`（Linux `$XDG_DATA_HOME/fishcome/profiles/<profileId>\`）；支持 `--data-dir` 显式覆盖，且非默认端口（`--port != 39241`）未指定 `--data-dir` 时按端口隔离临时子目录避免测试撞库；每个 Profile 目录加跨进程 OS 文件锁（`LockFileEx`/`flock`）。
   - **不打断新用户的身份恢复**：`localStorage` 为空时默认仍直接展示 `#nickInput` 建号（零破坏同机多配置与既有测试），仅当本机存在已有 Profile 目录时在弹窗内提供次要入口「恢复本机已有身份」。
   - **流式兼容既有 `tide-backup-1`**：Go 端流式编码/解码原版 JSON（含仅有身份无世界检查点的备份），30 天归档导出内存 < 16 MB，不发明第二套备份格式。
   - **精简租约与本地 `/ws`**：引入 `github.com/coder/websocket` 建 `/ws`（校验 `IsLoopback + Host + Origin`）；维护 `onlineLease`（同 `profileId` 活跃连接计数 + 5s 正常 / 20s 热更新宽限 + 休眠差值 `wallDelta - monoDelta > 90s` 或 `wallDelta > 90s` 防刷时长）与 `worldDeadline`（墙钟 240h 湮灭 + 磁盘只读 `prior-world.snap` 支撑跨刷新旧根复活）。
   - **幂等 IndexedDB 迁移接口**（`launcher/migrate.go`, `www/ui/migrate.js`）：覆盖分页检查点、`saveGeneration`、历史分支与全部引用归档；上传校验通过后 Go 原子提交并返回确认，原 IndexedDB 保留只读不删作为回退保险（在 M3 切流时由前端正式触发执行，避免 M2 提前切流产生双源分叉）。
4. **复用 TCP 39241 的弹性局域网网格**（`internal/mesh/`）：
   - 同端口 `39241` 通过 HTTP `Upgrade: fishcome-p2p/1` 建全双工长度前缀二进制流（`[u32 len][u8 kind][payload]`），零新防火墙端口；同步修复 `launcher/invite.go` 动态刷新活跃网卡并过滤虚拟网桥与 APIPA。
   - **YAGNI 协议选型**：首版做**度 6–8 弹性随机邻接网 + 带 120s TTL 的 O(1) 分代去重 + 缺失序号拉取补齐**（500 人每步 10–15 KB 实测单节点峰值 ~150 KB/s，天然 < 300 KB/s），不做复杂 Plumtree 剪枝状态机；守护进程级心跳选主（3–5s 故障接替）。M2 阶段以 500 进程压测与单元测试验收完毕，待 M3 模拟内核就绪后一体化上线。

### M3：`go-soa-engine`（全栈 Go 101×1000 SoA 引擎 + 分模块影子回放 + 一次性切流）
1. **精确 101×1000 网格与历史兼容数据结构**（`internal/sim/`）：
   - `WorldWidth = 1000`, `WorldDepth = 101`（`y ∈ [0, 100]`，含 `y = 100` 纪念碑行），`GridCells = 101000`，`FoodBits [1579]uint64`，`GridOwner [101000]uint16` + 哨兵 `0xFFFF` 指向稀疏 `Overlaps` 表承载历史/合流重叠鱼，另留冷分支承载旧存档小数坐标（如 `x += 0.25`）。
   - `internal/sim/hash.go` 严格按 **UTF-16 码点（含未配对代理项）** 复刻 `www/world-hash.js` 的 FNV-1a；聊天拆字使用 `github.com/rivo/uniseg` 做 UAX #29 字素簇切分，100% 保护组合字与彩色 Emoji。
2. **完整覆盖全部既有玩法（不得遗漏）**：
   - 创世初始鱼与海洋内置账号（`genesis.js`）、造景移动/旋转/缩放/改字/删除及费用碰撞、进食与 60 分钟冷却、饥饿/抑郁掉块、公母繁殖与多代鱼谱/祖传字、精准运动量口径（转头/碰壁/合流纠偏不计）、海草/生态调节/气泡、食肉鱼/火山岩石、熟鱼/重逢/常去造景/六大彩蛋/八种随机事件/三大异象（明确离线不补演规则）、推广奖励、P-256 账本、聊天沉积与完整业务级 `MergeWorld`（含满海保留作品等待空位）。
3. **两步分离验证（消灭自相矛盾）**：
   - **Step A（逐块等价影子回放）**：每个子系统完成后立刻跑对应影子测试，先匹配原 JS 排序与规则，用真实 5,006 鱼备份（外部路径）+ 合成夹具核对 **0 差异**；
   - **Step B（独立规则升级）**：确认等价后，升级 `WORLD_RULES`（如新增 `"transport": 2` 标明 TCP 原生协议不与老 WebRTC 混连，触发老客户端清晰更新提示）并单独验收少量明确修复的缺陷（普通饥饿解除繁殖、抑郁离世原因、过期食物有界 BFS、UTF-8 排序）。
4. **一体化切流、前端只读查询契约与清理**：
   - 经 `/ws` 一次性完成模拟+存储+网络同步切流；同步提供本地轻量只读接口支撑 60fps 投放预览、观察面板、鱼谱、归档查看器、诊断扫描修复与测试用 `window.tide` 契约。
   - 清理旧前端模拟/复制/锁步/分页管道与 `native/*.c` / `scripts/build-swimming.mjs`；**保留 2 个 ~30 B 空注释占位文件（`www/network.js`、`www/storage.js`）**，确保 `.github/actions/verify-package/action.yml` 中的 Windows 旧版 C# 启动器直升验收测试（`tests/hot-update-legacy-windows.cjs`）保持 100% 绿灯，零破环现网升级链。

### M4：`lan-rollout`（真实办公内网分级验收）
- 50 → 200 → 500 人真实办公内网分级压测（跨 VLAN/Wi-Fi、低配核显与无 GPU 机、Chrome/Edge/Firefox 混连、批量下线、长时分区合流与独立世界合流），按实测数据决定是否补充播树剪枝或视口分区推流，收口 `README.md` 与 `鱼来世界开发规格.md`。

---

## 6. Code Style（代码风格与约定）

### Go 原生网格与码点哈希示例（零堆分配、精确 101 行、兼容旧码点哈希）

```go
// internal/sim/grid.go
const (
	WorldWidth    = 1000
	WorldDepth    = 101 // y in [0, 100], 含海底与纪念碑底行 y=100
	GridCells     = WorldWidth * WorldDepth
	FoodBitWords  = (GridCells + 63) / 64 // 1579
	OwnerEmpty    = uint16(0)
	OwnerOverlap  = uint16(0xFFFF) // 稀疏重叠哨兵，查 Overlaps[cellIdx]
)

func wrapX(x int) int {
	x %= WorldWidth
	if x < 0 {
		x += WorldWidth
	}
	return x
}

func cellIdx(x, y int) int { return y*WorldWidth + wrapX(x) }
```

```go
// internal/sim/hash.go — 严格复刻 www/world-hash.js 的 UTF-16 码点 FNV-1a
func WorldHashUTF16(u16 []uint16, seed uint32) uint32 {
	if seed == 0 {
		seed = 2166136261
	}
	for i := 0; i < len(u16); i++ {
		cp := uint32(u16[i])
		if cp >= 0xD800 && cp <= 0xDBFF && i+1 < len(u16) {
			lo := uint32(u16[i+1])
			if lo >= 0xDC00 && lo <= 0xDFFF {
				cp = 0x10000 + ((cp-0xD800)<<10 | (lo - 0xDC00))
				i++
			}
		}
		seed = (seed ^ cp) * 16777619
	}
	return seed
}
```

### 前端 ES Modules（显式生命周期 + 双 Canvas 安全回退）
- WebGL2 与 CPU 2D/3D 严格隔离 `<canvas>` 上下文；所有模块暴露 `dispose()` 清理纹理、定时器、Worker 与监听器。

---

## 7. Testing Strategy（分层测试与旧测试迁移映射）

| 测试层级 | 执行命令 / 平台 | 覆盖重点 |
| --- | --- | --- |
| **Go 单元与基准测试** | 本地 Windows：`go test -cover ./...`；Linux CI：`CGO_ENABLED=1 go test -race ./...` | 热更新三段交接、`www/release.sig`、`zip.Writer.Copy`、raw P-256 与未压缩归档哈希、WAL 断电恢复、目录文件锁、500 进程网络与全部 SoA 规则（`0 allocs/op`） |
| **逐块影子回放** | `go test -v ./internal/sim/... -run TestShadowReplay` | 随 Task 19–22 同步运行，外部真实 5,006 鱼备份 + 合成夹具逐帧 0 差异核对 |
| **前端与三浏览器 E2E** | `npm test` + Playwright Chromium/Firefox（Windows 另跑既有 Edge 用例） | 2D/3D WebGL2、彩色 Emoji/组合字、6000×606 合影、双 Canvas CPU 软绘降级、帧率滑杆、多标签与画板 |
| **旧测试平滑迁移映射** | 在 M1（`ui-contract`, `browser-frame-rate`, `browser-bead-sea-3d`）与 M3（`browser-save`, `browser-lifecycle`, `hot-update`, `npm test`）明确建立新旧测试覆盖映射表 | 严禁直接删掉失效测试而丢失原覆盖点；每删一个旧 JS 模块单测，必须对应到 Go 单元测试或原生 E2E 用例 |

---

## 8. Boundaries（三层开发边界）

- **Always**：严守 YAGNI；改动前后以统一基线脚本对比四段性能；每个阶段过门禁再推进；保留完整 CPU 2D/3D 软绘、彩色 Emoji、既有备份兼容与旧 C# 热更新兼容。
- **Ask First**：正式发版切换 `WORLD_RULES` 破坏现网联机兼容的窗口；在 GitHub Actions 配置 `RELEASE_SIGNING_KEY` Secret；修改默认用户数据目录路径；最终下线旧 C# 启动器直升兼容。
- **Never**：提交私钥进仓库；在发行构建中引入 CGO；修改 `http.Server.WriteTimeout` 导致长连接被误杀；在未校验迁移提交前删除用户旧 IndexedDB 数据；用局部内核提速掩盖四段真实耗时。

---

## 9. Success Criteria（最终整体验收标准）

- [x] **M0 通过**：基线脚本固化完成；`www/release.sig` 贯通 GitHub 与同事更新；正式路径三段交接与 `join.json` 保护通过；50 并发 `/download.zip` 峰值内存 <100MB；高分屏 2D 合批与前端 4 处止血全绿。
- [x] **M1 通过**：`app.js` 拆解且渲染视图脱离 `engine.js`；WebGL2 2D/3D 在 5,006 鱼 1080p 单帧 <2ms；彩色 Emoji、生僻字与 6000×606 合影完整；双 Canvas CPU 2D/3D 回退通过 Chromium/Edge 验收（无界面 Firefox 153 SWGL 限制记入实体机补测）。
- [x] **M2 通过**：`internal/{crypto,store,profile,mesh}` 独立交付通过 Go 单测与远端 Linux `-race`；WAL 断电恢复、目录锁、流式 `tide-backup-1`、幂等 IDB 迁移工具与 500 进程网络压测（<300KB/s、切主 <5s、p99 <150ms）全绿。
- [x] **M3 通过**：101×1000 Go SoA 引擎 5,006 鱼单步中位 <1.5ms / P99 <3ms；逐块影子回放 0 差异；一体化 `/ws` 切流、前端只读契约、旧管道清理（保留 31 B×2 占位文件保 C# 直升 CI 全绿）与远端双平台 CI 全部通过。
- [ ] **M4 通过**：本机 50→200→500 分级压测、多进程集群故障切主验收与产品文档同步已完成；待真实企业办公内网多机现场试跑。

---

## 10. Out of Scope / Deferred（明确排除项 — V2 备选池，严守 YAGNI）

1. **WebGPU 第二套 GPU 后端**：WebGL2 已满足三端浏览器 5,000 鱼 <2ms，不维护双 GPU 后端。
2. **UDP 组播 / QUIC / Plumtree 双层播树剪枝**：首版只做 TCP 39241 + 度 6–8 去重拉补网；仅当 M4 真机 500 人实测带宽超标时再按需加剪枝。
3. **Raft 共识委员会 / 全员硬锁步 / 拜占庭防作弊**：与分区演化、独立世界合流及内网信任假设冲突。
4. **内网传输 mTLS / 逐包加密 / 本地 Cookie 吊销 / PKI 轮换**：受信任内网过度设计。
5. **全新用户备份文件格式**：直接流式兼容既有 `tide-backup-1`。
6. **SQLite/CGO 驱动与纯 Rust 重写**：全栈 Go 标准库与扁平 SoA 已满足零 CGO、低体积与 <1.5ms 单步目标。
7. **同时维护最小堆与时间轮两套调度器**：先沿用已有周期时钟 + 按需到期索引，按实测热点局部优化。
8. **企业代码签名证书（EV/OV）采购与 `trainer/` 模型接入**：外部采购与独立实验线，不在本规格范围内。
