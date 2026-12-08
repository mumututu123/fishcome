# Spec: Phase M1 — 前端拆解与 WebGL2 统一渲染（`webgl-viewport` 模块契约）

> 上级总规格：[SPEC-route-b-prime.md](SPEC-route-b-prime.md) · 任务清单：[../tasks/todo.md](../tasks/todo.md#L148-L338)

## 1. 模块分层与硬边界（零返工前提）

```text
www/app.js                （薄装配层：启动、网络、世界周期，不直接做高频全表扫描与画布事件细节）
  ├── www/ui/
  │   ├── store.js               （Task 6a：增量 UI 视图状态、缓存鱼录/我的鱼/分组/余额/进食）
  │   ├── viewport-controller.js （Task 6a：拖拽/缩放/点击/预览/observationRect ResizeObserver 缓存）
  │   └── panels.js              （Task 6b：我的鱼虚拟滚动+共享缩略图、聊天增量追加、鱼谱版本号判脏）
  └── www/render/
      ├── glyph-atlas-rgba.js    （Task 7：多页 2048×2048 RGBA8 光栅字形图集，本帧 epoch 回收）
      ├── view-adapter.js        （Task 8：纯数据视图快照契约，零 import engine.js / simulation-rows.js）
      ├── hit-grid.js            （Task 8：视口局部网格命中 + 4 帧插值位姿 + 实体归属版本校验）
      ├── webgl2-renderer.js     （Task 8：WebGL2 2D 实例化管线 + 3D 组合调度）
      ├── webgl2-3d-scene.js     （Task 9a：10 带海床、~580 块多面体岩石、焦散、光柱、3 层水尘）
      ├── jelly-shader.js        （Task 9b：果冻拼豆片元解析透光/高光/鱼眼发光与波浪摆动着色器）
      ├── webgl2-3d-entities.js  （Task 9b：实例化果冻拼豆、柔性连桥、造景圆拼豆与 3D 挤出字）
      └── index.js               （Task 10：双 Canvas 隔离切换 WebGL2 / CPU 2D-3D 回退 + 6000×606 CPU 合影）
```

### 硬不变量（任何切片不得违背）
1. **无 `engine.js` 强耦合**：`www/render/view-adapter.js`、`www/render/glyph-atlas-rgba.js`、`www/render/hit-grid.js`、`www/render/webgl2-*.js`、`www/render/jelly-shader.js` **严禁** `import` `engine.js` 或 `simulation-rows.js`。
2. **双 Canvas 上下文隔离**：绝不在同一个 `<canvas>` 上混取 `webgl2` 与 `2d` 上下文；降级或 `webglcontextlost` 必须切换到独立的 CPU `<canvas>`，并暴露显式 `dispose()` 释放纹理、Buffer、ResizeObserver、Worker 与监听器。
3. **不破坏既有外部契约**：`window.tide` 诊断契约、DOM ID 与交互语义（快捷键、投放预览、观察跟随、鱼谱缩放拖拽、聊天室、6000×606 合影）100% 保留。
4. **单页测试与发布一致**：`tests/ui-contract.test.mjs` 必须扫描 `www/app.js` 与 `www/ui/*.js` 全部 `$('...')` 元素引用。

---

## 2. 切片接口契约

### 切片 M1-1（Task 6a + Task 6b）：前端拆解与 UI 虚拟化

#### 2.1 `www/ui/store.js`
- `export class SeaViewStore`:
  - `bindWorld(world, actor)`: 切换/绑定世界实例与当前玩家 `actor`，标记全量失效并递增 `catalogVersion` / `membershipVersion`。
  - `onSimulationChanged(world, patch, origin, merge)`: 订阅 `subscribeSimulationChanges`；**纯游动补丁（仅 `fishes` 位置/朝向/行程变动、无增删鱼且无 `ops`/`breeding`/`chars` 变更）绝不使 `catalog`、`myFishes`、`fishGroups` 失效**！仅当出现以下变化时按需递增对应版本号或局部失效：
    - `patch == null` 或 `merge` 涉及表结构变动 → 标记对应表脏；
    - `patch.tables?.fishes?.remove?.length` 或新增鱼 ID → 失效 `myFishes` & `catalog` 并递增 `catalogVersion`；
    - `patch.tables?.ops` / `breeding` / `archives` → 失效 `catalog` & `wallet` 并递增 `catalogVersion`；
    - `patch.tables?.chars` → 失效 `fishGroups` / `sceneCells` 缓存；
    - `patch.tables?.scenes` → 失效 `sceneCount` 缓存。
  - `getCatalog(world)`: 返回缓存的 `Map`（仅在脏时调用 `fishCatalog(world.data)` 重建），并暴露只读 `catalogVersion`（单调整数，供鱼谱判脏彻底取代 `JSON.stringify`）。
  - `getMyFishes(world, actor)`: 缓存当前玩家存活鱼列表（仅在脏时重建）。
  - `getFishGroups(world)` / `getFishCells(world, fishId)`: 缓存 `fishGroups()` 映射，观察面板查单条鱼 `cells` 走 O(1) 缓存而非每次全扫 45,000 `chars`。
  - `getCounts(world)` / `getWallet(world, actor)`: 缓存鱼数、造景数与钱包余额（仅在 `ops`/`archives`/世界切换时重算）。
  - `dispose()`: 取消订阅并释放引用。

#### 2.2 `www/ui/viewport-controller.js`
- `export class ViewportController`:
  - 构造参数：`{ canvas, toolsEl, inspectorEl, renderer, getWorld, getMode, onPlace, onPreview, onDragMove, onClick, onZoom, onCancelMode, onSyncView }`。
  - **零高频回流 `observationRect()`**：用 `ResizeObserver`（以及 `window` `resize`、inspector `hidden` 属性变化通知 `invalidateLayout()`）缓存 `.tools` 和 `#inspector` 的 `BoundingClientRect` 与 `innerWidth`/`innerHeight`；在 240fps 跟随观察鱼循环里 `getObservationRect()` **只读内存缓存，0 次 `getBoundingClientRect()`**！
  - **完整指针生命周期**：在 `canvas` 上统一绑定 `pointerdown`、`pointermove`、`pointerup`、`pointercancel`、`lostpointercapture`、`wheel`、`contextmenu`；任意中断（切窗失焦、触屏手势抢占、丢失捕获）立即安全释放 `dragging` 并归还指针捕获，绝不卡死拖拽状态。
  - `isDragging()` / `invalidateLayout()` / `dispose()`。

#### 2.3 `www/style.css`
- 移除覆盖在海景画布上的 `backdrop-filter: blur(...)`（`.meters`、`.panel`、`dialog::backdrop`），采用略高不透明度的纯色深海面板维持同等清晰度；清理冗余重复样式规则，不改变桌面与移动端布局几何。

#### 2.4 `www/ui/panels.js` & `www/pedigree.js`
- **我的鱼虚拟滚动 + 共享单缩略图画布**（`MyFishPanel`）：
  - 仅渲染当前滚动视口可见范围（加前后少量缓冲项，例如上下各 4 项）的 `.fishCard` 节点；支持点击任意可见或经程序滚动定位的 `.fishCard[data-fish="..."]`（兼容既有测试：数量较少如 `<= 30` 时可视区天然覆盖全部卡片，数量大时如 500 条仅常驻 ~16–24 个 DOM 节点）。
  - 全部缩略图共用 **1 个**离屏/共享 `<canvas>` 光栅化为 `<img>` / `ImageBitmap` 缓存（按鱼形+朝向缓存 DataURL 或按需绘至有限可见卡片的复用品，绝不为 500 条鱼创建 500 个常驻 `<canvas>`）；支持 `dispose()`。
- **聊天室增量追加**（`ChatPanel`）：
  - 新消息到达时仅向 `#chatMessages` 末尾 `append` 新增节点（按最新 `chatLimit` 裁剪头部超出节点），不再整表 `replaceChildren()` 销毁重建 DOM；仅在切换世界、加载更早历史（`earlier=true`）或昵称变更刷新时重排。
- **鱼谱版本号判脏 + 视口裁剪**（`PedigreePanel` + `www/pedigree.js`）：
  - 用 `store.catalogVersion` + `pedigreeFish` + `heirloom` 标识替代 `JSON.stringify([pedigreeFish, [...catalog.values()]...])` 全表序列化判脏。
  - 在 `www/pedigree.js` 对超大规模家谱节点按滚动视口做可见区域裁剪（小规模全绘，保持 `button[data-lineage-fish]` 与缩放/拖拽/无障碍属性 100% 兼容）。
- **契约测试更新**：
  - `tests/ui-contract.test.mjs` 自动扫描 `www/app.js` 与 `www/ui/*.js` 全部 `$('...')` 绑定（无一遗漏）。
  - `tests/browser-release.cjs` 保持全绿。

---

### 切片 M1-2（Task 7 + Task 8）：RGBA 字形图集、纯视图适配层、WebGL2 2D 与局部命中网格
- `www/render/glyph-atlas-rgba.js`: `GlyphAtlasRGBA`（`2048×2048 RGBA8`，最多 8 页，按 DPR 选槽位，本帧 epoch 回收 + 超限批次回调 `onFlush`，支持汉字/扩展字 `𠮷`/组合字 `é`/ZWJ 彩色 Emoji `👨‍👩‍👧‍👦`/`👩‍🚀`，显式 `dispose()`）。
- `www/render/view-adapter.js`: `extractViewSnapshot(worldData, state)` 产出纯数据结构（零引用 `engine.js`/`simulation-rows.js`），统一驱动 WebGL2 与 CPU 兜底。
- `www/render/hit-grid.js`: `HitGrid`（保留最近 4 帧插值位姿与呈现版本号，局部桶查询，命中前校验目标实体仍存在且未换属）。
- `www/render/webgl2-renderer.js`: `WebGL2Renderer`（2D 实例化管线 + 3D 组合入口，5,006 鱼 1080p 单帧 < 2 ms）。

### 切片 M1-3（Task 9a + Task 9b）：WebGL2 3D 静态场景与动态实体
- **纯视图数据扩展（`www/render/view-adapter.js`）**：
  - `ViewSnapshot` 保持 100% 纯可序列化数据（`structuredClone` 通过），新增可选纯字段 `mode`（`'2d' | '3d'`，默认 `'2d'`）、`reducedMotion`（`boolean`，默认 `false`），并在每个鱼运行项保留标量 `cx`/`cy` 供 3D 游动惯性计算（零引用 `engine.js`/`simulation-rows.js`）。
- **字形图集样式扩展（`www/render/glyph-atlas-rgba.js`）**：
  - `acquire(ch, color, pixelSize, glow, onFlush, style = 'plain')` 保持向后兼容，支持 `'plain'`（2D 默认）、`'jellyInk'`（3D 果冻拼豆内嵌描边字，不随豆体拉伸旋转）、`'beadGlyph'`（3D 造景圆拼豆内字）、`'extruded:<material>'`（海草/食物/气泡/纪念碑/异象/吐息/预览 3D 挤出立体字，沿用 8 页图集与 epoch 回收，彻底消除 512 精灵上限）。
- **`www/render/webgl2-3d-scene.js`（Task 9a）**：
  - 静态 VBO 10 带 500×10 透视海床（含地平线剪影与前景阶梯海床）、~580 块带阴影多面体 3D 岩石（按地形签名构建一次，拖动/缩放零 CPU 重建，支持 1000 格周期环绕）。
  - 片元解析天空/深海渐变、海面微光晕、暗角、体积光柱、27 列周期 Voronoi 水面焦散（零冷启动 CPU 卡顿）、波浪水面线与 3 层 GPU 视差水尘，严格遵守 `reducedMotion` 静止开关与显式 `dispose()`。
- **`www/render/jelly-shader.js` + `www/render/webgl2-3d-entities.js`（Task 9b）**：
  - GPU 顶点计算 `jellyPose` + `swimPose` 实例化柔性连桥（圆头胶囊裁剪 `0.38*size`，淘汰 7 万次 CPU `stroke()`）。
  - 片元解析透明果冻拼豆（眼发光晕、软投影、4 段透光径向渐变、底部焦散透光、双侧边缘高光弧、左上镜面高光与动态 `sheen`），叠加仅随躯干弯曲平移的 `'jellyInk'` 字形（文字不拉伸不旋转）。
  - 片元解析造景圆形拼豆（柔光晕、侧壁、斜向面渐变、暗色内凹盘）叠加 `'beadGlyph'` 字形，及非果冻字符 `'extruded:*'` 立体字与 3D 投放预览。
  - 集成至 `WebGL2Renderer`（`mode: '2d' | '3d'` / `setMode()`），2D↔3D 反复切换零显存泄漏，5,006 鱼 1080p 稳态单帧绘制 < 2 ms。

### 切片 M1-4（Task 10 + Task 11）：双 Canvas CPU 兜底、全景合影与回归接入 CI
- **`www/render/index.js`（`SeaRenderHost`）**：
  - **严格双 Canvas 隔离**：WebGL2 主路径运行在独立创建的 `webglCanvas`（插入 `#sea` 之前，`pointer-events: none`，监听 `webglcontextlost`），`#sea` 仅承载交互事件与 CPU 2D/3D 兜底上下文，绝不在同一 `<canvas>` 上混取 `webgl2` 与 `2d`。
  - **自动平滑回退**：无 WebGL2、触发 `webglcontextlost`、渲染抛出不可恢复异常或显式 `?renderer=cpu` 时，释放 WebGL2 资源并移除 `webglCanvas`，切回独立 CPU `Renderer` + 按需加载 `Scene3D`，不中断界面与点击；WebGL2 主路径运行时不启动旧 `render-owner.js` Worker（切换/降级时彻底终止旧 Worker 并收口挂起点击）。
  - **6000×606 全景合影**：`snapshot()` / `snapshotAsync()` 固定走 CPU 离屏 2D 绘制（绕开低配机 4096 纹理上限），`tests/checkpoint-picture.test.mjs` 100% 通过。
  - **帧率与状态契约**：兼容 `app.js` 全部渲染与 1–240fps 帧率滑杆接口；`www/renderer.js` 经 `world-constants.js`/`ambient-view.js`/`view-adapter.js` 解除对 `engine.js` 的直接依赖。
- **回归与 CI（Task 11）**：
  - `tests/browser-webgl2.cjs` 覆盖实页面 WebGL2 2D/3D、强制 `webglcontextlost` 自动切换 CPU 2D/3D 兜底与 `?renderer=cpu` 路径；同步适配 `tests/browser-frame-rate.cjs` 与 `tests/ui-contract.test.mjs`；将 `node tests/browser-webgl2.cjs` 接入 `.github/workflows/check.yml`。
