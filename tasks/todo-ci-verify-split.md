# Task List: 鱼来 PR 门禁与本地／发版验证分层优化（V1）

> 对应规格：[../spec/SPEC-ci-verify-split.md](../spec/SPEC-ci-verify-split.md) · 对应计划：[plan-ci-verify-split.md](plan-ci-verify-split.md)
> 说明：保留既有 Route B' 的 [todo.md](todo.md) 完整不动；本清单覆盖 V1 全部 11 个 S/M 任务与 4 个验收检查点。

---

## Phase 1: 浏览器 E2E 提速与去抖

### Task 1: 支持 `TIDE_TEST_LAUNCHER` 复用、修复冷缓存与冷却等待，并使 `browser-creator-beads` 默认支持 Chromium
**Description:** 在共享浏览器测试辅助与迁移脚本中支持复用预编译启动器 `process.env.TIDE_TEST_LAUNCHER`（复制到各自临时目录保持隔离，未设置时回退 `go build ./launcher`）；删除 `browser-migrate-native.cjs` 覆盖 `GOCACHE` 的冷编译逻辑；将 `native-browser.cjs` 的 `chat()` 固定 `pause(1500)` 改为按发送页 `WeakMap` 仅在同页连续发言不足 `1550ms` 时补睡；将 `browser-creator-beads.cjs` 改为默认使用 Playwright Chromium（支持 `TIDE_TEST_MODULES` 与 `TIDE_TEST_BROWSER` 覆盖 Edge），使其可在 Linux 与 Windows CI 稳定运行。

**Acceptance criteria:**
- [ ] 设置 `TIDE_TEST_LAUNCHER` 后，`native-browser.cjs` 与 `browser-migrate-native.cjs` 均直接复用预编译二进制且零调用 `go build`；未设置时单独运行仍自动编译通过。
- [ ] `browser-migrate-native.cjs` 不再设置自定义临时 `GOCACHE`；`native-browser.cjs` 跨页交替发言零多余 1.5s 睡眠、同页连发仍满足冷却。
- [ ] `node tests/browser-creator-beads.cjs` 在不依赖本机 Edge 路径的情况下通过 Playwright Chromium 跑绿，且可通过 `TIDE_TEST_BROWSER` 指定 Edge。

**Verification:**
- [ ] Tests pass: 先编译临时启动器导出 `TIDE_TEST_LAUNCHER`，依次跑通 `node tests/browser-migrate-native.cjs`、`node tests/browser-save.cjs`、`node tests/browser-diagnostics.cjs`、`node tests/browser-startup-reconnect.cjs`、`node tests/browser-creator-beads.cjs`
- [ ] Tests pass: `npm test`（确认 `ui-contract.test.mjs` 267/267 全绿）

**Dependencies:** None

**Files likely touched:**
- `tests/native-browser.cjs`
- `tests/browser-migrate-native.cjs`
- `tests/browser-creator-beads.cjs`

**Estimated scope:** Medium (3 files)

---

### Task 2: 为 `tests/browser-webgl2.cjs` 新增 `--mode=functional` 独立采样窗口、启动器复用与 `GL_RENDERER` 输出
**Description:** 在 `tests/browser-webgl2.cjs` 中支持 `TIDE_TEST_LAUNCHER` 复用与 `--mode=functional` 参数（默认全量模式不变）。功能模式完整执行 `verifyApp(browser)`、全部 9 项独立功能子测试，并在 3 组静态 2D（`[1.5,1]`/`[1.5,.4]`/`[2,.4]`）、3D 1080p 插值与 2 组动态回放循环中采用独立有效采样窗口（`total=4, warmup=1`；动态回放 `steady=4/warmup=1, live=3`）并统一改用 `summarize()`（淘汰固定下标 `samples[24]`/`samples[47]`），完整保留 `maxDrawCalls <= 8`、`terrainBuildCount === 1`、真实位移、每步 `previousStatics !== snapshot.fishGlyphPalette` 与 5,006 鱼总数校验，仅跳过墙钟阈值；同时在输出 JSON 中明确报告实际 `GL_RENDERER`、`submitMs`、`finishWaitMs` 与观测帧率。

**Acceptance criteria:**
- [ ] `node tests/browser-webgl2.cjs --mode=functional` 跑完 `verifyApp`、全部 9 项功能子测试与 3 组静态 / 3D / 2 组动态回放功能断言，无空数组或 NaN 统计，输出含实际 `GL_RENDERER`。
- [ ] 无参数运行 `node tests/browser-webgl2.cjs` 保持原 416 帧全量采样与既有统计语义不变。
- [ ] 不在 `tests/` 新增文件，`npm test` 的 `tasks/test-coverage-map.md` 盘点守卫全绿。

