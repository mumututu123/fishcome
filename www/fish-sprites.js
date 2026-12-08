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

  get(renderer, run, size, facing, x = 0, y = 0) {
    const dpr = renderer.dpr ?? 1, pad = 6;
    let phaseX = 0, phaseY = 0;
    if (dpr !== 1) {
      const px = x * dpr * 4, py = y * dpr * 4;
      const quarterX = Math.round(px), quarterY = Math.round(py);
      // An odd CSS viewport at 1.5x scale centers fish on quarter pixels.
      // Keep that sampling phase through the blend and place the finished
      // sprite on an integer device pixel without resampling it.
      if (!(Math.abs(px - quarterX) < 2e-8 && Math.abs(py - quarterY) < 2e-8 && Number.isInteger(pad * dpr))) return;
      phaseX = (quarterX & 3) / 4;
      phaseY = (quarterY & 3) / 4;
    }
    const phase = phaseX + 4 * phaseY;
    const side = facing === 1 ? 'rightSprite' : 'leftSprite';
    const cached = run[side];
    const sameLocation = cached?.size === size && cached.facing === facing && cached.dpr === dpr && cached.phase === phase;
    if (sameLocation && cached.image && cached.usedAt === renderer.frameTime) return cached;
    const parts = run.cells, first = parts[0];
    let key = cached?.key;
    if (!sameLocation) {
      const shape = run.shape ??= JSON.stringify(parts.map(c => [c.x - first.x, c.y - first.y, c.ch, c.color]));
      key = `${size}/${facing}/${dpr}/${phase}/${shape}`;
    }
    let stamp = sameLocation && cached.image ? cached : this.images.get(key);
    if (stamp) {
      if (stamp.usedAt !== renderer.frameTime) {
        stamp.usedAt = renderer.frameTime;
        this.images.delete(key);
        this.images.set(key, stamp);
      }
      return run[side] = stamp;
    }
    let left = 0, right = 0, top = 0, bottom = 0;
    for (const cell of parts) {
      const dx = (cell.x - first.x) * facing * size, dy = (cell.y - first.y) * size;
      if (!Number.isInteger(dx) || !Number.isInteger(dy)) return;
      left = Math.min(left, dx); right = Math.max(right, dx);
      top = Math.min(top, dy); bottom = Math.max(bottom, dy);
    }
    const width = Math.ceil((right - left + size + 2 * pad) * dpr + phaseX);
    const height = Math.ceil((bottom - top + size + 2 * pad) * dpr + phaseY);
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
    if (dpr !== 1) ctx.setTransform(dpr, 0, 0, dpr, phaseX, phaseY);
    for (const cell of parts) renderer.glyph(ctx, cell.ch, cell.color,
      (cell.x - first.x) * facing * size - left + pad, (cell.y - first.y) * size - top + pad,
      size, 1, EYES.has(cell.ch));
    stamp = { key, size, facing, dpr, phase, image: finishSprite(image), left: left - pad - phaseX / dpr,
      top: top - pad - phaseY / dpr, usedAt: renderer.frameTime };
    this.images.set(key, stamp);
    this.pixels += width * height;
    return run[side] = stamp;
  }
}
