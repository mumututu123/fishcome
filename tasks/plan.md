# Implementation Plan: 鱼来「改良路线 B'」全栈 Go 原生节点与薄 WebGL2 视口（终审定稿）

- Source capability map: [../spec/capability-map.md](../spec/capability-map.md)
- Source spec: [../spec/SPEC-route-b-prime.md](../spec/SPEC-route-b-prime.md)
- Task list target: [todo.md](todo.md)

## Overview

在不牺牲任何既有玩法、历史备份兼容、CPU 软绘兜底与便携免安装体验的前提下，按「真正零返工五阶段（M0 → M4）」将「鱼来」演进为“**全栈 Go 1.25 多租户原生守护进程 + 薄 WebGL2 浏览器视口**”。全方案严守 YAGNI，所有终审发现的跨阶段接缝、测试命令与隐性大任务均已拆清定案。

## Finalized Architecture Decisions（已全部拍板，零悬留问题）

1. **M2 只建 Go 原生底座、M3 一体化切流（彻底消灭过渡网桥返工）**
   - M2 独立建成并压测通过 `internal/{crypto,store,profile,mesh}` 与 `/ws`、`/local/migrate`；不在 M2 编写一次性“浏览器 JS 模拟 ↔ Go 网格/存储”兼容网桥。M3 完成 Go 101×1000 扁平 SoA 引擎并逐块影子回放 0 差异后，通过 `/ws` 一次性完成存储 + 网络 + 模拟同步切流，并以 `WORLD_RULES` 新增 `"transport": 2` 清晰引导老版升级。
2. **M0 先冻基线 + `www/release.sig` 轻量单公钥 Ed25519 + 三段正式路径交接**
   - 把性能基线脚本挪到 **Task 1（任何代码改动之前）** 固化参照物；
   - 发行签名落盘在 `www/release.sig`（天然随 `www/*` 安装并打入同事 `/download.zip`，公私钥必须配对，正式包解压验签；开发包无公钥照常走版本标记校验），默认仓库 `mumututu123/fishcome` 及其构建覆盖通过 `/local/meta` 与前端一致（环回测试豁免）；
   - 正式路径重启走三段交接（`--handoff-final --handoff-stage-pid`），事务明确记录 `installing`/`handoff`/`rolling_back` 与所属 PID，跳过 `loadJoin` 保 `join.json` 字节不变；回滚必须先确认旧程序实际健康，失败则由临时程序继续服务并保留未完成的恢复资料。
3. **纯 Go 零 CGO 发行构建 + 仅引 2 个零传递依赖纯 Go 库**
   - M2 引入 `github.com/coder/websocket`（不手写 RFC 6455）；M3 引入 `github.com/rivo/uniseg`（UAX #29 字素簇保障组合字与彩色 Emoji）；持久化坚持标准库二进制快照 + CRC32 追加 WAL + 原字节 `.gz` 冷归档段，直接流式读写既有 `tide-backup-1`，不引 SQLite/CGO。
4. **单 GPU（WebGL2）+ 脱离 `engine.js` 的纯视图契约 + 双 Canvas CPU 兜底**
   - M1 先把 2D/3D 渲染（含既有 CPU 软绘）彻底解耦出 `engine.js`/`simulation-rows.js`，保证 M3 删除旧管道不伤及 CPU 兜底；WebGL2 与 CPU 软绘严格使用独立 `<canvas>` 实例切换；6000×606 全景合影统一走 CPU 离屏绘制避开 4096 纹理上限。
5. **精简网络、租约与调度（YAGNI 瘦身）**
   - 局域网只复用 TCP 39241，首版用度 6–8 弹性去重网 + 缺失拉取补齐（不做 Plumtree 双层剪枝，M4 实测不够再补）；租约收敛为 `onlineLease` + `worldDeadline` 两项模型；引擎沿用周期时钟 + 按需到期索引（不强塞双调度器）。
6. **精确数据兼容与两步分离验证**
   - 网格严格按 `101 × 1000 = 101,000` 格（含 `y = 100` 纪念碑行）+ 稀疏 `Overlaps` 溢出表 + UTF-16 码点 FNV-1a；M3 先做逐块等价影子回放（0 差异），再独立升级少量规则修复；清理前端时保留 `www/network.js` 和 `www/storage.js` 两个 ~30 B 空注释占位文件，零成本保全 Windows 旧版 C# 启动器直升 CI。

## Dependency Graph

