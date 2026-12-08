import { wrapX, worldKey } from '../geography.js';
import { MONUMENT, MONUMENT_WIDTH } from '../world-constants.js';

const eventPriority = ({ kind, id }) => {
  switch (kind === 'ecosystem' ? id : kind) {
    case 'predator': return 0;
    case 'volcano': return 1;
    case 'rock': return 2;
    case 'legend': return 3;
    default: return 4;
  }
};

class PaintedFrame {
  heads = new Int32Array(0);
  links = new Int32Array(2048);
  coordinates = new Float64Array(4096);
  cells = [];
  owners = [];
  scenes = new Map();
  events = [];
  count = 0;

  reset(metadata, bucketSize) {
    this.count = this.linksUsed = 0;
    this.scenes.clear();
    this.events.length = 0;
    Object.assign(this, metadata);
    const monument = metadata.monument;
    const rows = monument?.rows;
    this.monument = monument ? {
      x: monument.x, y: monument.y,
      w: monument.w ?? (Array.isArray(rows) ? Math.max(0, ...rows.map(row => Array.from(row).length)) : MONUMENT_WIDTH),
      h: monument.h ?? (Array.isArray(rows) ? rows.length : MONUMENT.rows.length),
    } : null;
    this.columns = Math.ceil(this.width / bucketSize);
    this.rows = Math.ceil(this.height / bucketSize);
    const size = this.columns * this.rows;
    if (this.heads.length < size) this.heads = new Int32Array(size);
    this.heads.fill(-1, 0, size);
  }
  appendCell(pixelX, pixelY, size, cellId, fishId, drawOrder) {
    const i = this.count++, offset = i * 4;
    if (offset >= this.coordinates.length) {
      const grown = new Float64Array(this.coordinates.length * 2);
      grown.set(this.coordinates);
      this.coordinates = grown;
    }
    const data = this.coordinates;
    data[offset] = pixelX; data[offset + 1] = pixelY; data[offset + 2] = size; data[offset + 3] = drawOrder;
    this.cells[i] = cellId; this.owners[i] = fishId;
    return i;
  }
  link(bucket, cell) {
    const i = this.linksUsed;
    if (i >= this.links.length) {
      const grown = new Int32Array(this.links.length * 2);
      grown.set(this.links);
      this.links = grown;
    }
    this.links[i] = cell;
    this.links[i + 1] = this.heads[bucket];
    this.heads[bucket] = i;
    this.linksUsed += 2;
  }
}

export class HitGrid {
  constructor({ bucketSize = 32, maxFrames = 4 } = {}) {
    if (!(bucketSize > 0) || !Number.isInteger(maxFrames) || maxFrames < 1) throw new RangeError('Invalid hit grid dimensions');
    this.bucketSize = bucketSize;
    this.maxFrames = maxFrames;
    this.frames = [];
    this.next = 0;
    this.current = null;
  }
  beginFrame(metadata) {
    const frame = this.frames[this.next] ?? new PaintedFrame();
    frame.reset(metadata, this.bucketSize);
    this.current = frame;
    return frame;
  }
  addFishCell(pixelX, pixelY, size, cellId, fishId, drawOrder) {
    const f = this.current, b = this.bucketSize;
    const left = Math.max(0, Math.floor(pixelX / b)), right = Math.min(f.columns - 1, Math.ceil((pixelX + size) / b) - 1);
    const top = Math.max(0, Math.floor(pixelY / b)), bottom = Math.min(f.rows - 1, Math.ceil((pixelY + size) / b) - 1);
    if (right < left || bottom < top) return;
    const i = f.appendCell(pixelX, pixelY, size, cellId, fishId, drawOrder);
    for (let row = top; row <= bottom; row++) for (let column = left; column <= right; column++) {
      f.link(row * f.columns + column, i);
    }
  }
  addSceneCell(worldX, worldY, cellId, sceneId) {
    this.current.scenes.set(worldKey(worldX, worldY), { kind: 'scene', id: sceneId, cell: cellId, owner: sceneId });
  }
  addEventTarget(kind, id, minX, minY, maxX, maxY) {
    this.current.events.push({ kind, id, minX, minY, maxX, maxY });
  }
  endFrame() {
    this.current.cells.length = this.current.owners.length = this.current.count;
    this.current.events.sort((a, b) => eventPriority(a) - eventPriority(b));
    this.frames[this.next] = this.current;
    this.next = (this.next + 1) % this.maxFrames;
    this.current = null;
  }
  hit(x, y, options = {}) {
    if (typeof options?.validate !== 'function') throw new TypeError('HitGrid.hit requires a validate function');
    const { at, validate } = options;
    let f;
    for (let n = 1; n <= this.frames.length; n++) {
      const index = (this.next - n + this.maxFrames) % this.maxFrames;
      const candidate = this.frames[index];
      if (candidate && (at === undefined || candidate.at <= at)) { f = candidate; break; }
    }
    if (!f || x < 0 || y < 0 || x >= f.width || y >= f.height) return null;
    const wx = wrapX(Math.floor(f.paintedLeft + x / f.paintedSize)), wy = Math.floor(f.paintedTop + y / f.paintedSize);
    const m = f.monument;
    if (m && wrapX(wx - m.x) < m.w && wy >= m.y && wy < m.y + m.h) return { kind: 'monument' };
    const head = f.heads[Math.floor(y / this.bucketSize) * f.columns + Math.floor(x / this.bucketSize)];
    if (head >= 0) {
      // The renderer normally appends by draw order; the API also accepts
      // arbitrary order values, so sort only the actual overlapping targets.
      const hits = [];
      const data = f.coordinates;
      for (let link = head; link >= 0; link = f.links[link + 1]) {
        const i = f.links[link], offset = i * 4;
        const dx = x - data[offset], dy = y - data[offset + 1], size = data[offset + 2];
        if (dx >= 0 && dy >= 0 && dx < size && dy < size) hits.push(i);
      }
      hits.sort((a, b) => data[b * 4 + 3] - data[a * 4 + 3] || b - a);
      for (const i of hits) {
        const id = f.owners[i];
        if (validate({ kind: 'fish', id, cell: f.cells[i], owner: id })) return { kind: 'fish', id };
      }
    }
    const scene = f.scenes.get(worldKey(wx, wy));
    if (scene && validate(scene)) return { kind: 'scene', id: scene.id, cell: scene.cell };
    for (const e of f.events) {
      if (x < e.minX || y < e.minY || x > e.maxX || y > e.maxY) continue;
      // Ecosystem objects occupy integer world tiles; legend and bottle
      // targets use the original inclusive screen-space rectangles instead.
      if (eventPriority(e) < 3 && (x === e.maxX || y === e.maxY)) continue;
      const target = { kind: e.kind, id: e.id };
      if (validate(target)) return target;
    }
    return null;
  }
  dispose() {
    this.frames.length = 0;
    this.next = 0;
    this.current = null;
  }
}
