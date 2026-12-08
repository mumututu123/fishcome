import { Renderer } from '../renderer.js';
import { wrapX } from '../geography.js';
import { WORLD_DEPTH, WORLD_STEP } from '../world-constants.js';
import { ViewSnapshotCache, createLiveTargetValidator, swimPose } from './view-adapter.js';
import { WebGL2Renderer } from './webgl2-renderer.js';

const viewFields = ['camera', 'scale', 'cell', 'width', 'height', 'dpr', 'preview', 'selected', 'selectedCell', 'observedFish', 'frameRate'];

export class SeaRenderHost {
  constructor(inputCanvas, { forceCpu = false, onBackendChange } = {}) {
    this.canvas = inputCanvas;
    this.onBackendChange = onBackendChange;
    this.mode = '2d';
    this.camera = { x: 380, y: 23 };
    this.scale = 1; this.cell = 18;
    this.preview = this.selected = this.selectedCell = this.observedFish = this.frameRate = null;
    this.cache = new ViewSnapshotCache();
    this.revision = 0;
    this.motion = globalThis.matchMedia?.('(prefers-reduced-motion: reduce)');
    this.onMotion = () => { if (this.world) this.draw(this.world); };
    this.motion?.addEventListener('change', this.onMotion);
    this.onResize = () => this.resize();
    window.addEventListener('resize', this.onResize);
    this.onContextLost = event => { event.preventDefault(); this.fallbackToCpu('webglcontextlost'); };
    if (!forceCpu && new URLSearchParams(globalThis.location?.search).get('renderer') !== 'cpu') {
      const surface = this.webglCanvas = document.createElement('canvas');
      Object.assign(surface.style, { position: 'fixed', inset: '0', width: '100%', height: '100%', pointerEvents: 'none' });
      surface.setAttribute('aria-hidden', 'true');
      inputCanvas.before(surface);
      surface.addEventListener('webglcontextlost', this.onContextLost);
      try {
        this.webgl = new WebGL2Renderer(surface);
        inputCanvas.style.opacity = '0';
      } catch { this.removeWebgl(); }
    }
    this.resize();
    if (!this.webgl) this.activateCpu();
  }
  get backend() { return this.webgl ? 'webgl2' : 'cpu'; }
  get scene3d() { return this.mode === '3d' ? (this.webgl ? true : this.cpu?.scene3d) : null; }
  get viewport() { return this.cpu?.viewport; }