```text
M0 (Tasks 1-5): 冻结基线 → 热更新铺路/验签/三段重启 → /download.zip 预缓存 → 前端4处止血
 │
 ├──→ M1 (Tasks 6a-11): 拆解 app.js + 纯视图契约 + RGBA图集 + WebGL2 2D/3D + 双Canvas CPU兜底
 │        │
 └──→ M2 (Tasks 12-18): internal/crypto → store(WAL) → profile(锁/备份/租约/WS/迁移) → mesh(TCP 39241 + 500进程压测)
          │
          └──→ M3 (Tasks 19a-25b): 101k SoA引擎(按块影子回放) → 一体化 /ws 切流 → 迁移旧测试与清理旧管道
                   │
                   └──→ M4 (Tasks 26-27): 50→200→500 人真实办公内网分级验收与文档收口
```

## Parallelization Opportunities

- **可并行**：M0 发版后，**M1（前端解耦与 WebGL2）** 与 **M2（Go 后端存储/租约/TCP 网格底座）** 完全独立，可双线并行推进；M3 在 `Task 19a–19b` 网格与游动底座就绪后，`Task 20`、`Task 21a`、`Task 21b`、`Task 21c` 四个规则切片可并行开发并各自挂载影子回放测试。
- **必须串行**：`Task 1`（冻结基线）必须在性能优化改动前跑完；`Task 2–3`（热更新铺路）必须先于后续任何大版本发版；`Task 12 → 13 → 14 → 15 → 16` 必须按底层到上层推进；`Task 23`（全量 5,006 鱼影子回放 0 差异）必须过关后才能执行 `Task 24`（切流）与 `Task 25a–25b`（迁移测试与清理旧管道）。

## Phase & Task Index（共 34 个细粒度 S/M 任务，详情见 [todo.md](todo.md)）

### Phase M0: 冻结基线、升级铺路与止血（`update-runway`）
- [x] Task 1: 冻结四段性能基线与 50 并发拉包测量脚本（改动前先锁定参照）
- [x] Task 2: 放宽热更新白名单、默认锁定官方仓库与内置 `www/release.sig` 轻量验签
- [x] Task 3: 热更新三段式正式路径交接重启与事务落盘重试加固
- [x] Task 4: `/download.zip` 零重压缩预缓存模板、单路由写超时与并发连接清理
- **Checkpoint M0-A**: Go 启动器热更新、签验与并发分发验收
- [x] Task 5: 前端 4 处精确止血（双代 TTL `seen`、全员支持时稳定选主/混合版本沿用旧规则、回声查表、含 `fish-sprites.js` 高分屏 2D 合批）
- **Checkpoint M0-Complete**: M0 构建、双平台 CI 与对比基线验收

### Phase M1: 前端拆解与 WebGL2 统一渲染（`webgl-viewport`）
- [x] Task 6a: 拆出 `viewport-controller.js`、增量 `store.js` 并去除画布上方 `backdrop-filter`
- [x] Task 6b: 虚拟化高频面板（我的鱼/聊天/鱼谱）并同步 `ui-contract` 与发行检查
- [x] Task 7: 实现多页动态 RGBA 光栅字形图集（全量汉字、组合字与彩色 Emoji，epoch 回收）
- [x] Task 8: 建立纯视图渲染契约、实现 WebGL2 2D 实例化渲染器与局部网格命中
- **Checkpoint M1-A**: WebGL2 2D、字形图集、纯视图契约与 UI 虚拟化验收
- [x] Task 9a: 实现 WebGL2 3D 静态场景层（10 带海床、~580 多面体岩石、焦散、光柱、水尘）
- [x] Task 9b: 实现 WebGL2 3D 动态实体层（果冻拼豆、柔性连桥、挤出立体字、波浪与减弱动态）
- [x] Task 10: 接入双 Canvas CPU 2D/3D 自动回退、6000×606 CPU 全景合影与帧率滑杆协同
- [x] Task 11: 补齐三浏览器 WebGL2/CPU 软绘回归并接入 CI（Chromium/Edge 与双平台 CI 全绿；无界面 Firefox 153 SWGL 限制待实体机补测）
- **Checkpoint M1-Complete**: M1 2D/3D <2ms 帧时与全降级验收

### Phase M2: Go 多租户原生存储与 TCP 39241 底座（`native-storage-net`）
- [x] Task 12: 实现 `internal/crypto`（raw 64B P-256 验签、JWK→`actorId`、未压缩 JSON 归档 SHA-256）
- [x] Task 13: 实现 `internal/store`（带 `commitSeq` 原子快照、CRC32 追加 WAL 与原字节 `.gz` 冷归档）
- [x] Task 14: 实现 `internal/profile` 目录文件锁、多租户隔离、次要身份认领入口与流式 `tide-backup-1`
- **Checkpoint M2-A**: 原生密码学校验、WAL 断电恢复与多租户隔离验收
- [x] Task 15: 引入 `coder/websocket` 实现 `/ws`、精简在线租约（含休眠双钟保护）与 240h 持久化复活
- [x] Task 16: 实现幂等 IndexedDB 冻结校验原子迁移接口（`/local/migrate` 与前端迁移器）
- [x] Task 17: 实现复用 TCP 39241 二进制连接池与动态多网卡 `YL1` 选址修复
- [x] Task 18: 实现度 6–8 弹性去重网、缺失拉补、守护进程选主与 500 进程本地同步压测
- **Checkpoint M2-Complete**: M2 原生后端底座与 500 进程压测验收

