# Spec: 鱼来 PR 门禁与本地／发版验证分层优化 — V1

> **基线提交**：`f1f3bff2ad43f1a293839d1c38368005cdd3bcc5`
> **前置依据**：4 路 Swarm 实测审计 + Codex CLI 两轮独立只读复核（所有 Blocker 与歧义已闭环）。

---

## Objective

在不牺牲任何真实回归覆盖、不放宽现有机械契约（`tests/ui-contract.test.mjs`、`tests/build-safety.test.mjs`）、且严格遵循 YAGNI 的前提下，将「鱼来（Fishcome）」的验证体系清晰拆分为三层，解决当前 PR 门禁耗时 **17–19 分钟**、Windows 软绘偶发 30 秒点击超时、纯文档提交白跑全量双平台打包，以及正式发版 [release.yml](file:///d:/Code/fishcome/.github/workflows/release.yml) 漏跑 9 组浏览器 E2E 与 Linux 非竞态 200/500 节点规模测试的问题：

1. **PR 快检（`check.yml`）**：区分「明确白名单纯文档」与「其他全部变更」；代码 PR 保留 **Linux + Windows 双平台确定性功能回归、Linux `CGO_ENABLED=1 go test -race` 竞态检测、以及打包与热更新验收**，通过缩减重型压测循环规模、单任务内预编译复用启动器与帧率去抖缩短反馈时长（优化目标：代码 PR 压至 4–6 分钟区间，纯文档 PR < 30 秒，以实施后冷/暖缓存实测为准）。
2. **正式发版门禁（`release.yml`）**：对原生引擎新版本（`release_profile == "native"`）强制执行双平台全量非 `-short` Go（含 Linux 非竞态 `TestMeshScale(200|500)`）、全套 10 组双平台浏览器 E2E、打包与热更新验收（严格保持 `master` 当前的 `require-signing: 'false'` 可选签名与严格 opt-in 守卫契约，见 `tests/build-safety.test.mjs:53-78`），并完整兼容历史 C# 标签（`v0.1.x`、`v0.2.0`–`v0.2.3`）与历史 Go 标签（`v0.2.4`–`v0.2.10`）重发。
3. **本地与手动深检（`scripts/verify.mjs` + `deep-check.yml`）**：为开发者与 AI 提供 3 个语义独立、无套娃矛盾的本地命令（`verify:quick`、`verify:full`、`verify:release`），并补充一条仅手动触发（`workflow_dispatch`）的远端全量深检工作流（含显式安装且强制通过的 Linux Firefox 冒烟）。

### 已确认假设（Assumptions）
1. 第一版代码 PR **继续保留 Linux + Windows 双平台全功能验证与现有打包/热更新验证**，不按目录跳过 Windows 或拆分多桶路径过滤。
2. 发行构建始终强制 `CGO_ENABLED=0`；Linux 竞态检测（`CGO_ENABLED=1`）仅用于测试进程，绝不污染发行二进制。
3. 远端分支保护尚未配置必填检查；上线本 Spec 后若启用分支保护，只需将单一聚合门禁 **`PR Gate`** 设为必填状态检查。
4. 本地真机硬件渲染性能、企业内网 50→200→500 跨网段验收、私有冻结影子流（`FISHCOME_SHADOW_CHECKPOINT`）与桌面托盘体验继续由本地与现场执行，不在 2 核无显卡 CI 中强行模拟。

---

## Tech Stack

- **后端与工具链**：Go `1.25+`（CI 为 Go `1.25.0`，发行构建强制 `CGO_ENABLED=0`，Linux 竞态测试 `CGO_ENABLED=1`）、PowerShell（Windows `powershell.exe` / 跨平台 `pwsh`）。
- **前端与测试**：Node.js `22+`（原生 `node --test`，零新增测试框架依赖）、Playwright Chromium（`package-lock.json` 锁定版本）。
- **CI / CD**：GitHub Actions（`ubuntu-latest`、`windows-latest`），`actions/checkout@v6`、`actions/setup-node@v6`、`actions/setup-go@v6`、`actions/upload-artifact@v6`、`actions/download-artifact@v7`。

---

## Commands

### 1. 本地分层验证命令（`package.json` + 现有独立脚本）

```powershell
# 原有前端单测保持不变（31 文件 / 267 用例，~4s）
npm test

# [独立快检] 前端单测 + 进程清理单测 + 发版选择单测 + 打包验签单测 + Go -short（无 -p 1）
npm run verify:quick

# [独立全量功能与 Go 重测] 前端/脚本单测 + 完整 Go 全量测试（-p 1 -count=1，含 30 天生态、200/500 组网、严格延迟、可选 FISHCOME_SHADOW_CHECKPOINT）+ 单次预编译启动器跑全部功能模式浏览器 E2E
npm run verify:full
# 可选附加完整 416 帧 WebGL2 渲染采样（输出真实 GL_RENDERER / submitMs / finishWaitMs）与 1,000 鱼容量测试：
npm run verify:full -- --perf

# [独立本机打包与热更新验收] 本机全新 ./build.ps1 + ./scripts/test-release.ps1 + 3 组热更新（Win 含 C# 直升）
# 注：仅验证当前操作系统打包与升级，不替代 verify:full 的 Go/前端单测；跨平台交叉构建请直接运行 ./build.ps1 -TargetOS linux（不可在本机跨系统运行 test-release.ps1）
npm run verify:release

# [现有独立集群混沌与现场内网脚本，保持原参数契约]
powershell -ExecutionPolicy Bypass -File ./scripts/lan-scale-verify.ps1 -Mode local -ArchivePath ./dist/fishcome-0.1.1-windows.zip
powershell -ExecutionPolicy Bypass -File ./scripts/lan-scale-verify.ps1 -Mode lan -Peers http://10.x.x.1:39241,http://10.x.x.2:39241
```

### 2. CI 执行命令

```bash
# PR 快检 — Linux
CGO_ENABLED=1 go test -race -short -timeout 10m ./...
go -C scripts/packaging test ./...
node tests/browser-webgl2.cjs --mode=functional
node tests/browser-fish-capacity.cjs 120 5

# PR 快检 — Windows（-short 模式去除 -p 1 实现包级并行）
go test -short -timeout 10m ./...
go -C scripts/packaging test ./...

# 正式发版 / 手动深检 — Linux 全量（含非竞态 200/500 节点规模测试）
CGO_ENABLED=1 go test -race -timeout 20m ./...
CGO_ENABLED=0 go test -count=1 ./internal/mesh -run "^TestMeshScale(200|500)$"
go -C scripts/packaging test ./...

# 正式发版 / 手动深检 — Windows 全量
go test -p 1 -count=1 -timeout 20m ./...
go -C scripts/packaging test ./...
```

---

## Project Structure

仅改动以下明确范围，**不在 `tests/` 新增文件**（保持 `tasks/test-coverage-map.md` 1:1 盘点零额外维护成本；唯一新增调度脚本放 `scripts/`）：

```text
.github/
├── workflows/
│   ├── check.yml                       # 改造：concurrency + changes(2分类) + 双平台短测试 + PR Gate
│   ├── release.yml                     # 改造：resolve 增 release_profile + 并行 go-test-full/package-verify/browser-e2e-full + 强门禁 publish
│   └── deep-check.yml                  # 新增：仅 workflow_dispatch 的双平台全量深检（含强制 Linux Firefox 冒烟）
└── actions/
    └── verify-package/action.yml       # 改造：支持跳过已拆分到并行 Job 的单测步骤，同时完整保留 tests/build-safety.test.mjs 正则边界

scripts/
├── verify.mjs                          # 新增：~120 行零依赖跨平台本地调度（quick / full / release）
└── resolve-release.ps1                 # 改造（或由 release.yml resolve 步计算）：明确输出 release_profile (legacy-csharp / legacy-go / native)

internal/
├── sim/
│   ├── shadow_test.go                  # 改造：TestShadowReplay100Steps5006 与 TestEcology30DayStress 支持 testing.Short()
│   ├── delta_test.go                   # 改造：TestStepDelta5006SizeAndLatency / TestPoseFrame / TestPlacementSnapshot5006Latency 支持 -short 与 !raceEnabled
│   ├── life_events_test.go             # 改造：TestFullStep5000Latency 支持 -short（含 -cover 子进程保护）
│   ├── life_review_test.go             # 改造：TestReviewFinishedLegendCost 补 !raceEnabled；TestReviewMassStarvation -short 仍保持 > StoryLimit(512)
│   ├── ecology_test.go                 # 改造：TestSeaweedOfflineSettle -short 跳过墙钟门槛
│   └── merge_test.go                   # 改造：TestMergeScale 参数化 half=250 推导 ID/总数，保留全部合流/债务断言
├── profile/
│   ├── manager_test.go                 # 改造：TestStreamingLargeBackup -short 缩量校验（完整模式 32 MiB + 1ms measureHeap 不变）
│   └── runtime_test.go                 # 改造：TestRuntimeReferralRewardEndToEnd 独立子测试加 t.Parallel()（保持生产 50ms WAL）
└── mesh/
    └── scale_test.go                   # 改造：TestMeshScale200 / TestMeshScale500 增加 testing.Short() 跳过

launcher/
└── server_test.go                      # 改造：TestDownloadConcurrency 与 TestDownloadConcurrencySubprocessPeakMemory 支持 -short 缩量（保留真子进程 ZIP/CRC 校验）

tests/
├── browser-webgl2.cjs                  # 改造：支持 --mode=functional（保留全功能断言与独立采样窗口）+ TIDE_TEST_LAUNCHER 复用 + 输出 GL_RENDERER
├── browser-frame-rate.cjs              # 改造：software3dCI 用 800x600 视口 + 真滑块 #frameRateSlider 选 6fps，保留 2D/3D×WebGL2/CPU 后台恢复
├── browser-migrate-native.cjs          # 改造：支持 TIDE_TEST_LAUNCHER 复用 + 移除覆盖 GOCACHE 的冷编译逻辑
├── browser-creator-beads.cjs           # 改造：默认使用 Playwright Chromium（支持 TIDE_TEST_MODULES / TIDE_TEST_BROWSER），接入 PR/全量回归
├── browser-smoke.cjs                   # 改造：新增 TIDE_REQUIRE_FIREFOX=1 强制断言 Firefox passed（不得静默 not installed）
├── native-browser.cjs                  # 改造：支持 TIDE_TEST_LAUNCHER 复用 + 按发送页 WeakMap 限流 chat() 冷却
├── release-workflow.ps1                # 改造：补充 release_profile 历史标签分类、PR 纯文档分类与 PR Gate 汇总判定自动化反例测试
└── build-safety.test.mjs               # 同步校验：确保重构后的 release.yml / verify-package 门禁与签名校验更严不松

package.json                            # 新增 verify:quick / verify:full / verify:release 3 条脚本
README.md / spec/SPEC-route-b-prime.md / tasks/test-coverage-map.md  # 同步文档说明
```

---

## Detailed Specification（核心模块契约）

### 1. 浏览器 E2E 提速与去抖契约

1. **`tests/browser-webgl2.cjs`（`--mode=functional` vs 默认全量）**：
   - 命令行支持 `--mode=functional`（无参数或 `--mode=full` 运行完整全量）。
   - **独立采样窗口与通用百分位（解决固定下标空数组风险）**：
     - 静态 2D 3 组 `[dpr, scale]`（`[1.5, 1]`、`[1.5, .4]`、`[2, .4]`）循环（`:533-558`）：功能模式设 `totalFrames = 4, warmup = 1`（产出 3 个有效样本），统一用 `summarize()` 计算百分位（淘汰硬编码 `samples[24]`/`samples[47]`）；保留 `noError(r.gl)` 与确定性 `maxDrawCalls <= 8` 断言；仅跳过 `staticP50BudgetMs`/`staticP95BudgetMs` 墙钟断言。
     - 3D 1080p 插值循环（`:630-655`）：功能模式设 `totalFrames = 4, warmup = 1`，保留 `noError(r.gl)`、`r.scene3d?.terrainBuildCount === 1`，仅跳过墙钟断言。
     - 动态历史回放循环（`:660-733`，`dpr = 1.5` 与 `2`）：功能模式设 `steadyTotal = 4, steadyWarmup = 1`（3 个有效插值帧）与 `liveTotal = 3`（3 个连续版本重建步），完整保留全部 6 项确定性断言（`swims.size > 0`、`oldPose !== newPose`、每步 `previousStatics !== snapshot.fishGlyphPalette`、`liveSwimmers.some(c => c > 0)`、`fishCount === 5006`、`noError(r.gl)`）。
   - 两种模式均输出每个渲染阶段实际的 `GL_RENDERER`（标明是否 SwiftShader 软件渲染）、`submitMs`、`finishWaitMs` 与观测帧率，绝不将 `submitMs` 混称为真实屏幕帧时。
   - 完整保留 `verifyApp(browser)` 与全部 9 项独立功能子测试。

2. **`tests/browser-frame-rate.cjs`（Windows 软绘去抖）**：
   - 在 `software3dCI`（`Boolean(process.env.CI) && relief`）条件下：
     - 将页面视口设为 `800×600`（减少 53% 软绘像素填充，不影响控件布局验证——桌面与手机控件校验在 `2fps` 独立执行）；
     - 新增辅助函数 `setRateBySlider(page, fps)`：点击 `#frameRateButton` 展开面板，通过操作**真实滑块 `#frameRateSlider`** 设定 `6`（不新增任何产品快捷档位、不绕过真实 UI 点击），核对 `#frameRateValue` 读数为 `6` 后按 `Escape` 收起；
     - `measure(page, 6, { software3dCI: true })` 采用 `2000ms` 采样窗口（6fps 理论产出 ~12 帧，确保安全满足 `frames.length >= 4`、`minCadence = 2.5`、`maxCadence = 6 * 38 / 30 = 7.6`、`anyInterpolated === true`）；
     - 完整保留 `webgl2 2D`、`webgl2 3D`、`cpu 2D`、`cpu 3D` 四种组合的后台标签页切换与恢复测试。

3. **`tests/browser-fish-capacity.cjs`**：
   - 复用现有参数接口 `node tests/browser-fish-capacity.cjs <count> <duration>`（`duration >= 5`）：PR 快检执行 `node tests/browser-fish-capacity.cjs 120 5`（保留全部签名导入、诊断、投喂扣费、拖拽缩放几何断言与 `/ws` 位姿流）；全量/发版执行 `1000 10`。

4. **同任务单次编译启动器与基础提速**：
   - `tests/native-browser.cjs`、`tests/browser-migrate-native.cjs`、`tests/browser-webgl2.cjs` 统一支持 `process.env.TIDE_TEST_LAUNCHER`：若该路径存在则复制到各自临时运行目录（保持目录隔离），未设置时回退原 `go build ./launcher`。
   - `tests/browser-migrate-native.cjs:26-27` 删除覆盖 `GOCACHE` 的语句，直接继承环境默认 Go 缓存。
   - `tests/native-browser.cjs:86-92` 用 `WeakMap` 按 `from` 页面记录上次发言时间，仅同页间隔 `< 1550ms` 时补睡。
   - `tests/browser-creator-beads.cjs` 改为默认启动 Playwright Chromium（支持 `TIDE_TEST_MODULES` 与 `TIDE_TEST_BROWSER` 覆盖 Edge），纳入 PR 与发版浏览器回归。
   - `tests/browser-smoke.cjs:114-120` 增加 `process.env.TIDE_REQUIRE_FIREFOX === '1'` 检查：启用时必须找到 Firefox 可执行文件并断言最终结果含 `passed`（不得静默输出 `not installed` 放行）。

---

### 2. Go 测试分级契约（15 处精准规则，全部保留原函数名）

| 测试函数（`file:line`） | `-short` 行为（保留确定性断言） | 全量（非 `-short`）行为 |
| --- | --- | --- |
| `sim.TestShadowReplay100Steps5006`（`shadow_test.go:271`） | 仅当 `FISHCOME_SHADOW_CHECKPOINT == ""` 时生效：完整跑完 `"full"` 全部 100 步（含第 50 步合流与归档餐史），进入 `"5006"` 后校验前 **10 步**并立即退出外层解码循环（校验 `counts["full"] == 100 && counts["5006"] == 10`，跳过本分支 `io.EOF` 检查）；跳过 `-cover=false` 子进程重跑与 `-latency` 子测试。若设置了 `FISHCOME_SHADOW_CHECKPOINT`，无视 `-short` 完整回放至 `io.EOF`。 | 100% 保持原样：消费至 `io.EOF`、`full/5006/(checkpoint)` 各 100 步、保留 `-cover=false` 子进程与非竞态延迟门禁。 |
| `sim.TestStepDelta5006SizeAndLatency`（`delta_test.go:12`） | **保持 5,006 鱼与 `len(packed) <= 15000` 确定性体积断言不变**，仅预热步数 `20 → 2`（本测试无墙钟失败阈值）。 | 20 步预热 + 5,006 鱼 `<= 15 KB` 断言。 |
| `sim.TestFullStep5000Latency`（`life_events_test.go:171`） | 跳过 `-cover=false` 子进程重跑（`:175`）；在 `realisticWorld5000()` 上运行 `2` 预热 + `2` 步（覆盖竞态/无崩溃），跳过墙钟 `median/p99` 门槛。 | 保持原样（含 `-cover=false` 子进程与严格本地 `1.5ms/3ms`、CI `5ms/10ms` 门槛）。 |
| `sim.TestEcology30DayStress`（`shadow_test.go:393`） | 运行 **72 小时（3 天）+ 3 次 GC** 基础日循环冒烟（明确声明：30 天累计均衡校验延后至全量/发版/本地）。 | 720 小时（30 天）+ 30 次 GC 与堆增长门槛。 |
| `sim.TestMergeScale`（`merge_test.go:48`） | `half = 250`（推导 `b.Ops["fish-00250"]`、`wantFish = 500`、`wantCells = 1004`），完整保留冲突修复、`WaterAt`、亲本来源、`-10` 债务与二次合流幂等断言。 | `half = 2500`（5,000 鱼、10,004 字符）。 |
| `sim.TestPoseFrame`（`delta_test.go:90`） | 1 轮 5,006 鱼编码与二进制字段解析校验（原 400 轮），跳过 `< 1ms` 墙钟断言。 | 400 轮 + 非竞态 `< 1ms` 墙钟断言。 |
| `sim.TestPlacementSnapshot5006Latency`（`delta_test.go:219`） | 缩为 `100` 次投放校验，跳过 `mean >= 16.67ms`；**全量模式同步补上 `!raceEnabled` 守卫**。 | 5,000 次校验 + `!raceEnabled` 帧预算断言。 |
| `sim.TestReviewFinishedLegendCost`（`life_review_test.go:61`） | 缩为 `5,000` 归档字符 + `5` 步，保留历史烧毁重放断言，跳过 `avg >= 2ms`；**全量模式同步补上 `!raceEnabled` 守卫**。 | 200,000 归档字符 + 100 步 + `!raceEnabled` `< 2ms/step` 断言。 |
| `sim.TestReviewMassStarvation`（`life_review_test.go:121`） | 缩为 **`n = 600`（严格大于 `StoryLimit = 512`）** 与 `2,000` 归档字符，确保触发 512 条故事淘汰与全部逐鱼掉字断言；跳过 `elapsed >= 15ms`。 | `n = 1500` + `20,000` 归档字符 + `!raceEnabled` `< 15ms` 断言。 |
| `sim.TestSeaweedOfflineSettle`（`ecology_test.go:206`） | 保留全部 200h 离线枯萎逻辑，跳过 `elapsed >= 15ms`。 | 保留 `!raceEnabled` `< 15ms` 断言。 |
| `profile.TestStreamingLargeBackup`（`manager_test.go:409`） | `4 × 128 KiB`（独立短模式体积下限 `>= 512 KiB`），完整跑流式 `ImportBackup`（归档在前）→ `ExportBackup` → `ImportBackup` 与字节一致校验，跳过 `measureHeap`。 | **保持原样**：`64 × 512 KiB`（`>= 32 MiB`）+ `1ms` 采样 `measureHeap` `< 16 MiB` 门槛。 |
| `profile.TestRuntimeReferralRewardEndToEnd`（`runtime_test.go:1027`） | 8 个独立子测试加 `t.Parallel()`；**保持生产默认 50ms WAL 窗口不变**。 | 同等受益。 |
| `mesh.TestMeshScale200` / `TestMeshScale500`（`scale_test.go:24,31`） | `if raceEnabled || testing.Short() { t.Skip(...) }`（PR 由 `TestMeshScale50` + 20 节点真 TCP 故障切主 + 裂脑自愈覆盖）。 | 非竞态全量运行（Linux 发版/深检另起 `CGO_ENABLED=0` 步骤强制跑通）。 |
| `launcher.TestDownloadConcurrency`（`server_test.go:63`） | `8` 并发 × `256 KiB`（保留单模板构建、独立 `join.json`、完整 CRC 与竞态校验，跳过 `5ms` 堆轮询）。 | `50` 并发 × `4 MiB` + `< 100 MiB` 堆峰值断言。 |
| `launcher.TestDownloadConcurrencySubprocessPeakMemory`（`server_test.go:212`） | **不跳过**：保留真 `go build` + 真子进程启动 + 健康检查 + **`4` 并发下载与完整 ZIP/权限/CRC 校验**，仅跳过 `50` 并发与 OS 内存峰值门槛（Win `PeakWorkingSet64` / Linux `VmHWM`）。 | `50` 并发 + `< 100 MB` OS 内存峰值门槛。 |

---

### 3. GitHub Actions 工作流契约

#### A. `.github/workflows/check.yml`（PR 快检）
- **触发与并发**：`on: { pull_request: {} }`（预留后续启用合并队列时加 `merge_group:`）；顶层 `concurrency: { group: "${{ github.workflow }}-${{ github.event.pull_request.number || github.ref }}", cancel-in-progress: "${{ github.event_name == 'pull_request' }}" }`。
- **权限**：顶层 `contents: read`；仅 `changes` Job 额外声明 `pull-requests: read`。
- **`changes` Job（安全纯文档判定，fail-closed）**：
  - 分页调用 GitHub PR Files API，**强制校验三项前提**：① `head.sha == github.event.pull_request.head.sha` 且 `base.sha == github.event.pull_request.base.sha`；② `pull_request.changed_files <= 3000`；③ 实际拉回的文件数 `== pull_request.changed_files`；任何接口报错或前提不满足均输出 `mode=code`。
  - 仅当**全部变更文件路径**均命中**明确纯文档白名单**（`README.md`、`验证记录.md`、`游戏简介.md`、`热更新设计.md`、`稀有异象设计.md`、`鱼来世界开发规格.md`、`SPEC-sea-frame-rate.md`、`spec/*.md`、`tasks/plan.md`、`tasks/todo.md` — **显式排除 `tasks/test-coverage-map.md`、`tasks/baseline-*.json` 及一切代码/配置/测试文件**）且**无删除/重命名 `README.md` 或 `验证记录.md`**（`build.ps1:127-128` 依赖）时，才输出 `mode=pure_docs`；否则一律输出 `mode=code`。
  - `mode=pure_docs` 时仍校验磁盘上 `README.md` 与 `验证记录.md` 存在且非空。
- **`release-selection`（`if: needs.changes.outputs.mode == 'code'`）**：运行 `./tests/release-workflow.ps1`。
- **`verify`（`matrix.target: [windows, linux]`，`if: needs.changes.outputs.mode == 'code'`，`timeout-minutes: 20`）**：
  - 单次浅克隆（`fetch-depth: 1`）；仅 Windows 在运行 `hot-update-legacy-windows.cjs` 前按需 `git fetch --no-tags --depth=1 origin 7d6e2916dcec49d37824004592b777eaec55cdb5`。
  - 先跑 `npm test`、`node --test tests/release-cleanup.test.cjs`、Go `-short`（Linux `CGO_ENABLED=1 go test -race -short -timeout 10m ./...` / Windows `go test -short -timeout 10m ./...`）与 `scripts/packaging`，再执行打包验收（`build.ps1` + `test-release.ps1` + 3 组热更新）；
  - 同 Job 内预编译一次 `CGO_ENABLED=0` 启动器并导出 `TIDE_TEST_LAUNCHER`，顺序执行全部 10 组功能浏览器脚本（`browser-migrate-native`、`browser-save`、`browser-frame-rate`、`browser-webgl2 --mode=functional`、`browser-diagnostics`、`browser-startup-reconnect`、`browser-archive-continuity`、`browser-fish-capacity 120 5`、`browser-creator-beads`、`browser-smoke` [`TIDE_SKIP_FIREFOX=1`]）。
- **`PR Gate`（`if: always()`，`needs: [changes, release-selection, verify]`）**：
  - 唯一推荐的分支保护必填检查。
  - 精确比对预期与实际结果：
    - `changes.result != 'success'` 或 `mode` 非 `pure_docs`/`code` → **FAIL**；
    - `mode == 'pure_docs'`：`release-selection` 与 `verify` 须为 `skipped` → **PASS**（若非 `skipped` 且非 `success` 则 **FAIL**）；
    - `mode == 'code'`：`release-selection.result == 'success'` **且** `verify.result == 'success'`（矩阵任一平台 `failure`/`cancelled`/`skipped` 均导致 `needs.verify.result != 'success'`）→ **PASS**，否则 **FAIL**。

#### B. `.github/workflows/release.yml`（正式发版全量门禁）
- **保留 `tools/` 与 `source/` 双检出及 `v*`/`V*` 触发逻辑**。
- **`resolve` Job 新增 `release_profile` 输出**（在检出 `commit` 后判定）：
  - `legacy-csharp`：`!go.mod && launcher/Program.cs`（仅 Windows `package-verify`，透传 `release-profile: legacy-csharp`，`require-signing: false`）；
  - `legacy-go`：`go.mod` 存在且 `internal/sim/grid.go` 不存在（如 `v0.2.4`–`v0.2.10`：透传 `release-profile: legacy-go`，`test-release.ps1` 不传递 `--data-dir`，运行原有 `package-verify` + `go-test-full`，**不强跑当时尚不存在的 Route B' 浏览器脚本**，保证历史 Go 标签可重发）；
  - `native`：`go.mod` 与 `internal/sim/grid.go` 均存在（所有 Route B' 及后续新版本：**强制运行双平台 `go-test-full` + `package-verify` + 全部 10 组双平台 `browser-e2e-full`**，缺少任意脚本直接失败，绝不静默跳过）。
- **并行验证 Jobs（均检出 `needs.resolve.outputs.commit` 至 `source/`、当前工作流提交至 `tools/`）**：
  1. `go-test-full`（`if: release_profile != 'legacy-csharp'`，双平台，`timeout-minutes: 25`）：`npm test` + `scripts/packaging` + Linux `CGO_ENABLED=1 go test -race -timeout 20m ./...` **且** `CGO_ENABLED=0 go test -count=1 ./internal/mesh -run "^TestMeshScale(200|500)$"` / Windows `go test -p 1 -count=1 -timeout 20m ./...`。
  2. `package-verify`（所有 profile，按 `platforms` 矩阵，`timeout-minutes: 20`）：调用 `verify-package/action.yml`（可传入 `skip-unit-tests: 'true'` 避免与 `go-test-full` 重复，但**强制保留 `tests/build-safety.test.mjs:53-78` 所需的 `require-signing: 'false'`、opt-in 签名守卫、`Build ZIP`、`Rebuild historical Windows ZIP`、`REQUIRE_SIGNING` 与 `./tools/build.ps1` 契约**），上传经过 `test-release.ps1`（配置公钥时含验签）与热更新验证的 `package-${{ target }}`。
  3. `browser-e2e-full`（`if: release_profile == 'native'`，双平台，`timeout-minutes: 25`）：同 Job 预编译一次 `TIDE_TEST_LAUNCHER`，跑满全部 10 组浏览器 E2E（含全量 `browser-webgl2.cjs`、`browser-fish-capacity.cjs 1000 10`、`browser-creator-beads.cjs`）。
- **`release-gate`（`if: always()`，`needs: [resolve, go-test-full, package-verify, browser-e2e-full]`）** → **`publish`（`needs: [resolve, release-gate]`）**：
  - `release-gate` 按 `release_profile` 严格核验所有适用任务必须 `success`（不可跳过/取消/失败），不适用任务（如 `legacy-csharp` 跳过 `go-test-full` 与 `browser-e2e-full`）允许 `skipped`；
  - `publish` 仅下载并发布 `package-verify` 验证通过的同一份 ZIP，绝不重新构建。

#### C. `.github/workflows/deep-check.yml`（手动全量深检）
- 仅 `on: workflow_dispatch:`（首版不设无人盯防的 `schedule`）。
- 并行跑：双平台 `go-test-full`（含 Linux 非竞态 `TestMeshScale(200|500)`）、双平台全量 10 组浏览器 E2E、Linux 显式安装 Firefox 并以 `TIDE_REQUIRE_FIREFOX=1 node tests/browser-smoke.cjs` 强制验证 Firefox `passed`、以及双平台无签名 `package-verify`（含 Windows C# 直升）。

---

### 4. 本地调度脚本 `scripts/verify.mjs` 契约

- 零第三方依赖，仅使用 Node 标准库（`node:child_process`、`node:fs`、`node:os`、`node:path`），跨 Windows（`powershell.exe -NoProfile -ExecutionPolicy Bypass`）与 Linux（`pwsh`）运行。
- 三个独立子命令语义明确，不互相套娃矛盾：
  - `quick`：`npm test` + `node --test tests/release-cleanup.test.cjs` + `./tests/release-workflow.ps1` + `go -C scripts/packaging test ./...` + `go test -short ./...`。
  - `full`：`npm test` + `release-cleanup.test.cjs` + `release-workflow.ps1` + `scripts/packaging` + **完整** `go test -p 1 -count=1 ./...`（不忽略 `FISHCOME_SHADOW_CHECKPOINT`）+ 预编译一次 `TIDE_TEST_LAUNCHER` 运行全部 10 组浏览器脚本（默认 `webgl2 --mode=functional` 与 `fish-capacity 120 5`；传 `--perf` 时改跑全量 `browser-webgl2.cjs` 与 `browser-fish-capacity.cjs 1000 10`）。
  - `release`：仅在当前 OS 执行全新 `./build.ps1` → `./scripts/test-release.ps1 -ArchivePath <fresh-zip>` → 3 组热更新（Windows 含 C# 直升），不冒充全量 Go/前端测试或跨系统打包验证；结束时打印人工托盘与 `node tests/served-ui.cjs` 检查提示。
- 若需本地多进程集群混沌验证，直接复用现有 `./scripts/lan-scale-verify.ps1 -Mode local -ArchivePath <fresh-zip>`，不新增重复开关。

---

## Code Style

### Go `-short` 契约示例（保留全部确定性断言与流式安全）

```go
// internal/sim/merge_test.go — 推导关联 ID 与总数，不弱化业务断言
func TestMergeScale(t *testing.T) {
	half := 2500
	if testing.Short() {
		half = 250
	}
	a, b := mergeFixture("a", half, 0), mergeFixture("b", half, half)
	a.Ops["fish-00000"].Cost = 15
	b.Ops[fmt.Sprintf("fish-%05d", half)].Cost = 15
	// ... 完整执行 MergeWorld / ReconcileGeometry / WaterAt / 债务 -10 / 二次合流幂等校验
	wantFish, wantCells := half*2, half*4+4
	if len(a.Fishes) != wantFish || len(a.Scenes) != 2 || len(a.Cells) != wantCells {
		t.Fatalf("lost creation: fish %d scene %d cells %d", len(a.Fishes), len(a.Scenes), len(a.Cells))
	}
}
```

### Browser 帧率真实滑块选择示例（不新增产品档位、不绕过点击）

```js
// tests/browser-frame-rate.cjs — 通过真实 #frameRateSlider 选择 6 fps
async function setRateBySlider(page, fps) {
  await page.locator('#frameRateButton').click();
  const slider = page.locator('#frameRateSlider');
  await slider.fill(String(fps));
  await slider.dispatchEvent('input');
  await slider.dispatchEvent('change');
  assert.equal(Number((await page.locator('#frameRateValue').textContent()).match(/\d+/)[0]), fps);
  await page.keyboard.press('Escape');
}
```

### `PR Gate` 严格判定示例（fail-closed）

```yaml
# .github/workflows/check.yml — 应执行却被跳过/取消一律失败
pr-gate:
  name: PR Gate
  runs-on: ubuntu-latest
  if: always()
  needs: [changes, release-selection, verify]
  steps:
    - name: Enforce expected upstream results
      shell: pwsh
      env:
        CHANGES_RESULT: ${{ needs.changes.result }}
        PR_MODE: ${{ needs.changes.outputs.mode }}
        REL_SEL_RESULT: ${{ needs.release-selection.result }}
        VERIFY_RESULT: ${{ needs.verify.result }}
      run: |
        if ($env:CHANGES_RESULT -ne 'success') { throw "changes failed: $env:CHANGES_RESULT" }
        if ($env:PR_MODE -eq 'pure_docs') {
          if ($env:REL_SEL_RESULT -notin @('skipped','success') -or $env:VERIFY_RESULT -notin @('skipped','success')) {
            throw "unexpected job status on pure_docs: rel=$env:REL_SEL_RESULT verify=$env:VERIFY_RESULT"
          }
          exit 0
        }
        if ($env:PR_MODE -ne 'code') { throw "invalid mode: $env:PR_MODE" }
        if ($env:REL_SEL_RESULT -ne 'success' -or $env:VERIFY_RESULT -ne 'success') {
          throw "required checks did not succeed: rel=$env:REL_SEL_RESULT verify=$env:VERIFY_RESULT"
        }
```

---

## Testing Strategy

1. **既有机械门禁零破坏**：`npm test`（含 `tests/ui-contract.test.mjs` 与 `tests/build-safety.test.mjs`）必须全绿；`build-safety.test.mjs` 继续守卫 `release.yml` 与 `verify-package/action.yml` 签名及构建边界。
2. **新增流水线反例自动化测试**（放入现有 `tests/release-workflow.ps1` 或伴随测试）：
   - 覆盖 `resolve` 的三类 `release_profile`：`legacy-csharp`、历史 Go（如模拟 `v0.2.4`/`v0.2.9` 无 `internal/sim/grid.go`）、以及当前 `native`；
   - 覆盖纯文档白名单分类反例：仅改 `go.mod` / `package-lock.json` / `tasks/test-coverage-map.md` / 删除 `README.md` / 文件数 `> 3000` / 列表长度与 `changed_files` 不一致 → 必须判为 `code`；仅改 `README.md` 且文件未删 → `pure_docs`；
   - 覆盖 `PR Gate` 与 `release-gate` 状态矩阵：应执行任务为 `skipped` / `cancelled` / `failure` 必须报错退出非零。
3. **真实远端 CI 实测验收**：
   - 在真实 PR 上分别验证纯文档提交与代码提交；
   - 连续运行多次 Windows CI 核实 `browser-frame-rate.cjs` 稳定性与冷/暖缓存实测耗时；
   - 手动触发一次 `deep-check.yml` 核实双平台全量 Go、Linux 非竞态 200/500 节点、全量 WebGL2 与强制 Firefox 冒烟全绿。

---

## Boundaries

- **Always**：
  - PR 保留 Linux 与 Windows 双平台功能回归、Linux 竞态检测以及打包/热更新验证；
  - `-short` 只缩减规模、采样量与墙钟性能门槛，不削弱确定性功能与协议体积断言；
  - 发行构建强制 `CGO_ENABLED=0`；正式发版保持 `require-signing: 'false'` 及严格 opt-in 双密钥守卫（匹配 `tests/build-safety.test.mjs:53-78`），并发布通过解包验证的同一份 ZIP；
  - 保持全部现有 Go `Test*` 函数名不变；不在 `tests/` 新增游离文件；
  - 所有必需任务失败、取消或非预期跳过均阻断合并或发布。
- **Ask First**：
  - 在 GitHub 仓库配置 `master` 分支保护或开启合并队列；
  - 修改 `release.yml` 触发标签格式或移除历史 C#/Go 标签重发兼容；
  - 后续决定新增定时触发的 `nightly` cron（需明确失败响应人）。
- **Never**：
  - 使用顶层 `paths-ignore` 导致未来分支保护死锁；
  - 通过“脚本不存在就跳过”静默放行新版本发版门禁；
  - 在没有显式实测证据前删掉 Windows PR 回归或放宽 `ui-contract.test.mjs` / `build-safety.test.mjs`；
  - 用 `submitMs` 冒充真机屏幕呈现帧时，或声称 Windows 交叉构建完成了 Linux 发版验证；
  - 改动未跟踪的实验目录（`.agents/`、`design-demos/`、`trainer/` 等）。

---

## Success Criteria

- [ ] **Go 分级验收**：`go test -short ./...`（Windows 无 `-p 1`）与 Linux `CGO_ENABLED=1 go test -race -short ./...` 全绿，15 处测试按契约保留确定性业务断言（含 `<= 15 KB` 增量体积、真子进程 4 并发 ZIP/CRC、`> 512` 故事淘汰），且完整模式 `go test -p 1 -count=1 ./...` 与外部 `FISHCOME_SHADOW_CHECKPOINT` 100% 保持原行为。
- [ ] **浏览器去抖与提速验收**：`browser-webgl2.cjs --mode=functional` 保留全部 9 项子测试与 3 组 DPR / 3D / 动态回放功能断言且无数组越界；`browser-frame-rate.cjs` 通过真实 `#frameRateSlider` 6fps 在连续多次 Windows CI 运行中稳定 0 超时；`browser-fish-capacity.cjs 120 5` 与 Chromium `browser-creator-beads.cjs` 全绿；`browser-migrate-native.cjs` 继承默认 `GOCACHE`；同任务内复编译一次 `TIDE_TEST_LAUNCHER`。
- [ ] **PR 门禁验收**：仅改白名单文档的 PR 走 `pure_docs` 快速通道且校验 `README.md`/`验证记录.md` 存在；改 `go.mod` / `package-lock.json` / `tasks/test-coverage-map.md` / 任意代码均触发双平台完整 PR 快检；`PR Gate` 反例测试全绿；记录新版冷/暖缓存实测耗时（优化目标 4–6 分钟，不以硬红线牺牲覆盖）。
- [ ] **正式发版与深检验收**：`release.yml` 在 `native` 模式下强制通过双平台全量 Go（含 Linux 非竞态 `TestMeshScale(200|500)`）、双平台全量 10 组浏览器 E2E、打包与热更新验证（保留 `require-signing: 'false'` 与 opt-in 守卫）后才执行 `publish`，且历史 C# 与历史 Go（`v0.2.4`/`v0.2.9`）标签选择与门禁回归测试全绿；手动运行一次 `deep-check.yml`（含强制 Firefox `passed`）全绿。
- [ ] **本地命令与文档验收**：本机实跑 `npm run verify:quick`、`npm run verify:full`、`npm run verify:release` 均通过且语义清晰无矛盾；`npm test`（含 `ui-contract` 与 `build-safety`）全绿；`README.md`、`spec/SPEC-route-b-prime.md`、`tasks/test-coverage-map.md` 已同步。

---

## Out of Scope (Deferred — V2 备选池)

以下项目遵循 YAGNI 刻意排除出 V1，待 V1 上线拿到真实冷/暖缓存 CI 实测数据后再按需评估：

1. **Playwright Chromium 专用缓存 Action**：最新 Windows 尝试中 Chromium 安装已出现 16.2s 波动，且官方说明缓存恢复与重下耗时接近、Linux 仍需 `install-deps`；待 V1 实测占比显著时再加。
2. **跨 Job 编译并上传/下载启动器产物**：V1 已在同 Job 内通过 `TIDE_TEST_LAUNCHER` 一次编译复用；跨 Job 传递会增加 Job 调度、上传下载与权限恢复成本，仅在未来拆并行分片时启用。
3. **浏览器 E2E 拆并行分片（Matrix Shards）**：先用功能模式把 WebGL2 从 250–370s 压到 ~20s，若单 Job 总耗时已足够短则无需拆多台 Runner。
4. **5 桶细粒度路径过滤与按路径跳过 Windows PR**：依赖传播易漏检，待实测耗时确有瓶颈再评估。
5. **`launcher/update_test.go` `buildTrackedLauncher` 进程级母本缓存与热更新跨脚本夹具共享**：涉及真实文件替换与进程生命周期，待两项主瓶颈落地后若仍占明显比例再做。
6. **每日自动 `schedule` 定时深检**：V1 先提供手动 `deep-check.yml`，明确失败响应责任后再按需开启定时触发。

---

## Open Questions

当前无阻塞级未决问题；请确认以下两项即可进入下一阶段的 `/planning-and-task-breakdown`：

1. **Spec 存放位置**：当前已写入仓库 [spec/SPEC-ci-verify-split.md](file:///d:/Code/fishcome/spec/SPEC-ci-verify-split.md)（未提交到当前 PR #27 分支，保持 PR #27 干净）；批准后是否直接基于 `master`（或待 PR #27 合并后）另开新分支实施？
2. **审批确认**：请审阅 [spec/SPEC-ci-verify-split.md](file:///d:/Code/fishcome/spec/SPEC-ci-verify-split.md) 中的目标、三层契约、15 处 Go `-short` 规则、发版三档历史兼容（`legacy-csharp` / `legacy-go` / `native`）与 V2 延后清单，确认是否批准进入计划拆解与任务清单阶段？