  resize() {
    this.width = innerWidth; this.height = innerHeight; this.dpr = Math.min(2, devicePixelRatio || 1);
    if (this.cpu) this.cpu.resize(this);
    if (this.webgl) this.webgl.resize(this);
  }
  zoom(next) { Renderer.prototype.zoom.call(this, next); }
  screen(x, y) { return Renderer.prototype.screen.call(this, x, y); }
  point(x, y) { return Renderer.prototype.point.call(this, x, y); }
  pan(dx, dy) {
    const size = this.cell * this.scale;
    this.camera.x = wrapX(this.camera.x - dx / size);
    this.camera.y = Math.max(0, Math.min(WORLD_DEPTH, this.camera.y - dy / size));
  }
  activateCpu() {
    this.canvas.style.opacity = '';
    this.cpu = new Renderer(this.canvas, this);
    this.copyViewToCpu();
  }
  copyViewToCpu() {
    for (const key of viewFields) this.cpu[key] = this[key];
  }
  removeWebgl() {
    this.webglCanvas?.removeEventListener('webglcontextlost', this.onContextLost);
    this.webgl?.dispose();
    this.webglCanvas?.remove();
    this.webgl = this.webglCanvas = null;
    this.canvas.style.opacity = '';
    this.cache.invalidate();
    this.validatedData = null;
  }
  fallbackToCpu(reason) {
    if (this.disposed || this.cpu) return;
    this.removeWebgl();
    this.activateCpu();
    // CPU can present a flat frame immediately while its 3D module loads.
    if (this.mode === '3d') this.setMode('3d').then(() => {
      if (!this.disposed && this.world) this.draw(this.world);
    }).catch(() => {
      if (this.disposed) return;
      this.cpu.scene3d = null; this.mode = '2d'; this.onBackendChange?.('cpu', 'scene3d');
    });
    this.onBackendChange?.('cpu', reason);
    if (this.world) this.draw(this.world);
  }
  async setMode(mode) {
    this.mode = mode === '3d' ? '3d' : '2d';
    if (this.webgl) { this.webgl.setMode(this.mode); return; }
    if (!this.cpu || this.disposed) return;
    if (this.mode === '2d') { this.cpu.scene3d = null; return; }
    if (!this.cpu.scene3d) {
      const { Scene3D } = await import('../scene-3d.js');
      if (!this.disposed && this.mode === '3d' && !this.cpu.scene3d) this.cpu.scene3d = new Scene3D();
    }
  }
  bindWorld(world) {
    if (this.world === world) return;
    this.world = world;
    this.swims = null;
  }
  worldChanged(world, patch, origin, now) {
    this.revision++;
    this.cpu?.worldChanged(world, patch, origin, now);
    if (this.world !== world || origin === 'archive') return;
    if (!patch) this.presentSwims(world);
    else if (Object.hasOwn(patch.values || {}, 'tick')) this.presentSwims(world, patch.swims, now);
  }
  presentSwims(world, directions, now = performance.now(), sickFishIds = world.sickFishIds) {
    this.bindWorld(world);
    this.sickFishIds = sickFishIds;
    if (directions instanceof Map) {
      this.swims = directions.size ? directions : null;
      this.cache.refreshPoses(world.data);
      // Native poses change no character membership. Refresh the CPU spatial
      // query without rebuilding its character indexes.
      this.cpu?.worldChanged(world, { tables: { fishes: {} } });
      this.cpu?.frameFish?.clear();
    } else {
      this.swims = directions?.length ? new Map(directions.flatMap((ids, direction) => (ids || []).map(id => [id, direction]))) : null;
    }
    this.swimStart = now;
  }
  swimProgress(now) { return this.frameRate === null || !this.swims ? 1 : Math.max(0, Math.min(1, (now - this.swimStart) / WORLD_STEP)); }
  fishPose(world, id, now = performance.now()) {
    const fish = world.data.fishes[id], direction = this.world === world ? this.swims?.get(id) : undefined;
    const progress = this.swimProgress(now);
    return fish && direction !== undefined && progress < 1 ? swimPose({ ...fish }, fish, direction, progress) : fish;
  }
  cellIndex(world) { return this.cpu?.cellIndex(world); }
  currentIndex(world) { return this.cpu?.currentIndex(world); }
  applyMerge(world, index, changes) { this.revision++; this.cpu?.applyMerge(world, index, changes); }
  validateTargets() {
    if (this.webgl && this.world && this.validatedData !== this.world.data) {
      this.validatedData = this.world.data;
      this.webgl.setTargetValidator(createLiveTargetValidator(this.validatedData));
    }
  }
  draw(world, now = performance.now()) {
    if (this.disposed) return;
    this.bindWorld(world);
    if (this.webgl) {
      try {
        this.validateTargets();
        const state = Object.fromEntries(viewFields.map(key => [key, this[key]]));
        const snapshot = this.cache.extract(world.data, { ...state, mode: this.mode, reducedMotion: this.motion?.matches,
          revision: this.revision, sickFishIds: this.sickFishIds, swims: this.swims, swimProgress: this.swimProgress(now), now: Date.now() });
        const grid = this.webgl.hitGrid, slot = grid.next;
        this.webgl.draw(snapshot, now);
        const frame = grid.frames[slot];
        if (grid.next !== slot && frame) this.recordFrame(world, frame.paintedLeft, frame.paintedTop, frame.paintedSize,
          frame.count ? frame.cells[0] : null, frame.owners[0], frame.coordinates);
      } catch { this.fallbackToCpu('draw'); }
      return;
    }
    this.copyViewToCpu();
    this.cpu.cellIndex(world);
    this.cpu.swims = this.swims; this.cpu.swimStart = this.swimStart;
    this.cpu.draw(world, now);
    this.recordFrame(world, this.cpu.paintedLeft, this.cpu.paintedTop, this.cpu.paintedSize,
      this.cpu.paintedFish[0]?.id, this.cpu.paintedFishOwners[0], this.cpu.paintedCoordinates);
  }
  recordFrame(world, left, top, size, cellId, fishId, coordinates) {
    const cell = world.data.chars[cellId], fish = world.data.fishes[fishId];
    const end = cell && fish && this.screen(fish.x + fish.facing * cell.x, fish.y + cell.y);
    this.lastFrame = { tick: world.data.tick, at: performance.timeOrigin + performance.now(), left, top, size,
      mode: this.scene3d ? '3d' : '2d', backend: this.backend,
      firstFishScreen: end ? { x: coordinates[0], y: coordinates[1], atFishPosition: Math.hypot(end.x - coordinates[0], end.y - coordinates[1]) < .001 } : undefined };
  }
  hit(x, y, options) {
    this.validateTargets();
    return this.webgl ? this.world ? this.webgl.hit(x, y, options) : null : this.cpu?.hit(x, y) ?? null;
  }
  snapshot(world) { return (this.snapshotPainter ??= new Renderer(null)).snapshot(world); }
  snapshotAsync(world) { return (this.snapshotPainter ??= new Renderer(null)).snapshotAsync(world); }
  dispose() {
    if (this.disposed) return;
    this.disposed = true;
    window.removeEventListener('resize', this.onResize);
    this.motion?.removeEventListener('change', this.onMotion);
    this.removeWebgl();
    this.cpu?.dispose(); this.snapshotPainter?.dispose();
    this.cpu = this.snapshotPainter = this.world = this.swims = null;
  }
}
