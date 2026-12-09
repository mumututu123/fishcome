# Spec: Phase M2 — Go 多租户原生存储与 TCP 39241 底座（`native-storage-net`）

> 上级总规格：[SPEC-route-b-prime.md](SPEC-route-b-prime.md) · 任务清单：[../tasks/todo.md](../tasks/todo.md#L343-L517)
> 原则：严格 YAGNI、零 CGO（`CGO_ENABLED=0`）、仅在 Task 15 引入唯一第三方 Go 依赖 `github.com/coder/websocket`；M2 交付独立验证通过的 Go 后端底座，不写一次性 JS↔Go 过渡网桥，待 M3 一次性切流。

## 1. 模块边界与目录结构

```text
internal/crypto/       (Task 12) 纯标准库 P-256 raw 64B 签名验签 + 原字节归档 SHA-256
internal/store/        (Task 13) 单 Profile 事务存储：commitSeq 原子快照 + CRC32 WAL + 原字节 .gz 归档
internal/profile/      (Task 14 & 15) OS 目录文件锁、多租户隔离、流式 tide-backup-1、精简在线租约与 240h 休眠/复活
internal/mesh/         (Task 17 & 18) 复用 39241 二进制帧池、度 6–8 弹性去重网、拉取补缺与守护进程选主
launcher/ws.go         (Task 15) 本机 /ws 通道（IsLoopback + Host + Origin 校验）
launcher/migrate.go    (Task 16) 幂等 /local/migrate IndexedDB 原子迁移入口
launcher/invite.go     (Task 17) 动态刷新活跃局域网网卡，过滤 WSL/Docker/Hyper-V/APIPA
www/ui/migrate.js      (Task 16) 前端冻结写、分片上传迁移与保留只读 IDB 备份
```

## 2. 切片契约

### 切片 M2-1（Task 12 + Task 13）：密码学原语与原生事务存储

#### 2.1 `internal/crypto`
- **零第三方依赖**，仅用 Go 标准库（`crypto/ecdsa`, `crypto/elliptic`, `crypto/sha256`, `encoding/base64`, `encoding/hex`, `compress/gzip`, `encoding/json`）。
- **JWK P-256 与 `ActorID`**（历史对照原 `www/storage.js:181`，M3 切流后该文件已退役为 31 B 兼容占位，现由 `internal/crypto` 权威承接）：
  - `JWK`：`kty: "EC"`, `crv: "P-256"`, `x`, `y`（Base64URL 无填充，解码后各 32 字节；私钥额外含 `d`）。
  - `ActorID(pub JWK) (string, error)`：校验 `crv == "P-256"` 且坐标在曲线上，返回 `hex(sha256(fmt.Sprintf("%s:%s:%s", jwk.Crv, jwk.X, jwk.Y)))`（64 位小写十六进制）。
- **IEEE P1363 raw 64 字节 `(r || s)` ECDSA P-256 签名与验签**（100% 匹配 WebCrypto `crypto.subtle.sign/verify`）：
  - `SignRaw(priv *ecdsa.PrivateKey, payload []byte) ([]byte, error)`：对 `sha256(payload)` 签名并定长填充输出 64 字节 `r(32B) || s(32B)`。
  - `VerifyRaw(pub *ecdsa.PublicKey, payload, sig []byte) bool`：要求 `len(sig) == 64`，直接对**原始字节流**验签，绝不重新编码或重排 JSON 键序。
  - `VerifySignedEnvelopeBytes(rawEnvelopeJSON []byte) (EnvelopeMeta, bool)`：支持从原始 JSON 对象中按原字节提取去 `signature` 字段后的原始签名负载或直接校验 `(payloadBytes, rawSig64)`，同时校验 `actor`、`from[:16] == actor[:16]`、`len(id) == 36` 与 `ActorID(key) == actor`（历史对照原 `www/storage.js:192-206`）。
- **归档原字节校验**（100% 匹配 `www/archive.js:139-165`）：
  - `ArchiveHash(uncompressedJSON []byte) string`：`hex(sha256(uncompressedJSON))`。
  - `VerifyArchiveGzip(gzipBytes []byte, expectedID string, expectedRawSize int) (uncompressed []byte, err error)`：流式解压并强制上限 `min(expectedRawSize, 1024*1024)` 防 gzip 炸弹，核对解压后字节长与 `ArchiveHash(uncompressed) == expectedID`。

#### 2.2 `internal/store`
- 单 Profile 目录下文件布局：
  - `snapshot.bin`（主快照，带单调 `commitSeq uint64`，写入走 `snapshot.bin.tmp -> Sync -> Rename`，旧版备份 `snapshot.prev.bin` 仅在轮替时保留一份用于损坏回退）
  - `wal-<gen>.log`（追加帧，帧格式 `[u32 len][u32 crc32][u64 seq][u8 kind][payload]`，大端序；CRC32 覆盖 `[seq][kind][payload]`）
  - `archives/<sha256>.gz`（原字节 `.gz` 透传写入 `tmp -> Sync -> Rename`，绝不重压缩）
- 核心操作：
  - `Open(dir string) (*Store, error)`：加载最新有效快照（若主快照损坏则报警并回退 `snapshot.prev.bin`），按序重放 `seq > snapshot.CommitSeq` 的 WAL 帧；严格区分**文件末尾未写完残帧**（安全截断并恢复）与**文件中间损坏/篡改帧**（标记 `Corrupted` 报警并返回最近有效快照，不静默吞掉）。
  - `Append(kind uint8, payload []byte, durable bool) (uint64, error)`：
    - `durable == true`（资产变更：造鱼/造景/投食/聊天/归档/退网）：走 ≤50ms 组提交批量 `Sync()` 后返回；
    - `durable == false`（被动游动）：写入缓冲，异步刷盘。
  - `Compact(commitSeq uint64, snapshotPayload []byte) error`：切入下一代 `wal-<gen+1>.log` 后在后台原子写入新快照并清理旧 WAL，压实期间 `Append` **0 ms 阻塞**。
  - `PutArchiveRaw(id string, rawGzip []byte, expectedRawSize int) error` / `GetArchiveRaw(id string) ([]byte, error)`：经 `internal/crypto.VerifyArchiveGzip` 核验后原字节落盘并原样读出。
  - `Close() error`：冲刷缓冲、同步并安全关闭句柄。

### 切片 M2-2（Task 14 + Task 15 + Task 16）：多租户 Profile、租约与 `/ws` + 幂等迁移
- `internal/profile`：目录布局、Windows `LockFileEx` / Unix `flock` 跨进程文件锁、非 39241 端口自动隔离、流式 `tide-backup-1` 读写（30 天大归档峰值内存 < 16 MB）、`onlineLease`（5s 普通/20s 热更新宽限 + >90s 休眠防刷）与 `worldDeadline`（240h 湮灭 + `prior-world.snap` 旧根复活）。
- `launcher/ws.go`：引入 `github.com/coder/websocket`，校验 `IsLoopback + Host + Origin`。
- `launcher/migrate.go` + `www/ui/migrate.js`：幂等 `/local/migrate` 校验写入，保留原 IndexedDB 只读不删。

### 切片 M2-3（Task 17 + Task 18）：复用 TCP 39241 二进制池、多网卡邀请码与 500 节点压测
- `internal/mesh`：`Upgrade: fishcome-p2p/1` 二进制帧 `[u32 len][u8 kind][payload]`，度 6–8 弹性拓扑，O(1) 120s 分代去重，缺失拉取补缺，在线守护进程选主；500 节点压测满足单节点 < 300 KB/s、扩散 P99 < 150 ms、杀 20% 节点 5 秒内自愈切主。
- `launcher/invite.go`：动态刷新活跃网卡并过滤 WSL/Docker/Hyper-V/APIPA。