**Verification:**
- [ ] Tests pass: `node tests/browser-webgl2.cjs --mode=functional`（记录耗时，应远低于全量模式）
- [ ] Tests pass: `node tests/browser-webgl2.cjs`（确认全量模式无回归）
- [ ] Tests pass: `npm test`

**Dependencies:** None

**Files likely touched:**
- `tests/browser-webgl2.cjs`

**Estimated scope:** Small (1 file)

---

### Task 3: 用真实 `#frameRateSlider` 6fps 去抖 `tests/browser-frame-rate.cjs` 并为 `tests/browser-smoke.cjs` 增加强制 Firefox 门禁
**Description:** 修复 `tests/browser-frame-rate.cjs` 在 Windows 2 核 SwiftShader 3D 下的点击饿死超时：`software3dCI` 模式下切为 `800×600` 视口，新增 `setRateBySlider(page, 6)` 通过点击 `#frameRateButton` 并操作真实滑块 `#frameRateSlider` 选定 `6 fps`（不增产品档位、不绕过点击），采用 `2000ms` 采样窗口验证 `>= 4` 帧、`minCadence >= 2.5`、`maxCadence <= 7.6` 与步间插值，完整保留 2D/3D × WebGL2/CPU 四组后台标签恢复测试；在 `tests/browser-smoke.cjs` 增加 `TIDE_REQUIRE_FIREFOX=1` 校验，开启时未找到 Firefox 或未达到 `passed` 必须抛出失败。

**Acceptance criteria:**
- [ ] `CI=true node tests/browser-frame-rate.cjs` 通过真实 `#frameRateSlider` 选定 6fps 并验证步间插值，完整执行 4 组后台恢复，连续跑 3 次均 0 超时。
- [ ] `TIDE_REQUIRE_FIREFOX=1` 且未安装 Firefox（或指定不存在路径）时，`tests/browser-smoke.cjs` 必须非零失败而非输出 `not installed` 放行；`TIDE_SKIP_FIREFOX=1` 仍正常跳过。

**Verification:**
- [ ] Tests pass: 连续 3 次运行 `CI=true node tests/browser-frame-rate.cjs`
- [ ] Tests pass: `TIDE_SKIP_FIREFOX=1 node tests/browser-smoke.cjs` 及反例验证 `TIDE_REQUIRE_FIREFOX=1`（无 Firefox 环境应失败）

**Dependencies:** Task 1

**Files likely touched:**
- `tests/browser-frame-rate.cjs`
- `tests/browser-smoke.cjs`

**Estimated scope:** Small (2 files)

---

### Checkpoint 1: After Tasks 1–3（浏览器 E2E 底座验收）
- [ ] 单次预编译 `TIDE_TEST_LAUNCHER` 后，全部 10 组浏览器 E2E 脚本（含 `webgl2 --mode=functional`、`fish-capacity 120 5`、`creator-beads`）均在本机通过
- [ ] `npm test` 267/267 全绿

---

## Phase 2: Go 测试分级（`testing.Short()`）与竞态守卫修补

### Task 4a: 为 `internal/sim` 影子回放、30 天生态与 5,006 鱼步进加入 `-short` 分级与 `-cover` 子进程保护
**Description:** 在 `internal/sim/shadow_test.go` 与 `internal/sim/life_events_test.go` 落地 `-short` 分级：当 `testing.Short() && os.Getenv("FISHCOME_SHADOW_CHECKPOINT") == ""` 时，`TestShadowReplay100Steps5006` 跑满 `"full"` 全部 100 步（含第 50 步合流与归档）+ `"5006"` 前 10 步后显式退出外层解码循环（断言 `counts["full"] == 100 && counts["5006"] == 10`，跳过本分支 `io.EOF` 检查），并跳过 `-cover=false` 子进程重跑与 `-latency` 子测试；若设置了 `FISHCOME_SHADOW_CHECKPOINT` 或非 `-short` 则保持 100% 完整回放至 `io.EOF`。`TestEcology30DayStress` 在 `-short` 运行 72h（3 天）+ 3 次 GC；`TestFullStep5000Latency` 在 `-short` 跳过 `-cover=false` 子进程重跑与墙钟门槛，跑 2 预热 + 2 步。

