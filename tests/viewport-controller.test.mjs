import test from 'node:test';
import assert from 'node:assert/strict';
import { ViewportController } from '../www/ui/viewport-controller.js';

function fixture(t) {
  const win = new EventTarget(); Object.assign(win, { innerWidth: 1200, innerHeight: 800 });
  let observer, reads = 0, captured = null, clicks = 0;
  class ResizeObserver { constructor(callback) { observer = callback; } observe() {} disconnect() {} }
  const canvas = new EventTarget(); Object.assign(canvas, { setPointerCapture: id => { captured = id; }, hasPointerCapture: id => captured === id, releasePointerCapture: () => { captured = null; } });
  const rect = value => ({ getBoundingClientRect() { reads++; return value; } });
  const tools = { right: 160 }, inspector = { left: 900, bottom: 400 };
  const controller = new ViewportController({ canvas, toolsEl: rect(tools), inspectorEl: rect(inspector), renderer: { camera: { x: 200, y: 20 }, cell: 18, scale: 1 }, getMode: () => null, onClick: () => clicks++, window: win, ResizeObserver });
  t.after(() => controller.dispose());
  const fire = (type, props = {}) => canvas.dispatchEvent(Object.assign(new Event(type, { cancelable: true }), { button: 0, pointerId: 7, clientX: 100, clientY: 100, ...props }));
  return { controller, win, tools, inspector, fire, observer: () => observer(), reads: () => reads, captured: () => captured, clicks: () => clicks };
}

test('240 observation reads do not measure layout between explicit and observed invalidations', t => {
  const f = fixture(t); assert.equal(f.controller.getObservationRect().left, 180); const initial = f.reads(); assert.equal(initial, 2);
  for (let i = 0; i < 240; i++) assert.equal(f.controller.getObservationRect().right, 880);
  assert.equal(f.reads(), initial);
  f.tools.right = 200; f.observer(); assert.equal(f.controller.getObservationRect().left, 220); assert.equal(f.reads(), initial + 2);
  f.win.innerWidth = 390; f.win.dispatchEvent(new Event('resize')); assert.equal(f.controller.getObservationRect().right, 374);
  f.inspector.bottom = 300; f.controller.invalidateLayout(); assert.equal(f.controller.getObservationRect().top, 316);
});

test('cancel, lost capture and blur abort dragging without a click and permit subsequent input', t => {
  const f = fixture(t);
  for (const type of ['pointercancel', 'lostpointercapture', 'blur']) {
    f.fire('pointerdown'); assert.equal(f.controller.isDragging(), true); assert.equal(f.captured(), 7);
    if (type === 'blur') f.win.dispatchEvent(new Event(type)); else f.fire(type);
    assert.equal(f.controller.isDragging(), false); assert.equal(f.captured(), null);
    f.fire('pointerup'); assert.equal(f.clicks(), 0);
  }
  f.fire('pointerdown'); f.fire('pointerup'); assert.equal(f.clicks(), 1); assert.equal(f.captured(), null);
});
