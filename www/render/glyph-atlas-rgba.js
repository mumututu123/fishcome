import { beadTint } from '../bead-visual.js';
const MATERIALS = {
  scene: [.19, .29, .51], seaweed: [.13, .31, .52], food: [.11, .33, .61],
  bubble: [.06, .17, .78], monument: [.25, .24, .46], preview: [.15, .29, .59],
  legend: [.22, .35, .55], breath: [.06, .48, .72],
};
function rasterGlyph(ctx, ch, color, size, pad, glow, style) {
  const center = pad + size / 2;
  ctx.shadowBlur = 0;
  ctx.textAlign = 'center';
  ctx.textBaseline = 'middle';
  ctx.font = `${Math.max(3, size * (style === 'jellyInk' || style === 'beadGlyph' ? .52 : .85))}px ${FONT}`;
  ctx.fillStyle = color;
  if (style === 'jellyInk' || style === 'beadGlyph') {
    if (style === 'jellyInk') {
      ctx.strokeStyle = 'rgba(5,34,53,.8)';
      ctx.lineWidth = Math.max(.5, size * .035);
      ctx.lineJoin = 'round';
      ctx.strokeText(ch, center, center, size * .56);
      ctx.fillStyle = beadTint(color, [231, 252, 255], .2);
    }
    ctx.fillText(ch, center, center, size * .56);
    return;
  }
  const material = MATERIALS[style.slice(9)] ?? MATERIALS.scene;
  const [depthRatio, lightRatio, darkRatio] = material;
  const hex = /^#[0-9a-f]{6}$/i.test(color) ? parseInt(color.slice(1), 16) : 0x83aab9;
  const rgb = [hex >> 16 & 255, hex >> 8 & 255, hex & 255];
  const shade = strength => `rgb(${rgb.map((c, i) => Math.round(c * strength + [5, 12, 20][i])).join(',')})`;
  const light = strength => beadTint(color, [236, 251, 249], strength);
  const depth = Math.min(size * depthRatio, pad / .86), samples = Math.ceil(depth);
  for (let pass = samples; pass > 0; pass--) {
    const z = pass / samples;
    ctx.fillStyle = shade(darkRatio * (1 - .35 * z));
    ctx.fillText(ch, center + depth * z * .64, center + depth * z * .86, size);
  }
  ctx.shadowColor = light(.62);
  ctx.shadowBlur = glow ? Math.min(pad, size * 10 / 64) : 0;
  ctx.strokeStyle = light(.32);
  ctx.lineWidth = size * .025;
  ctx.strokeText(ch, center, center - size * .45 / 64, size);
  ctx.shadowBlur = 0;
  const face = ctx.createLinearGradient(0, pad + size * 3 / 64, 0, pad + size * 63 / 64);
  face.addColorStop(0, light(lightRatio));
  face.addColorStop(.52, color);
  face.addColorStop(1, shade(.77));
  ctx.fillStyle = face;
  ctx.fillText(ch, center, center, size);
}
const BUCKETS = [24, 32, 48, 64, 96, 128, 192, 256];
const FONT = "'Microsoft YaHei',Consolas,monospace";
export const MAX_ATLAS_PAGES = 8;

function canvasFactory() {
  return typeof OffscreenCanvas === 'function' ? new OffscreenCanvas(1, 1) : document.createElement('canvas');
}

function checkGLError(gl, label) {
  if (typeof gl.getError !== 'function') return;
  const err = gl.getError();
  if (err !== undefined && err !== gl.NO_ERROR) throw new Error(`${label} failed with WebGL error ${err}`);
}

