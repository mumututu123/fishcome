import { EYES } from './engine.js';

export function spriteCanvas() {
  return typeof OffscreenCanvas === 'function' ? new OffscreenCanvas(1, 1) : document.createElement('canvas');
}

export function finishSprite(canvas) {
  return canvas.transferToImageBitmap ? canvas.transferToImageBitmap() : canvas;
}

export function fishRuns(characters, previous) {
  const runs = [];
  let byFirstCell, run, length, reused;
  function finish() {
    if (!run) return;
    runs.push(reused && length < run.cells.length ? { id: run.id, cells: run.cells.slice(0, length) } : run);
  }
  for (const cell of characters) {
    if (cell.kind !== 'fish') continue;
    if (!run || run.id !== cell.entity) {
      finish();
      let old = previous?.[runs.length];
      if (previous?.length && old?.cells[0] !== cell) {
        if (!byFirstCell) {
          byFirstCell = new Map();
          for (const entry of previous) byFirstCell.set(entry.cells[0], entry);
        }
        old = byFirstCell.get(cell);
      }
      reused = old && old.id === cell.entity;
      run = reused ? old : { id: cell.entity, cells: [cell] };
      length = 1;
      continue;
    }
    if (reused && run.cells[length] !== cell) {
      run = { id: run.id, cells: run.cells.slice(0, length) };
      reused = false;
    }
    if (!reused) run.cells.push(cell);
    length++;
  }
  finish();
  return previous?.length === runs.length && runs.every((entry, i) => entry === previous[i]) ? previous : runs;
}

export class FishSprites {
  images = new Map();
  pixels = 0;

  get(renderer, run, size, facing) {
    const cached = run.sprite;
    if (cached?.image && cached.size === size && cached.facing === facing && cached.usedAt === renderer.frameTime) return cached;
    const parts = run.cells, first = parts[0];
    const shape = run.shape ??= JSON.stringify(parts.map(c => [c.x - first.x, c.y - first.y, c.ch, c.color]));
    const key = cached?.size === size && cached.facing === facing ? cached.key : size + '/' + facing + '/' + shape;
    let stamp = this.images.get(key);
    if (stamp) {
      if (stamp.usedAt !== renderer.frameTime) {
        stamp.usedAt = renderer.frameTime;
        this.images.delete(key);
        this.images.set(key, stamp);
      }
      return run.sprite = stamp;
    }
    let left = 0, right = 0, top = 0, bottom = 0;
    for (const cell of parts) {
      const dx = (cell.x - first.x) * facing * size, dy = (cell.y - first.y) * size;
      if (!Number.isInteger(dx) || !Number.isInteger(dy)) return;
      left = Math.min(left, dx); right = Math.max(right, dx);
      top = Math.min(top, dy); bottom = Math.max(bottom, dy);
    }
    const pad = 6, width = right - left + size + 2 * pad, height = bottom - top + size + 2 * pad;
    if (width > 512 || height > 512) return;
    // Keep up to eight MiB of RGBA pixels. If this view is already full,
    // draw the other fish directly rather than rebuilding them every frame.
    while (this.pixels + width * height > 2 * 1024 * 1024) {
      const [oldKey, old] = this.images.entries().next().value;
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
      (cell.x - first.x) * facing * size - left + pad, (cell.y - first.y) * size - top + pad,
      size, 1, EYES.has(cell.ch));
    stamp = { key, size, facing, image: finishSprite(image), left: left - pad, top: top - pad, usedAt: renderer.frameTime };
    this.images.set(key, stamp);
    this.pixels += width * height;
    return run.sprite = stamp;
  }
}
