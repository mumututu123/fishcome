# Implementation Plan: 鱼来 PR 门禁与本地／发版验证分层优化（V1）

Source spec: [spec/SPEC-ci-verify-split.md](../spec/SPEC-ci-verify-split.md)
Task list target: [tasks/todo-ci-verify-split.md](todo-ci-verify-split.md)（保留原有 Route B' 的 [tasks/plan.md](plan.md) 与 [tasks/todo.md](todo.md) 不被覆盖）

---

## Overview

按 [SPEC-ci-verify-split.md](../spec/SPEC-ci-verify-split.md) 将鱼来的自动化验证清晰拆分为三层：**PR 双平台快检（`check.yml`）**、**正式发版全量门禁（`release.yml`）** 与 **本地 3 命令／手动全量深检（`scripts/verify.mjs` + `deep-check.yml`）**。先在不改流水线的前提下落地浏览器 E2E 与 Go `-short` 两大主瓶颈优化，再升级 GitHub Actions 工作流并补齐反例测试，最后交付统一本地调度脚本与文档收口。

---

## Architecture Decisions

1. **PR 阶段保留 Linux + Windows 双平台与打包/热更新验证，先靠缩量而非砍平台降耗时**：避免 OS 差异经公共代码间接漏入 `master`，先解决占比 75%–80% 的 Go 重型测试与 WebGL2 416 帧软绘采样两大主瓶颈。
2. **PR 变更分类仅分两类（fail-closed）**：仅明确白名单纯文档（显式排除 `tasks/test-coverage-map.md` 与 `tasks/baseline-*.json`，且校验 `README.md` 与 `验证记录.md` 未被删除）走 `pure_docs`，其余全部变更及 API/分页/超 3,000 文件异常一律走完整 `code` 门禁。
3. **发版兼容三档 `release_profile`**：`legacy-csharp`（无 `go.mod`，如 `v0.1.x`、`v0.2.0`–`v0.2.3`）、`legacy-go`（有 `go.mod` 但无 `internal/sim/grid.go`，如 `v0.2.4`–`v0.2.10`）、`native`（含 `internal/sim/grid.go`）。仅 `native` 强制跑满双平台全部 10 组浏览器 E2E，历史标签保持原验证路径可重发；`native` 与 `legacy-go` 均严格保留 `master` 现行的 `require-signing: 'false'` + 严格 opt-in 双密钥守卫（满足 [tests/build-safety.test.mjs](../tests/build-safety.test.mjs#L53-L78)）。
4. **零新增 `tests/` 文件与零新增外部依赖**：WebGL2 拆分用 `--mode=functional` 参数，本地调度脚本放 `scripts/verify.mjs`，避免触发 [tests/ui-contract.test.mjs](../tests/ui-contract.test.mjs#L104-L138) 对 `tasks/test-coverage-map.md` 的 1:1 文件清单震荡。
5. **同任务内单次预编译 `TIDE_TEST_LAUNCHER`**：先消灭同一 Job 内 9–10 次重复 `go build ./launcher`，暂缓跨 Job 产物传递、Playwright 专用缓存 Action、`buildTrackedLauncher` 缓存与每日定时 `nightly`（全部留入 V2，待新版 CI 实测数据出来再定）。

---

## Dependency Graph

```text
Phase 1: 浏览器底座优化（可与 Phase 2 并行）      Phase 2: Go 测试分级（可与 Phase 1 并行）
├── Task 1: 启动器复用 + GOCACHE + 冷却 + beads   ├── Task 4a: sim 影子回放 / 30天生态 / 5000步进
├── Task 2: browser-webgl2 --mode=functional      ├── Task 4b: sim 增量 / 合流 / 饥饿 / 海草 + !race
└── Task 3: frame-rate 6fps去抖 + smoke Firefox   └── Task 5: profile / mesh / launcher -short + 并行
            │                                                 │
            ▼                                                 ▼
      [Checkpoint 1]                                    [Checkpoint 2]
            └────────────────────────┬────────────────────────┘
                                     ▼
Phase 3: GitHub Actions 流水线与门禁反例测试（串行推进）
├── Task 6: release_profile / 纯文档分类 / Gate 判定逻辑 + 自动化反例测试
├── Task 7: 重构 check.yml + verify-package/action.yml（PR 快检 + PR Gate）
└── Task 8: 升级 release.yml（补齐 10 组 E2E + Linux 非竞态规模）+ 新增 deep-check.yml
                                     │
                                     ▼
                              [Checkpoint 3]（远端 CI 实测 + Windows 连续稳定验证）
                                     │
                                     ▼
Phase 4: 本地统一入口与文档收口
├── Task 9: scripts/verify.mjs + package.json（verify:quick / full / release）
└── Task 10: 同步 README.md / spec/SPEC-route-b-prime.md / tasks/test-coverage-map.md
                                     │
                                     ▼
                           [Checkpoint 4: Complete]
```

---

## Parallelization Opportunities

- **安全并行**：
  - **Phase 1（Tasks 1、2、3）** 与 **Phase 2（Tasks 4a、4b、5）** 互不修改同一文件，可完全双线并行（甚至 Phase 1 内部 Task 1/2/3 与 Phase 2 内部 Task 4a/4b/5 均无文件重叠，可独立派发）。
  - **Task 9**（`scripts/verify.mjs`）仅依赖 Phase 1 + Phase 2，可在 Phase 3 远端 CI 跑批期间并行完成。
- **必须串行**：
  - Phase 1 + Phase 2 完成后再改 **Task 7**（`check.yml` 依赖 `--mode=functional`、`TIDE_TEST_LAUNCHER`、`go test -short` 与 `browser-creator-beads` Chromium 化）。
  - **Task 6**（分类与门禁逻辑 + 反例测试）须先于或同步于 **Task 7 / Task 8** 落地，防止门禁逻辑在未测反例前上线。
  - **Task 10**（文档收口）放在最后，按实际实测结果写准数字与入口。

---

## Task List（共 11 个 S/M 任务，详情见 [todo-ci-verify-split.md](todo-ci-verify-split.md)）

### Phase 1: 浏览器 E2E 提速与去抖
- [ ] Task 1: 支持 `TIDE_TEST_LAUNCHER` 复用、修复 `browser-migrate-native` 冷缓存与 `chat()` 按页冷却，并使 `browser-creator-beads` 默认支持 Chromium（M, 3 files）
- [ ] Task 2: 为 `tests/browser-webgl2.cjs` 新增 `--mode=functional` 独立采样窗口、启动器复用与 `GL_RENDERER` 输出（S, 1 file）
- [ ] Task 3: 用真实 `#frameRateSlider` 6fps 去抖 `tests/browser-frame-rate.cjs` 并为 `tests/browser-smoke.cjs` 增加 `TIDE_REQUIRE_FIREFOX=1` 强制门禁（S, 2 files）
- **Checkpoint 1**: 10 组浏览器 E2E 复用同一启动器全绿，`npm test` 267/267 通过

### Phase 2: Go 测试分级（`testing.Short()`）与竞态守卫修补
- [ ] Task 4a: 为 `internal/sim` 影子回放、30 天生态与 5,006 鱼步进测试加入 `-short` 分级与 `-cover` 子进程保护（S, 2 files）
- [ ] Task 4b: 为 `internal/sim` 增量体积、合流、大规模饥饿、海草与传奇成本测试加入 `-short` 分级与 `!raceEnabled` 守卫（M, 4 files）
- [ ] Task 5: 为 `internal/profile`、`internal/mesh`、`launcher` 重型测试加入 `-short` 分级与子测试并行化（M, 4 files）
- **Checkpoint 2**: Windows `go test -short -count=1 ./...`（无 `-p 1`）与全量 `go test -p 1 -count=1 ./...` 全绿，`ui-contract` 零破损

### Phase 3: GitHub Actions 流水线改造与门禁反例测试
- [ ] Task 6: 实现 `release_profile` 三档判定、PR 纯文档白名单判定与 Gate 汇总逻辑，并在 `tests/release-workflow.ps1` 补齐全部自动化反例测试（M, 3 files）
- [ ] Task 7: 重构 `.github/workflows/check.yml` 与 `.github/actions/verify-package/action.yml`（并发取消、2 分类、双平台短测试与 `PR Gate`）（S, 2 files）
- [ ] Task 8: 升级 `.github/workflows/release.yml`（三档历史兼容、补齐双平台 10 组 E2E 与 Linux 非竞态规模、强门禁 `release-gate`）并新增 `.github/workflows/deep-check.yml`（S, 2 files）
- **Checkpoint 3**: 远端 PR 实测纯文档与代码双通道、Windows 帧率连续零超时、手动 `deep-check.yml` 全绿

### Phase 4: 本地统一入口与文档收口
- [ ] Task 9: 实现零依赖跨平台 `scripts/verify.mjs` 并在 `package.json` 暴露 `verify:quick` / `verify:full` / `verify:release`（S, 2 files）
- [ ] Task 10: 同步 `README.md`、`spec/SPEC-route-b-prime.md` 与 `tasks/test-coverage-map.md` 并执行 `doc_check` 核验（M, 3 files）
- **Checkpoint 4: Complete**: 本地 3 命令、远端 PR CI 与深检全部通过，记录冷/暖缓存实测耗时

---

## Risks and Mitigations

| 风险 | 影响 | 应对措施 |
| --- | --- | --- |
| 历史 Go 标签（`v0.2.4` / `v0.2.9`）重发因缺少新 E2E 脚本失败 | 高 | `resolve` 按 `go.mod` 与 `internal/sim/grid.go` 判定 `legacy-csharp` / `legacy-go` / `native`，并在 Task 6 写自动化反例测试覆盖三档 |
| 修改 `release.yml` 或 `verify-package/action.yml` 意外破坏 `tests/build-safety.test.mjs:53-78` | 高 | 严格保留 `require-signing: 'false'`、opt-in 守卫、`Build ZIP` 与 `Rebuild historical Windows ZIP` 边界，每次改动立刻跑 `npm test` |
| `TestShadowReplay100Steps5006` 在 `-short` 截断流或 `-cover` 子进程误重跑全量 | 中 | 仅当 `testing.Short() && FISHCOME_SHADOW_CHECKPOINT == ""` 时跑满 `"full"` 100 步 + `"5006"` 前 10 步并显式跳出循环、跳过 `-cover=false` 重跑；外部流始终完整回放至 `io.EOF` |
| `browser-frame-rate.cjs` 6fps 在 2 核 Windows 软绘下仍偶发抖动 | 中 | 视口降为 `800×600` + 真滑块 `#frameRateSlider` 设 `6fps` + `2000ms` 窗口；Checkpoint 3 在真实 Windows CI 连续跑多次验证稳定度 |
| 当前工作区 `master` 存在另一会话正在进行的未提交修改（`release.yml`、`README.md`、`build-safety.test.mjs` 等） | 高 | 开始编码前先待该改动合入或从干净 `master` 另切独立特性分支（如 `feat/ci-verify-split`），绝不混改未提交工作区 |

---

## Open Questions

1. **计划文件命名确认**：仓库现有的 `tasks/plan.md` 与 `tasks/todo.md` 仍记录着 Route B' 未完成的企业内网真机试跑任务（Task 26）且被 `spec/SPEC-m1/m2/m3` 按行号引用，因此本次计划已独立保存为 `tasks/plan-ci-verify-split.md` 与 `tasks/todo-ci-verify-split.md`（未覆盖旧文件）。请确认是否沿用独立命名？
2. **开发分支起点**：当前工作区已切到合并 PR #27 后的 `master` 且有未提交的签名可选化改动（`.github/workflows/release.yml`、`tests/build-safety.test.mjs`、`README.md` 等），建议等该改动提交干净后基于最新 `master` 新开独立分支（如 `feat/ci-verify-split`）按 Phase 1 → 4 实施，是否同意？