**Acceptance criteria:**
- [ ] `go test -short -count=1 ./internal/sim -run "^(TestShadowReplay100Steps5006|TestEcology30DayStress|TestFullStep5000Latency)$"` 稳定通过且耗时大幅下降（含 `-cover` 模式下不误重跑全量）。
- [ ] 非 `-short` 下上述 3 个测试保持 100% 原有 100 步 / 720h / 100 步延迟门槛行为，所有函数名不变。

**Verification:**
- [ ] Tests pass: `go test -v -short -count=1 ./internal/sim -run "^(TestShadowReplay100Steps5006|TestEcology30DayStress|TestFullStep5000Latency)$"`
- [ ] Tests pass: `go test -short -cover ./internal/sim -run "^(TestShadowReplay100Steps5006|TestFullStep5000Latency)$"`（核实耗时未反弹）
- [ ] Tests pass: `go test -count=1 ./internal/sim -run "^(TestShadowReplay100Steps5006|TestEcology30DayStress|TestFullStep5000Latency)$"`

**Dependencies:** None

**Files likely touched:**
- `internal/sim/shadow_test.go`
- `internal/sim/life_events_test.go`

**Estimated scope:** Small (2 files)

---

### Task 4b: 为 `internal/sim` 增量、合流、大规模饥饿、海草与传奇成本加入 `-short` 分级与 `!raceEnabled` 守卫
**Description:** 按真实断言精准分级 6 个 `internal/sim` 测试：`TestStepDelta5006SizeAndLatency` 保持 5,006 鱼与 `len(packed) <= 15000` 确定性体积断言不变，仅在 `-short` 将预热步数 `20 → 2`；`TestPoseFrame` 在 `-short` 跑 1 轮编解码校验并跳 `<1ms`；`TestPlacementSnapshot5006Latency` 与 `TestReviewFinishedLegendCost` 补齐全量 `!raceEnabled` 守卫并在 `-short` 缩减迭代（`100` 次 / `5,000` 归档字符+`5` 步，保留历史烧毁重放断言）；`TestReviewMassStarvation` 在 `-short` 缩为 `n = 600`（严格 `> StoryLimit = 512` 保持故事淘汰断言）+ `2,000` 归档字符并跳 `<15ms`；`TestMergeScale` 参数化 `half = 250`（推导 `fish-00250`、`500` 鱼、`1004` 字符）保留全部合流与 `-10` 债务断言；`TestSeaweedOfflineSettle` 在 `-short` 跳 `<15ms`。

**Acceptance criteria:**
- [ ] `TestStepDelta5006SizeAndLatency` 在 `-short` 仍对 5,006 鱼执行 `<= 15 KB` 断言；`TestReviewMassStarvation` 在 `-short` 仍断言 `len(w.Life.Stories) == StoryLimit`；`TestMergeScale` 在 `-short` 仍断言冲突修复、亲本来源、`-10` 债务与幂等重合并。
- [ ] `life_review_test.go:116` 与 `delta_test.go:229` 均受 `!raceEnabled && !testing.Short()` 保护。

**Verification:**
- [ ] Tests pass: `go test -v -short -count=1 ./internal/sim/...`
- [ ] Tests pass: `go test -count=1 ./internal/sim/...`

**Dependencies:** None

**Files likely touched:**
- `internal/sim/delta_test.go`
- `internal/sim/merge_test.go`
- `internal/sim/life_review_test.go`
- `internal/sim/ecology_test.go`

**Estimated scope:** Medium (4 files)

---

### Task 5: 为 `internal/profile`、`internal/mesh`、`launcher` 重型测试加入 `-short` 分级与子测试并行化
**Description:** 在 `internal/profile/manager_test.go` 中为 `TestStreamingLargeBackup` 增加 `-short` 分支（`4 × 128 KiB`、`>= 512 KiB` 短下限，保留流式导入→导出→再导入与字节一致校验、跳过 `measureHeap`；完整模式保留 `64 × 512 KiB`、`>= 32 MiB` 与 `1ms` `measureHeap` `< 16 MiB`）；在 `internal/profile/runtime_test.go` 为 `TestRuntimeReferralRewardEndToEnd` 的 8 个独立子测试加 `t.Parallel()`（保持生产 `50ms` WAL 不变）；在 `internal/mesh/scale_test.go` 为 `TestMeshScale200` / `TestMeshScale500` 加 `testing.Short()` 跳过；在 `launcher/server_test.go` 为 `TestDownloadConcurrency`（`8 × 256 KiB`，跳 `5ms` 堆轮询）与 `TestDownloadConcurrencySubprocessPeakMemory`（**保留真 `go build` + 真子进程 + 4 并发完整 ZIP/权限/CRC 校验**，仅跳过 `50` 并发与 OS RSS 门槛）加 `-short` 分支。

