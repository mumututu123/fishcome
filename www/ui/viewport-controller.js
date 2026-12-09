import { CONFIG, bounds } from '../engine.js';
import { wrapX } from '../geography.js';

export class ViewportController {
  constructor({ canvas, toolsEl, inspectorEl, renderer, getWorld, getMode, onPlace, onPreview, onDragMove, onClick, onZoom, onCancelMode, onSyncView, window: win = globalThis.window, ResizeObserver: Observer = globalThis.ResizeObserver }) {
    Object.assign(this, { canvas, toolsEl, inspectorEl, renderer, getWorld, getMode, onPlace, onPreview, onDragMove, onClick, onZoom, onCancelMode, onSyncView, win });
    this.listeners = [];
    const listen = (target, type, callback, options) => { target.addEventListener(type, callback, options); this.listeners.push(() => target.removeEventListener(type, callback, options)); };
    this.invalidateLayout();
    if (Observer) {
      this.observer = new Observer(() => { this.invalidateLayout(); this.onSyncView?.(); });
      for (const element of [toolsEl, inspectorEl]) if (element) this.observer.observe(element);
    }
    listen(win, 'resize', () => { this.invalidateLayout(); this.onSyncView?.(); });
    listen(win, 'blur', () => this.abortDrag());
    listen(canvas, 'contextmenu', event => { event.preventDefault(); this.abortDrag(); this.onCancelMode?.(); });
    listen(canvas, 'pointerdown', event => this.pointerDown(event));
    listen(canvas, 'pointermove', event => this.pointerMove(event));
    listen(canvas, 'pointerup', event => this.pointerUp(event));
    for (const type of ['pointercancel', 'lostpointercapture']) listen(canvas, type, event => this.abortDrag(event.pointerId));
    listen(canvas, 'wheel', event => { event.preventDefault(); renderer.zoom(renderer.scale * (event.deltaY < 0 ? 1.1 : .9)); this.onZoom?.(); }, { passive: false });
  }

  invalidateLayout() {
    const tools = this.toolsEl?.getBoundingClientRect() || { right: 0 }, inspector = this.inspectorEl?.getBoundingClientRect() || { left: this.win.innerWidth, bottom: 0 };
    const { innerWidth: width, innerHeight: height } = this.win;
    this.rect = width <= 700 ? { left: tools.right + 12, right: width - 16, top: Math.max(120, inspector.bottom + 16), bottom: height - 100 }
      : { left: tools.right + 20, right: Math.max(tools.right + 160, inspector.left - 20), top: 128, bottom: height - 52 };
  }
  getObservationRect() { return this.rect; }
  isDragging() { return !!this.drag; }

  pointerDown(event) {
    if (event.button !== 0 || this.drag) return;
    const mode = this.getMode?.();
    if (mode) { this.onPlace?.(mode, this.renderer.point(event.clientX, event.clientY)); return; }
    const { x, y } = this.renderer.camera;
    this.drag = { id: event.pointerId, startX: event.clientX, startY: event.clientY, x, y, moved: false };
    this.canvas.setPointerCapture(event.pointerId);
  }

  pointerMove(event) {
    const mode = this.getMode?.(), renderer = this.renderer;
    if (mode) {
      const p = renderer.point(event.clientX, event.clientY), b = bounds(mode.cells || []);
      renderer.preview = { ...mode, x: mode.kind === 'food' ? p.x : wrapX(p.x - b.minX), y: mode.kind === 'food' ? 0 : p.y - b.minY };
      if (mode.kind === 'fish') renderer.preview.valid = this.getWorld().canOccupy({ id: '', x: renderer.preview.x, y: renderer.preview.y, facing: 1 }, mode.cells);
      this.onPreview?.(renderer.preview); this.onSyncView?.();
    } else if (this.drag?.id === event.pointerId) {
      const drag = this.drag, s = renderer.cell * renderer.scale;
      renderer.camera.x = wrapX(drag.x - (event.clientX - drag.startX) / s);
      renderer.camera.y = Math.min(CONFIG.depth, Math.max(0, drag.y - (event.clientY - drag.startY) / s));
      drag.moved ||= Math.hypot(event.clientX - drag.startX, event.clientY - drag.startY) > 4;
      this.onDragMove?.(drag.moved);
    }
  }

  abortDrag(id = this.drag?.id) {
    if (!this.drag || this.drag.id !== id) return;
    this.drag = null;
    if (this.canvas.hasPointerCapture(id)) this.canvas.releasePointerCapture(id);
  }

  pointerUp(event) {
    if (this.drag?.id !== event.pointerId) return;
    const click = !this.drag.moved;
    this.abortDrag(event.pointerId);
    if (click) this.onClick?.(event.clientX, event.clientY);
  }

  dispose() {
    this.abortDrag(); this.observer?.disconnect();
    for (const stop of this.listeners) stop(); this.listeners = [];
  }
}
