# Capability Map: 鱼来改良路线 B'（全栈 Go 原生节点 + 薄 WebGL2 视口）

本图作为「改良路线 B'」跨模块架构演进的顶层索引。每个模块均可独立验收、独立发版与独立回滚，依赖严格单向无环，且 **M2 与 M3 之间不写一次性过渡网桥，实现真正的零返工**。

| Module id | 职责范围 | 依赖 | 对应阶段 |
| --- | --- | --- | --- |
| `update-runway` | 固化基线、热更新铺路与止血：先冻结可复现性能基线；放宽更新必需文件白名单、锁定默认 GitHub 仓库与内置 `www/release.sig` 轻量单公钥 Ed25519 验签（天然贯通同事传包）、正式目录三段交接重启、`/download.zip` 零重压缩预缓存流式分发、前端 4 处低成本止血（含高分屏精灵图缩放修复） | — | M0 |
| `webgl-viewport` | 前端解耦与 GPU 渲染：拆解 147KB `app.js`、建立脱离 `engine.js` 的纯视图渲染契约、虚拟化高频面板、WebGL2 统一 2D/3D 实例化渲染 + 多页动态 RGBA 光栅字形图集、双 Canvas 完整保留 2D/3D CPU 软件绘制兜底、6000×606 CPU 分片全景合影与局部网格命中 | `update-runway` | M1 |
| `native-storage-net` | Go 多租户原生底座（独立交付，不强行桥接旧 JS 模拟）：`internal/crypto`（raw 64B P-256 验签与原字节归档 SHA-256）、`internal/store`（带提交序号的二进制快照 + CRC32 追加 WAL + 原字节冷归档段）、`internal/profile`（目录文件锁、多租户隔离、流式 `tide-backup-1` 兼容、本地 `/ws`、精简在线租约与幂等 IndexedDB 迁移工具）、`internal/mesh`（复用 TCP 39241 二进制连接池、动态多网卡 `YL1`、度 6–8 弹性去重网与 500 进程压测） | `update-runway` | M2 |
| `go-soa-engine` | 全栈 Go 扁平内存模拟内核与一次性切流：101×1000（101,000 格）常驻 SoA 数组 + 重叠溢出表 + 码点 FNV-1a + UAX #29 字素切分、按子系统逐块影子回放零差异验收、完整业务世界合流、经 `/ws` 一次性完成存储+网络+模拟同步切流，并清理前端废弃管道（保留 2 个极小占位文件兼容旧 C# 直升 CI） | `native-storage-net`, `webgl-viewport` | M3 |
| `lan-rollout` | 真实办公内网分级压测与收口：50→200→500 人跨网段/低配核显/三浏览器混连与混沌验收，按实测数据决定是否追加播树剪枝或视口分区推流 | `go-soa-engine` | M4 |

## 依赖与构建顺序

```text
update-runway (M0)
   ├── webgl-viewport (M1) ──────────┐
   └── native-storage-net (M2) ──────┼──→ go-soa-engine (M3) ──→ lan-rollout (M4)
```

- **推荐串行发版顺序**：`update-runway (M0)` → `webgl-viewport (M1)` → `native-storage-net (M2 后端底座验收)` → `go-soa-engine (M3 一体化切流)` → `lan-rollout (M4)`
- **可并行窗口**：`M0` 发版后，`M1`（前端渲染与 UI 拆解）与 `M2`（Go 后端存储/多租户/TCP 网格底座）完全正交，可并行开发。
- **主规格入口**：[SPEC-route-b-prime.md](SPEC-route-b-prime.md)
- **实施计划与任务清单**：[../tasks/plan.md](../tasks/plan.md) · [../tasks/todo.md](../tasks/todo.md)
