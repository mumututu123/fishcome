import { EYES } from './world-constants.js';

export function spriteCanvas() {
  return typeof OffscreenCanvas === 'function' ? new OffscreenCanvas(1, 1) : document.createElement('canvas');
}

export function finishSprite(canvas) {
  return canvas.transferToImageBitmap ? canvas.transferToImageBitmap() : canvas;
}

export function fishRuns(characters, previous) {
  const runs = [];
  let run;
  for (const cell of characters) {
    if (cell.kind !== 'fish') continue;
    if (run?.id !== cell.entity) runs.push(run = { id: cell.entity, cells: [] });
    run.cells.push(cell);
  }
  if (previous) {
    const before = new Map(previous.map(run => [run.cells[0], run]));
    for (let i = 0; i < runs.length; i++) {
      const cells = runs[i].cells, old = before.get(cells[0]);
      if (old?.cells.length === cells.length && cells.every((cell, j) => cell === old.cells[j])) runs[i] = old;
    }
  }
  return runs;
}

export class FishSprites {
  images = new Map();
  pixels = 0;

  get(renderer, run, size, facing) {
    const dpr = Math.max(1, Number(renderer.dpr) || 1);
    const physSize = Math.max(1, Math.round(size * dpr));
    const cached = run.sprite;
    const logical = stamp => {
      if (run.draw?.stamp === stamp && run.draw.size === size) return run.draw;
      const scale = physSize / size;
      return run.draw = { stamp, size, image: stamp.image, left: stamp.left / scale, top: stamp.top / scale,
        drawWidth: stamp.image.width / scale, drawHeight: stamp.image.height / scale };
    };
    if (cached?.image && cached.physSize === physSize && cached.facing === facing && cached.usedAt === renderer.frameTime) return logical(cached);
    const parts = run.cells, first = parts[0];
    const shape = run.shape ??= JSON.stringify(parts.map(c => [c.x - first.x, c.y - first.y, c.ch, c.color]));
    const key = cached?.physSize === physSize && cached.facing === facing ? cached.key : `${physSize}/${facing}/${shape}`;
    let stamp = this.images.get(key);
    if (stamp) {
      if (stamp.usedAt !== renderer.frameTime) {
        stamp.usedAt = renderer.frameTime;
        this.images.delete(key);
        this.images.set(key, stamp);
      }
      run.sprite = stamp;
      return logical(stamp);
    }
    let left = 0, right = 0, top = 0, bottom = 0;
    for (const cell of parts) {
      const dx = (cell.x - first.x) * facing * physSize, dy = (cell.y - first.y) * physSize;
      if (!Number.isFinite(dx) || !Number.isFinite(dy)) return;
      left = Math.min(left, dx); right = Math.max(right, dx);
      top = Math.min(top, dy); bottom = Math.max(bottom, dy);
    }
    const pad = 6;
    const width = Math.ceil(right - left + physSize + 2 * pad);
    const height = Math.ceil(bottom - top + physSize + 2 * pad);
    const maxDim = Math.round(512 * dpr);
    if (width > maxDim || height > maxDim) return;
    const maxPixels = Math.round(2 * 1024 * 1024 * Math.min(4, dpr * dpr));
    // Keep a bounded RGBA sprite budget scaled with DPR. If this view is already full,
    // draw the other fish directly rather than rebuilding them every frame.
    while (this.pixels + width * height > maxPixels) {
      const oldest = this.images.entries().next().value;
      if (!oldest) break;
      const [oldKey, old] = oldest;
      if (old.usedAt === renderer.frameTime) return;
      this.images.delete(oldKey);
      this.pixels -= old.image.width * old.image.height;
      old.image.close?.();
      old.image = null;
    }
    const image = spriteCanvas();
    image.width = width; image.height = height;
    const ctx = image.getContext('2d');
    for (const cell of parts) renderer.glyph(ctx, cell.ch, cell.color,
      (cell.x - first.x) * facing * physSize - left + pad, (cell.y - first.y) * physSize - top + pad,
      physSize, 1, EYES.has(cell.ch));
    stamp = {
      key, physSize, facing, image: finishSprite(image),
      left: left - pad, top: top - pad,
      usedAt: renderer.frameTime
    };
    this.images.set(key, stamp);
    this.pixels += width * height;
    run.sprite = stamp;
    return logical(stamp);
  }
}
