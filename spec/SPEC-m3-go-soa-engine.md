# Spec: Phase M3 — 全栈 Go 101×1000 SoA 模拟引擎与一体化切流（`go-soa-engine`）

> 上级总规格：[SPEC-route-b-prime.md](SPEC-route-b-prime.md) · 任务清单：[../tasks/todo.md](../tasks/todo.md#L521-L812)
> 原则：严格 YAGNI、零 CGO（`CGO_ENABLED=0`）、仅在 Task 22a 引入唯一新增纯 Go 依赖 `github.com/rivo/uniseg`；每块子系统完成后立即对照 JS 跑影子回放，先保证 Step A 旧规则 0 差异，再独立执行 Step B `WORLD_RULES` 升级与 4 项既定缺陷修复，最终经 `/ws` 一次性切流并清理旧前端模拟管道（保留 2 个 ~30 B C# 热更新兼容占位文件）。

## 1. 模块边界与目录结构

```text
internal/sim/
├── grid.go / hash.go / terrain.go       (Task 19a) 101×1000 扁平网格、0xFFFF 稀疏重叠表、周期折线地形、UTF-16 FNV-1a
├── hull.go / swim.go                    (Task 19b) 共享 HullPool、8 方向增量前沿游动、转身扫格、小数坐标冷分支
├── feeding.go / breeding.go / status.go (Task 20)  视野寻食/争食/60m 冷却、24h 饥饿掉块、公母繁殖/鱼谱、北京时间运动统计
├── genesis.go / seaweed.go / ecology.go / bubbles.go (Task 21a) 创世、海草生长/摇摆/枯萎、31×31 生态密度、气泡（200h < 15ms）
├── depression.go / predator.go / volcano.go          (Task 21b) 抑郁抽签/康复、4 条食肉鱼、海底火山凝岩（离线不补演）
├── life.go / random_events.go / legends.go           (Task 21c) 熟鱼/常去造景/天气/浮游/彩蛋/8 随机事件/3 大异象
├── ledger.go / scenery.go / chat.go                  (Task 22a) 配额账本、推广奖励、P-256 人工操作、造景全操作、UAX #29 聊天沉积
├── merge.go / annihilation.go                        (Task 22b) 业务级 MergeWorld、240h 湮灭与旧根复活纠错
├── shadow_test.go                                    (Task 23)  Step A 100 步 5,006 鱼 0 差异回放 + Step B v2 规则验收
└── delta.go                                          (Task 24)  紧凑二进制增量帧（≤15 KB/步）与本地位姿流编码
internal/profile/runtime.go                           (Task 24)  组装 sim + store + mesh，驱动多租户实时推进
launcher/ws.go                                        (Task 24)  经 /ws 向视口推流 + 轻量只读查询与命令接口
www/render/binary-feed.js & www/app.js                (Task 24)  一次性切流并激活 www/ui/migrate.js，保 window.tide 契约
```

## 2. 权威核心契约（逐切片）

### 切片 M3-1（Task 19a + Task 19b）：101×1000 网格、哈希、地形与游动
1. **网格常量**：`WorldWidth = 1000`, `WorldDepth = 101`（`y ∈ [0, 100]` 含 `y = 100` 纪念碑行）, `GridCells = 101000`, `FoodBitWords = 1579`, `OwnerEmpty = 0`, `OwnerOverlap = 0xFFFF`。
2. **`Overlaps` 稀疏溢出表**：多条历史/合流重叠鱼落在同一格时，`GridOwner[idx] = 0xFFFF`，真实占有列表存入 `Overlaps[idx]`，移除最后一条重叠鱼后归零或回退单槽位。
3. **`WorldHashUTF16`**（100% 复刻 `www/world-hash.js`）：按 UTF-16 码点（正确合入高/低代理对，孤立代理项保留原码元）执行 `seed = (seed ^ cp) * 16777619`（默认 `seed = 2166136261`）。
4. **地形**：20 个锚点（跨度 50，深度 `80..100`），线性插值后按 JS `Math.round` 口径（半值向正无穷，非 Go `math.Round` 远离零，仅正数等价）生成 1,000 格 `depths`。
5. **游动内核**（历史对照基线为原 `native/swimming.c` + `www/swimming.js`，两者已于 Task 25b 退役，冻结影子基准见 `internal/sim/testdata/shadow-*.json.gz`）：
   - 共享 `HullPool` 预编译相对坐标、行扫区间与 8 方向前沿/离格增量集；
   - `speedX = 2 * width / cellCount`（对应 `CONFIG.speed = 2`），`speedY = 2 * height / cellCount`，`cx/cy` 上限 2；
   - 正常整数坐标单鱼走零分配全速路径（含避障、转身扫格与增量占有更新），5,006 鱼纯游动单步 **< 0.8 ms**；小数坐标与繁殖合体走冷分支，保持旧档语义不变。

### 切片 M3-2（Task 20）：进食、饥饿、繁殖与运动统计
- 严格匹配 `www/engine.js` `step()` 阶段顺序：`processLegends → updatePopulation → finishBreeding → updateEcology → updateSeaweed → updateBubbles → spawnPlankton → updateLife → dissolvePlankton → foodFall/Expire → advanceSwimming → magmaVictims → eatFood → starve → normalizeBreeding → updateContacts`。
- 视野寻食：浅水 20 格、深水 10 格，有抑郁病鱼优先寻找「乐」字；争食按体长降序 → `hash(foodId:fishId)` → 字典序（Step A 匹配 JS `localeCompare` 夹具，Step B 切换 UTF-8）。
- 进食冷却 60 分钟；24h 饥饿掉外轮廓（4-邻域洪泛）并仅保留最大 8-连通块；公母贴合 5s 结伴、1h 合体分裂出生（眼位保障、归属、鱼谱与祖传字 `path`）；北京时间自然日（UTC+8）统计有效游动距离（转头/碰壁/合流纠偏不计）。

### 切片 M3-3（Task 21a + Task 21b）：创世、海草、生态、气泡、抑郁、食肉鱼与火山
- 创世（`www/genesis.js`）：1% 初始海草 + 2–10 条确定性初始鱼，内置账号 `ocean:<root>:<index>`。
- 海草整点发芽/向上生长/2s 摇摆/72–120h 寿命与枯萎脱落；31×31 生态密度反馈；气泡生成与每 25 格扩张；**200h 离线恢复按到期结算（不补演已消失气泡），总耗时 < 15 ms**。
- 全海 ≥300 鱼整点抑郁抽签、每小时掉块与「乐」字康复；>200 鱼最多 4 条 NPC 食肉鱼（视野 24 格）；每 30 分钟 25% 抽签（间隔 ≥6h）火山预警、最多 32 颗「浆」、10 分钟冷却为「岩」（全海上限 2,000 块）；严格遵守全员离线不补演。

### 切片 M3-4（Task 21c + Task 22a）：鱼生社交、天气事件异象与账本/造景/聊天
- 鱼小性格、熟鱼（45s 相处/重逢暗号）、常去造景记忆、3 分钟天气（轻水流/光带/最多 10 颗浮游）、最近 512 条故事、8 种随机事件（6 分钟 45%）与克苏鲁/哥斯拉/幽灵船三大稀有异象（离线不补演、到期先结算消失）。
- 5,006 鱼完整单步中位 **< 1.5 ms**、P99 **< 3 ms**。
- 账本：初始 20 + 在线每小时 +1 + 推广 +10（单新号仅奖一次）；人工操作经 `internal/crypto` 校验 P-256 raw 64B 签名，拒绝改鱼与退款；造景搬动/90°旋转/2×/0.5×/改字/删除及费用碰撞校验；聊天沉积用 `github.com/rivo/uniseg` 按 UAX #29 字素簇拆字保留组合字与 ZWJ 彩色 Emoji。

### 切片 M3-5（Task 22b + Task 23）：完整业务级 `MergeWorld`、两步影子回放与 `WORLD_RULES` 升级
- `MergeWorld`：稳定择优海底、重叠鱼与造景整体移至最近空位、满海保留待安置不丢作品、同身份初始 20 只认一次允许负余额、冲突去重；240h 假湮灭重逢旧根撤销误沉积、恢复聊天并修正纪念卡。
- **Step A**：100 步 5,006 鱼全量影子回放（真实备份/合成夹具，含跨整点、投喂、归档、合流）0 差异通过。
- **Step B**：`www/rules.js` 新增 `"transport": 2`（拒绝旧 WebRTC 客户端并提示升级），独立验收 4 项规则缺陷修复（普通饥饿解除繁殖、抑郁致死补 `cause: 'depression'`、过期食物有界 BFS、UTF-8 排序）。

### 切片 M3-6 & M3-7（Task 24 + Task 25a + Task 25b）：一次性 `/ws` 切流、测试迁移与清理
- `internal/profile/runtime.go` 组装 `sim + store + mesh`；节点间增量帧 ≤ 15 KB（压缩后），本地 `/ws` 推送 < 1 ms。
- 浏览器切换至 `www/render/binary-feed.js`，激活 `www/ui/migrate.js` 首次无损迁移，保留全部交互 UI、诊断、合影与 `window.tide` 契约。
- 迁移受影响 E2E 测试，删除旧前端模拟/复制/锁步/WASM 管道，**保留 `www/network.js` 与 `www/storage.js` 为 ~30 B 注释占位文件**保障旧版 Windows C# 热更新 CI 100% 绿灯。