**Acceptance criteria:**
- [ ] `TestDownloadConcurrencySubprocessPeakMemory` 在 `-short` 仍启动真实编译后的子进程并验证完整 ZIP、Linux 权限位与 CRC，不跳过子进程路径。
- [ ] `TestRuntimeReferralRewardEndToEnd` 子测试并行运行零竞态、零共享目录/端口冲突。
- [ ] Windows 本机 `go test -short -count=1 ./...`（不加 `-p 1`）全部 6 个 Go 包并行通过。

**Verification:**
- [ ] Tests pass: `go test -short -count=1 ./internal/... ./launcher/...`（无 `-p 1`，记录实际耗时）
- [ ] Tests pass: `go test -p 1 -count=1 ./internal/... ./launcher/...`（完整模式全绿）
- [ ] Tests pass: `npm test`（验证 `ui-contract.test.mjs` 引用的全部 Go 函数名完整存在）

**Dependencies:** None

**Files likely touched:**
- `internal/profile/manager_test.go`
- `internal/profile/runtime_test.go`
- `internal/mesh/scale_test.go`
- `launcher/server_test.go`

**Estimated scope:** Medium (4 files)

---

### Checkpoint 2: After Tasks 4a–5（Go 分级与无损契约验收）
- [ ] `go test -short -count=1 ./...`（Windows 无 `-p 1`）与 `go -C scripts/packaging test ./...` 全绿
- [ ] `go test -p 1 -count=1 ./...` 全量严格模式全绿
- [ ] `npm test` 267/267 全绿（`ui-contract.test.mjs` 0 回归）

---

## Phase 3: GitHub Actions 流水线改造与门禁反例测试

### Task 6: 实现 `release_profile` 三档判定、PR 纯文档分类与门禁汇总逻辑，并补齐自动化反例测试
**Description:** 扩展 `scripts/resolve-release.ps1` 使其输出三档 `ReleaseProfile`（`legacy-csharp` / `legacy-go` / `native`，依据 `go.mod` 与 `internal/sim/grid.go`）；编写简洁可测的门禁判定辅助（用于 PR 纯文档白名单分类与 `PR Gate` / `release-gate` 状态汇总）；在 `tests/release-workflow.ps1` 中补充全部对抗反例测试（三档历史标签解析、仅改 `go.mod` / `package-lock.json` / `tasks/test-coverage-map.md` / 删 `README.md` / `changed_files > 3000` / 分页计数不符 → 判 `code`；仅改白名单文档 → 判 `pure_docs`；应执行任务 `skipped` / `cancelled` / `failure` → 门禁失败）。

**Acceptance criteria:**
- [ ] `scripts/resolve-release.ps1` 准确识别无 `go.mod`（`legacy-csharp`）、有 `go.mod` 无 `internal/sim/grid.go`（`legacy-go`，匹配 `v0.2.4`/`v0.2.9`）与完整原生引擎（`native`）。
- [ ] `tests/release-workflow.ps1` 新增的全部反例测试覆盖上述文档白名单边界、文件总数/提交一致性与 Gate fail-closed 规则并 100% 通过。

**Verification:**
- [ ] Tests pass: `powershell -ExecutionPolicy Bypass -File ./tests/release-workflow.ps1`
- [ ] Tests pass: `node --test tests/build-safety.test.mjs`

**Dependencies:** None

**Files likely touched:**
- `scripts/resolve-release.ps1`
- `tests/release-workflow.ps1`
- `tests/build-safety.test.mjs`（如需同步增强工作流门禁静态核验）

**Estimated scope:** Medium (3 files)

---