export class GlyphAtlasRGBA {
  constructor(gl, { pageSize = 2048, maxPages = MAX_ATLAS_PAGES, createCanvas = canvasFactory } = {}) {
    if (!Number.isInteger(pageSize) || pageSize < 4 || !Number.isInteger(maxPages) || maxPages < 1 || maxPages > MAX_ATLAS_PAGES) {
      throw new RangeError('Invalid atlas dimensions');
    }
    if (typeof gl.getParameter === 'function') {
      const maxTex = gl.getParameter(gl.MAX_TEXTURE_SIZE);
      if (Number.isFinite(maxTex) && maxTex > 0 && pageSize > maxTex) {
        throw new RangeError('Atlas pageSize exceeds WebGL MAX_TEXTURE_SIZE');
      }
    }
    this.gl = gl;
    this.pageSize = pageSize;
    this.maxPages = maxPages;
    this.createCanvas = createCanvas;
    this.pages = [];
    this.entries = new Map();
    this.epoch = this.evictions = this.flushes = 0;
    this.reclaimCursor = 0;
  }
  beginFrame() {
    this.epoch++;
    for (const page of this.pages) page.reclaimIndex = 0;
  }
  newPage(slotSize) {
    const gl = this.gl, texture = gl.createTexture();
    if (!texture) throw new Error('Failed to create WebGL texture');
    const bound = gl.getParameter?.(gl.TEXTURE_BINDING_2D) || null;
    try {
      checkGLError(gl, 'createTexture');
      gl.bindTexture(gl.TEXTURE_2D, texture);
      gl.texStorage2D(gl.TEXTURE_2D, 1, gl.RGBA8, this.pageSize, this.pageSize);
      checkGLError(gl, 'texStorage2D');
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
      checkGLError(gl, 'texParameteri');
    } catch (err) {
      gl.deleteTexture(texture);
      throw err;
    } finally {
      gl.bindTexture(gl.TEXTURE_2D, bound);
    }
    const page = { index: this.pages.length, texture, slots: [] };
    this.pages.push(page);
    this.resetPage(page, slotSize);
    return page;
  }
  resetPage(page, slotSize) {
    for (const entry of page.slots) {
      if (!entry) continue;
      this.entries.delete(entry.key);
      this.evictions++;
    }
    page.slots.length = 0;
    page.slotSize = slotSize;
    page.columns = Math.floor(this.pageSize / slotSize);
    page.capacity = page.columns ** 2;
    page.reclaimIndex = 0;
  }
  allocate(slotSize, onFlush) {
    let page = this.pages.find(p => p.slotSize === slotSize && p.slots.length < p.capacity);
    if (!page && this.pages.length < this.maxPages) page = this.newPage(slotSize);
    if (page) return [page, page.slots.length];

    // Only slots not referenced by the current draw batch may be overwritten.
    page = this.pages.find(p => p.slotSize >= slotSize && p.slots.length < p.capacity);
    if (page) return [page, page.slots.length];
    const reclaimed = this.reclaimSlot(slotSize);
    if (reclaimed) return reclaimed;
    // Repartitioning is only necessary when no existing slot is large enough.
    if (!this.pages.some(p => p.slotSize >= slotSize)) {
      const repartitioned = this.repartitionPage(slotSize);
      if (repartitioned) return repartitioned;
    }
    // All suitable slots are pinned; release the whole submitted batch.
    if (typeof onFlush !== 'function') throw new Error('GlyphAtlasRGBA overflow requires an onFlush callback');
    onFlush();
    this.flushes++;
    this.beginFrame();
    return this.reclaimSlot(slotSize) ?? this.repartitionPage(slotSize);
  }
  reclaimSlot(slotSize) {
    for (let n = 0; n < this.pages.length; n++) {
      const page = this.pages[(this.reclaimCursor + n) % this.pages.length];
      if (page.slotSize < slotSize) continue;
      for (let i = page.reclaimIndex; i < page.slots.length; i++) {
        page.reclaimIndex = i + 1;
        const old = page.slots[i];
        if (old) {
          if (old.epoch >= this.epoch) continue;
          this.entries.delete(old.key);
          this.evictions++;
          page.slots[i] = undefined;
        }
        // Leave this slot reclaimable until its replacement upload succeeds.
        page.reclaimIndex = i;
        this.reclaimCursor = (page.index + 1) % this.pages.length;
        return [page, i];
      }
    }
    return null;
  }
  repartitionPage(slotSize) {
    for (let n = 0; n < this.pages.length; n++) {
      const page = this.pages[(this.reclaimCursor + n) % this.pages.length];
      if (!page.slots.every(e => !e || e.epoch < this.epoch)) continue;
      this.resetPage(page, slotSize);
      this.reclaimCursor = (page.index + 1) % this.pages.length;
      return [page, 0];
    }
    return null;
  }
  acquire(ch, color, pixelSize, glow = false, onFlush, style = 'plain') {
    if (!Number.isFinite(pixelSize) || pixelSize <= 0) throw new RangeError('Invalid glyph pixelSize');
    const bucket = BUCKETS.find(n => n >= pixelSize) ?? Math.ceil(pixelSize / 64) * 64;
    const key = `${ch}\0${color}\0${bucket}\0${glow ? 1 : 0}\0${style}`;
    const cached = this.entries.get(key);
    if (cached) {
      cached.epoch = this.epoch;
      return cached;
    }
    const pad = Math.max(2, Math.ceil(bucket / (style.startsWith('extruded:') ? 4 : 6)));
    const requested = Math.min(this.pageSize, bucket + 2 * pad);
    const canvas = this.scratch ??= this.createCanvas();
    const ctx = canvas.getContext('2d');
    if (!ctx) throw new Error('Failed to create 2D glyph rasterization context');
    const [page, i] = this.allocate(requested, onFlush);
    const slotSize = page.slotSize;
    const contentSize = Math.min(bucket, requested - 2 * Math.min(pad, Math.floor(requested / 4)));
    const actualPad = (slotSize - contentSize) / 2;
    const x = i % page.columns * slotSize, y = Math.floor(i / page.columns) * slotSize;
    if (canvas.width !== slotSize || canvas.height !== slotSize) canvas.width = canvas.height = slotSize;
    ctx.clearRect(0, 0, slotSize, slotSize);
    if (style !== 'plain') rasterGlyph(ctx, ch, color, contentSize, actualPad, glow, style);
    else {
      ctx.fillStyle = color;
      ctx.font = `${Math.max(3, contentSize * .85)}px ${FONT}`;
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    ctx.shadowColor = glow ? color : 'transparent';
    ctx.shadowBlur = glow ? Math.min(actualPad, pad) * .6 : 0;
    ctx.fillText(ch, slotSize / 2, slotSize / 2, contentSize);
    }
    const gl = this.gl;
    const bound = gl.getParameter(gl.TEXTURE_BINDING_2D) || null;
    gl.bindTexture(gl.TEXTURE_2D, page.texture);
    const previous = gl.getParameter(gl.UNPACK_PREMULTIPLY_ALPHA_WEBGL);
    gl.pixelStorei(gl.UNPACK_PREMULTIPLY_ALPHA_WEBGL, true);
    try {
      gl.texSubImage2D(gl.TEXTURE_2D, 0, x, y, slotSize, slotSize, gl.RGBA, gl.UNSIGNED_BYTE, canvas);
      checkGLError(gl, 'texSubImage2D');
    } finally {
      gl.pixelStorei(gl.UNPACK_PREMULTIPLY_ALPHA_WEBGL, previous);
      gl.bindTexture(gl.TEXTURE_2D, bound);
    }
    const entry = { key, epoch: this.epoch, page: page.index,
      u0: (x + .5) / this.pageSize, v0: (y + .5) / this.pageSize,
      u1: (x + slotSize - .5) / this.pageSize, v1: (y + slotSize - .5) / this.pageSize,
      padRatio: Math.max(0, (actualPad - .5) / contentSize), slotSize, contentSize };
    page.slots[i] = entry;
    if (page.reclaimIndex === i) page.reclaimIndex++;
    this.entries.set(key, entry);
    return entry;
  }
  stats() {
    return { pages: this.pages.length, entries: this.entries.size, evictions: this.evictions, flushes: this.flushes };
  }
  dispose() {
    for (const page of this.pages) this.gl.deleteTexture(page.texture);
    this.pages.length = 0;
    this.entries.clear();
    if (this.scratch) this.scratch.width = this.scratch.height = 0;
    this.scratch = null;
    this.epoch = this.evictions = this.flushes = 0;
    this.reclaimCursor = 0;
  }
}