### Phase M3: 全栈 Go 101×1000 SoA 模拟引擎与一体化切流（`go-soa-engine`）
- [x] Task 19a: 实现 101×1000 网格、稀疏重叠溢出表、地形、BFS 造景距与 UTF-16 码点 FNV-1a
- [x] Task 19b: 实现 8 方向增量前沿游动、轮廓共享、旧小数坐标冷分支与游动影子回放
- [x] Task 20: 实现进食冷却、饥饿/抑郁掉块、公母繁殖鱼谱与精准运动统计（附影子回放）
- **Checkpoint M3-A**: Go 网格、游动、进食繁殖单步性能（<0.8ms）与影子核对验收
- [x] Task 21a: 实现创世初始鱼、海草生长摇摆、生态密度调节与气泡（附影子回放）
- [x] Task 21b: 实现抑郁抽签康复、NPC 食肉鱼、海底火山与 2,000 岩石（附影子回放）
- [x] Task 21c: 实现熟鱼重逢、常去造景、天气浮游、六大彩蛋、8 随机事件与 3 大异象（附影子回放）
- [x] Task 22a: 实现配额账本、推广奖励、造景编辑全规则与 UAX #29 聊天沉积（`rivo/uniseg`）
- [x] Task 22b: 实现完整业务级 `MergeWorld`、240h 湮灭与旧根复活纠错
- [x] Task 23: 跑通全量真实 5,006 鱼两步验收（Step A 0 差异等价 + Step B `WORLD_RULES` 升级与 4 项规则修复）
- **Checkpoint M3-B**: 全量 5,006 鱼单步 <1.5ms/P99 <3ms 与影子回放零差异验收
- [x] Task 24: 一体化 `/ws` 切流（二进制增量帧、位姿流与只读查询契约）切由 Go 引擎权威驱动
- [x] Task 25a: 建立旧测试覆盖映射并迁移/替换强绑定旧内部模块的 CI 与单元测试
- [x] Task 25b: 清理废弃前端管道与 `native/*.c` WASM 链（保留 60B 占位文件保旧 C# 直升 CI）
- **Checkpoint M3-Complete**: M3 端到端全量回归、Linux `-race` 与双平台发布包验收（PR #27 CI 全绿）

### Phase M4: 真实办公内网分级验收（`lan-rollout`）
- [ ] Task 26: 50→200→500 人真实办公内网分级压测与混沌验收（本机分级压测与多进程集群验收已完成，待真实企业多机内网现场试跑）
- [x] Task 27: 收口产品文档与发布清单（按实测决定是否将播树剪枝/视口推流纳入 V2）
- **Checkpoint M4-Final**: 工程与双平台 CI 门禁已达标；待真实企业内网多机现场试跑与人类审核推广

## Risks and Mitigations

| 风险 | 影响 | 应对措施 |
| --- | --- | --- |
| **老版本 C# / Go 启动器拒收瘦身前端更新包** | 高 | M0 `Task 2` 放宽 Go 白名单并先发过渡版；M3 `Task 25b` 保留 60 B `network.js`/`storage.js` 空占位文件保 Windows C# 直升 CI 全绿 |
| **热更新正式路径重启出现二次断流或改写 `join.json`** | 高 | `Task 3` 采用三段交接（`--handoff-final` 8s 重试 + 跳过 `loadJoin`），正式进程未就绪前保留回滚备份，失败自动回退 |
| **M3 删除旧模块破坏承诺保留的 CPU 2D/3D 软绘** | 高 | M1 `Task 8` 先建立独立纯视图渲染契约并剥离 CPU 渲染对 `engine.js`/`simulation-rows.js` 的引用 |
| **Go SoA 模拟与旧规则漂移或 `0 差异` 目标冲突** | 高 | 随 `Task 19–22` 分块跑影子回放，且将「旧规则等价验收」与「v2 规则修复升级」拆为两步独立验收 |
| **多进程测试撞毁全局 `%LOCALAPPDATA%` WAL** | 中 | `Task 14` 为 Profile 目录加 OS 文件锁，非默认端口（`!=39241`）自动端口隔离目录，支持 `--data-dir` |
| **Windows 本地无 gcc 无法跑 `go test -race`** | 中 | 本地 Windows 跑 `go test ./...`，Linux CI（`ubuntu-latest` + `CGO_ENABLED=1`）设为强制 `go test -race ./...` 门禁 |