### Task 7: 重构 `.github/workflows/check.yml` 与 `.github/actions/verify-package/action.yml`
**Description:** 在 `.github/actions/verify-package/action.yml` 增加可选输入 `skip-unit-tests`（默认 `'false'`）与 `go-short`（默认 `'false'`），同时严格保持 `tests/build-safety.test.mjs:53-78` 所需的 `require-signing`、`Build ZIP`、`Rebuild historical Windows ZIP`、`REQUIRE_SIGNING` 与 `./tools/build.ps1` 结构不变。重构 `.github/workflows/check.yml`：加顶层 `concurrency: cancel-in-progress`；新增 `changes` Job（`pull-requests: read`，调用 Task 6 的 fail-closed 纯文档白名单分类并验证 `README.md`/`验证记录.md` 存在）；`release-selection` 与双平台 `verify` 仅在 `mode == 'code'` 执行（单次浅克隆，Win 按需拉取 `7d6e2916...`，跑 `-short` Go 与预编译一次 `TIDE_TEST_LAUNCHER` 的全部 10 组功能浏览器 E2E，含 `browser-webgl2.cjs --mode=functional`、`browser-fish-capacity.cjs 120 5`、`browser-creator-beads.cjs`）；新增 `PR Gate`（`if: always()`）按 Task 6 严格规则汇总。

**Acceptance criteria:**
- [ ] `node --test tests/build-safety.test.mjs` 与 `npm test` 100% 通过，不放宽任何现有断言。
- [ ] `check.yml` 无顶层 `paths-ignore`，`changes` 权限最小化（仅其自身带 `pull-requests: read`），`PR Gate` 对 `skipped`/`cancelled`/`failure`/分类异常全部 fail-closed。

**Verification:**
- [ ] Tests pass: `npm test`
- [ ] Tests pass: `powershell -ExecutionPolicy Bypass -File ./tests/release-workflow.ps1`
- [ ] Manual check: 审查 `check.yml` 与 `verify-package/action.yml` 的触发条件、权限、超时与矩阵输出引用

**Dependencies:** Task 1, Task 2, Task 3, Task 4a, Task 4b, Task 5, Task 6

**Files likely touched:**
- `.github/workflows/check.yml`
- `.github/actions/verify-package/action.yml`

**Estimated scope:** Small (2 files)

---

### Task 8: 升级 `.github/workflows/release.yml` 与新增 `.github/workflows/deep-check.yml`
**Description:** 升级 `.github/workflows/release.yml`：保留 `tools/` 与 `source/` 双检出、`v*`/`V*` 触发与 `require-signing: 'false'`（按 `master` 最新契约与 `build-safety.test.mjs:56`）；`resolve` 输出 `release_profile`；拆出并行 `go-test-full`（`release_profile != 'legacy-csharp'`，Linux 跑 `CGO_ENABLED=1 go test -race -timeout 20m ./...` **且** `CGO_ENABLED=0 go test -count=1 ./internal/mesh -run "^TestMeshScale(200|500)$"`，Win 跑 `go test -p 1 -count=1 -timeout 20m ./...`，`timeout-minutes: 25`）、`package-verify`（上传已验 ZIP，传 `skip-unit-tests: 'true'` 仅在非 `legacy-csharp` 时免重跑单测）、`browser-e2e-full`（`release_profile == 'native'` 强制双平台跑满 10 组全量 E2E）；新增 `release-gate` 校验所有适用任务 `success` 后才放行 `publish`。同步新增仅 `workflow_dispatch` 的 `.github/workflows/deep-check.yml`（双平台全量 Go + 10 组 E2E + Linux 显式安装 Firefox 并跑 `TIDE_REQUIRE_FIREFOX=1 node tests/browser-smoke.cjs` + 无签名热更新）。

**Acceptance criteria:**
- [ ] `node --test tests/build-safety.test.mjs` 通过，且 `release.yml` 的 `publish` 严格受 `release-gate` 保护，仅发布 `package-verify` 验证通过的同一份 ZIP。
- [ ] `release_profile == 'legacy-csharp'` 与 `'legacy-go'` 均可走各自合法分支不因缺失新脚本失败；`'native'` 缺任一必需脚本直接失败。
- [ ] `deep-check.yml` 仅支持 `workflow_dispatch`（无无人盯防定时触发），Linux Firefox 步骤显式安装并启用 `TIDE_REQUIRE_FIREFOX=1`。

**Verification:**
- [ ] Tests pass: `npm test`（含 `tests/build-safety.test.mjs`）
- [ ] Tests pass: `powershell -ExecutionPolicy Bypass -File ./tests/release-workflow.ps1`

**Dependencies:** Task 6, Task 7

**Files likely touched:**
- `.github/workflows/release.yml`
- `.github/workflows/deep-check.yml`

**Estimated scope:** Small (2 files)

---

### Checkpoint 3: After Tasks 6–8（远端 CI 实测验收）
- [ ] 在独立特性分支 PR 上实测纯文档提交（验证 `pure_docs` 快速通过）与代码提交（验证双平台快检与 `PR Gate` 绿灯）
- [ ] 连续运行至少 3 次 Windows CI 核实 `browser-frame-rate.cjs` 稳定 0 超时，记录冷/暖缓存实际耗时
- [ ] 手动触发一次 `deep-check.yml` 验证双平台全量 Go、Linux 非竞态 200/500 节点、全量 WebGL2 与强制 Firefox `passed` 全绿

---

## Phase 4: 本地统一入口与文档收口

### Task 9: 实现零依赖跨平台 `scripts/verify.mjs` 并在 `package.json` 暴露 3 条本地命令
**Description:** 新增 ~120 行零第三方依赖的 `scripts/verify.mjs`，支持 `quick`、`full`（可选 `--perf`）、`release` 三个职责独立子命令并在 `package.json` 注册 `verify:quick`、`verify:full`、`verify:release`（保留 `npm test` 原样）。`quick` 跑前端/清理/发版选择/打包单测 + `go test -short ./...`；`full` 跑前端/脚本单测 + 完整 `go test -p 1 -count=1 ./...`（透传 `FISHCOME_SHADOW_CHECKPOINT`）+ 单次预编译 `TIDE_TEST_LAUNCHER` 跑全部 10 组浏览器 E2E（默认功能模式，`--perf` 切全量 416 帧 WebGL2 与 `1000 10` 容量）；`release` 在当前 OS 全新 `./build.ps1` 后把精确 ZIP 路径传给 `./scripts/test-release.ps1 -ArchivePath` 并跑 3 组热更新（结束时提醒人工核验托盘与 `served-ui.cjs`）。

**Acceptance criteria:**
- [ ] `npm run verify:quick`、`npm run verify:full`、`npm run verify:release` 在本机 Windows 均一次跑绿，语义清晰无重复套娃。
- [ ] `scripts/verify.mjs` 位于 `scripts/`（零新增 `tests/` 文件），`npm test` 267/267 全绿。

**Verification:**
- [ ] Tests pass: `npm run verify:quick`（记录本机耗时）
- [ ] Tests pass: `npm run verify:full`（记录本机耗时）
- [ ] Tests pass: `npm run verify:release`（确认全新构建包路径透传成功）

**Dependencies:** Task 1, Task 2, Task 3, Task 4a, Task 4b, Task 5

**Files likely touched:**
- `scripts/verify.mjs`
- `package.json`

**Estimated scope:** Small (2 files)

---

### Task 10: 同步项目文档与覆盖映射说明
**Description:** 按实际落地后的命令、门禁与实测耗时，更新 `README.md`（新增 3 条本地 `verify:*` 入口及 PR/发版/深检分工说明，保持人类可读手册风格）、`spec/SPEC-route-b-prime.md`（修正过时的 `baseline-route-b.mjs --quick` 可运行命令写法）与 `tasks/test-coverage-map.md`（同步 `browser-webgl2.cjs` `--mode=functional`、`browser-creator-beads.cjs` 接入 CI 及最新 CI 门禁说明），并运行 `doc_check.py` 与 `npm test` 验证零断链、零契约冲突。

**Acceptance criteria:**
- [ ] `README.md`、`spec/SPEC-route-b-prime.md`、`tasks/test-coverage-map.md` 与实际脚本和工作流 100% 一致，无遗留旧命令或错误数字。
- [ ] `npm test` 267/267 全绿，`doc_check.py` 在全部受跟踪文档上 0 断链、0 过期路径。

**Verification:**
- [ ] Tests pass: `npm test`
- [ ] Manual check: 运行 `doc_check.py` 核对全部受跟踪 `.md` 文件无断链与过期路径

**Dependencies:** Task 8, Task 9

**Files likely touched:**
- `README.md`
- `spec/SPEC-route-b-prime.md`
- `tasks/test-coverage-map.md`

**Estimated scope:** Medium (3 files)

---

### Checkpoint 4: Complete（最终交付验收）
- [ ] 全部 11 个任务勾选完成，本地 `verify:quick` / `verify:full` / `verify:release` 与远端 PR CI / `deep-check.yml` 全绿
- [ ] 全部 Spec 对抗反例清单（`go.mod` / `package-lock.json` / `tasks/test-coverage-map.md` / `PR Gate` / 历史 C# & Go 标签 / Windows 多次稳定性）实测通过并记录冷/暖缓存实际耗时
- [ ] 提请人工审阅 PR 并批准合并
