import { CONFIG, cellPosition, EYES, MONUMENT } from './engine.js';
import { wrapX, deltaX, nearX, worldKey } from './geography.js';
import { bubbleState, bubbleGlyph, BUBBLE_COLOR } from './bubbles.js';
import { weatherAt, lightDepth } from './life.js';
import { weedAlpha } from './ecology.js';
import { echoCells, friendSignals, greetingStories } from './easter-eggs.js';
import { activeEvent, eventPosition } from './random-events.js';
import { eventGlyphs } from './random-event-visuals.js';
import { activeLegend, legendGeometry } from './legends.js';
import { predatorCells, illnessOf, POPULATION } from './population.js';
import { ViewportCells } from './viewport.js';
import { FishSprites, finishSprite, fishRuns, spriteCanvas } from './fish-sprites.js';
import { SimulationRows } from './simulation-rows.js';
import { rowId } from './simulation-delta.js';
const FONT = "'Microsoft YaHei',Consolas,monospace";
const snapshotSize = Math.min(6, 6000 / CONFIG.width);

function snapshotDataUrl(blob) {
  if (!blob) throw new Error('无法生成世界合影');
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result);
    reader.onerror = () => reject(reader.error);
    reader.readAsDataURL(blob);
  });
}

function swimPose(out, fish, direction, progress) {
  const dx = direction % 3 - 1, dy = Math.floor(direction / 3) - 1;
  const along = progress * (Math.abs(dx) + Math.abs(dy));
  out.x = fish.x - dx * (1 - Math.min(1, along));
  out.y = fish.y - dy * (1 - Math.max(0, along - Math.abs(dx)));
  out.facing = fish.facing;
  return out;
}

const swimOrdinals = new WeakMap();
class PackedSwimDirections {
  constructor(directions, rows) {
    this.directions = directions;
    this.rows = rows;
    this.roster = rows.knownFish;
  }
  ordinal(id, slot = this.rows.at(id)) {
    const ordinal = slot?.ordinal;
    if (ordinal !== undefined && this.roster[ordinal] === id) return ordinal;
    let ordinals = swimOrdinals.get(this.roster);
    if (!ordinals) {
      ordinals = new Map();
      this.roster.forEach((name, index) => ordinals.set(name, index));
      swimOrdinals.set(this.roster, ordinals);
    }
    return ordinals.get(id) ?? -1;
  }
  index() {
    if (!this.directions) return;
    this.codes = new Uint8Array(this.roster.length);
    this.directions.forEach((refs, direction) => {
      for (const ref of refs) {
        const id = typeof ref === 'number' ? undefined : rowId(ref, this.roster);
        const ordinal = id === undefined ? ref : this.ordinal(id);
        if (ordinal < 0) (this.extra ??= new Map()).set(id, direction);
        else this.codes[ordinal] = direction + 1;
      }
    });
    this.directions = undefined;
  }
  get(id, slot) {
    this.index();
    const ordinal = this.ordinal(id, slot);
    if (ordinal < 0) return this.extra?.get(id);
    const code = this.codes[ordinal];
    if (code) return code - 1;
  }
  delete(id) {
    this.index();
    const ordinal = this.ordinal(id);
    if (ordinal < 0) this.extra?.delete(id);
    else this.codes[ordinal] = 0;
  }
}

export function observationCamera(fish, body, camera, rect, width, height, size) {
  const x = (rect.left + rect.right) / 2, y = (rect.top + rect.bottom) / 2;
  return { x: nearX(fish.x + fish.facing * (body.minX + body.maxX) / 2, camera.x) + (width / 2 - x) / size,
    y: fish.y + (body.minY + body.maxY) / 2 + (height / 2 - y) / size };
}

export { MONUMENT } from './engine.js';
export class Renderer {
  scene3d = null;
  frameRate = null;
  constructor(canvas, dimensions, rasterOptions) {
    this.canvas = canvas;
    this.glyphContextOptions = rasterOptions;
    // Both sea views cover every pixel each frame. Let the browser present
    // this surface directly when the graphics driver supports it.
    this.ctx = canvas.getContext('2d', rasterOptions ?? { alpha: false, desynchronized: true });
    this.camera = { x: 380, y: 23 }; this.scale = 1; this.cell = 18;
    this.pointer = { x: 0, y: 0 }; this.preview = null; this.selected = null; this.world = null;
    this.resize(dimensions);
    if (!dimensions) window.addEventListener('resize', () => this.resize());
  }
  resize({ width, height, dpr } = { width: innerWidth, height: innerHeight, dpr: Math.min(2, devicePixelRatio || 1) }) {
    this.width = width;
    this.height = height;
    // Chromium can report a nominal 1x scale with a subpixel rounding error.
    this.dpr = Math.fround(dpr) === 1 ? 1 : dpr;
    this.canvas.width = width * this.dpr;
    this.canvas.height = height * this.dpr;
    this.ctx.setTransform(this.dpr, 0, 0, this.dpr, 0, 0);
  }
  point(x, y) { const s = this.cell * this.scale; return { x: wrapX(Math.floor(this.camera.x + (x - this.width / 2) / s)), y: Math.floor(this.camera.y + (y - this.height / 2) / s) }; }
  screen(x, y) { const s = this.cell * this.scale; return { x: (nearX(x, this.camera.x) - this.camera.x) * s + this.width / 2, y: (y - this.camera.y) * s + this.height / 2 }; }
  seaweedScreen(cell) { const progress = Math.max(0, Math.min(1, (Date.now() - (cell.swayAt || 0)) / CONFIG.step)), x = Number.isFinite(cell.swayFromX) ? cell.swayFromX + deltaX(cell.x, cell.swayFromX) * progress : cell.x; return this.screen(x, cell.y); }
  zoom(value) { this.scale = Math.min(2, Math.max(.4, value)); }
  glyph(ctx, ch, color, x, y, size, alpha = 1, glow = false) {
    const byGlow = this.glyphVariants ??= [new Map(), new Map()];
    const stable = typeof ch === 'string' && typeof color === 'string' && typeof size === 'number' && typeof glow === 'boolean';
    if (stable && this.glyphSize !== size) {
      this.glyphSize = size;
      for (const variants of byGlow) variants.clear();
    }
    const variants = stable ? byGlow[glow ? 1 : 0] : undefined, pad = glow ? 6 : 1;
    let colors = variants?.get(ch), sprite = colors?.get(color);
    if (!sprite) {
      const glyphs = this.glyphs ??= new Map(), pixels = Math.ceil(size + pad * 2);
      const id = `${ch}:${color}:${size.toFixed(2)}:${pixels}:${glow}`;
      sprite = glyphs.get(id);
      if (!sprite) {
        const canvas = spriteCanvas();
        canvas.width = canvas.height = pixels;
        const g = canvas.getContext('2d', this.glyphContextOptions);
        g.fillStyle = color;
        g.font = `${Math.max(3, size * .85)}px ${FONT}`;
        g.textAlign = 'center';
        g.textBaseline = 'middle';
        if (glow) { g.shadowBlur = 4; g.shadowColor = color; }
        g.fillText(ch, pad + size / 2, pad + size / 2, size);
        sprite = finishSprite(canvas);
        glyphs.set(id, sprite);
        if (glyphs.size > 4096) {
          const oldest = glyphs.keys().next().value;
          glyphs.get(oldest).close?.();
          glyphs.delete(oldest);
          for (const variants of byGlow) variants.clear();
          colors = undefined;
        }
      }
      if (variants) {
        if (!colors) variants.set(ch, colors = new Map());
        colors.set(color, sprite);
      }
    }
    ctx.globalAlpha = alpha;
    ctx.drawImage(sprite, x - pad, y - pad);
    ctx.globalAlpha = 1;
  }
  background(ctx, w, h, cam, size, world = this.world) {
    ctx.fillStyle = '#04121f'; ctx.fillRect(0, 0, w, h);
    const top = -cam.y * size + h / 2, bandHeight = 3 * size + 1;
    for (let row = 0; row < CONFIG.depth; row += 3) {
      const y = top + row * size;
      if (y >= h) break;
      if (y + bandHeight <= 0) continue;
      const d = row / CONFIG.depth, r = Math.round(26 - d * 23), g = Math.round(79 - d * 61), b = Math.round(108 - d * 74);
      ctx.fillStyle = `rgb(${r},${g},${b})`;
      ctx.fillRect(0, y, w, bandHeight);
    }
    ctx.fillStyle = '#6dbfc54d'; ctx.fillRect(0, top, w, Math.max(1, size / 7));
    ctx.fillStyle = '#6dbfc510'; ctx.fillRect(0, top, w, size);
    ctx.strokeStyle = '#b8eeee05'; ctx.lineWidth = 1; for (let y = Math.max(0, Math.floor(top)); y < h; y += size) { ctx.beginPath(); ctx.moveTo(0, y); ctx.lineTo(w, y); ctx.stroke(); }
    if (world) for (let x = Math.floor(cam.x - w / (2 * size)) - 1; x <= Math.ceil(cam.x + w / (2 * size)); x += Math.max(1, Math.floor(1 / size))) {
      const depth = world.floorAt(x), px = (x - cam.x) * size + w / 2, py = (depth - cam.y) * size + h / 2;
      if (py >= h) continue;
      ctx.fillStyle = '#102d36'; ctx.fillRect(px, py, size + 1, h - py);
      if (py > -size) this.glyph(ctx, '底', '#527d72', px, py, size, .8);
    }
  }
  worldChanged(world, patch, origin, startedAt) {
    if (!patch && origin === 'archive') return;
    if (!patch || patch.tables?.rocks) this.rockCells = null;
    if (this.cachedWorld !== world) return;
    if (!patch) {
      this.indexInvalid = true;
      this.legendSceneryTick = undefined;
      this.greetingLife = undefined;
      this.swims = null;
      return;
    }
    if (patch.tables?.chars) {
      this.echoes = undefined;
      if (!patch.workerChanges) this.fishRuns = this.characters = undefined;
    }
    if (patch.tables?.chars || patch.tables?.scenes || patch.tables?.rocks || patch.values?.population) this.legendSceneryTick = undefined;
    if (Object.hasOwn(patch.values || {}, 'tick')) {
      const raw = patch.workerChanges?.swims;
      const rows = raw?.length && SimulationRows.current(world.data.fishes);
      this.presentSwims(world, rows ? new PackedSwimDirections(raw, rows) : patch.swims, startedAt);
    }
    else if (this.swims && patch.tables?.fishes) {
      const paths = this.swimIndex();
      const { frame, remove } = patch.tables.fishes;
      if (frame) for (const id of frame.ids) paths.delete(id);
      else for (const [id] of patch.tables.fishes.set) paths.delete(id);
      for (const id of remove) paths.delete(id);
    }
    if (this.viewport?.data === world.data && !this.indexInvalid) {
      this.viewport.update(patch.tables || {});
      this.indexedTick = world.data.tick;
      world.dirty = false;
    }
  }
  currentIndex(world) {
    const index = this.viewport;
    if (this.cachedWorld === world && index?.data === world.data && !index.remaining && !this.indexInvalid && !world.dirty && this.indexedTick === world.data.tick) return index;
  }
  applyMerge(world, index, changes) {
    if (!index || !changes?.chars || this.viewport !== index || world.data !== index.data) return;
    index.reconcileMerge(changes);
    if (changes.chars.size) this.fishRuns = this.characters = undefined;
    if (changes.chars.size || changes.scenes.size) this.legendSceneryTick = undefined;
    this.indexInvalid = false;
    this.indexedTick = world.data.tick;
    world.dirty = false;
  }
  presentSwims(world, directions, startedAt = performance.now()) {
    if (world !== this.cachedWorld) return;
    this.swims = Array.isArray(directions) && !directions.length ? null : directions ?? null;
    this.swimStart = startedAt;
    this.frameFish?.clear();
  }
  swimIndex() {
    const directions = this.swims;
    if (!Array.isArray(directions)) return directions;
    const paths = new Map();
    directions.forEach((ids, direction) => { if (ids) for (const id of ids) paths.set(id, direction); });
    return this.swims = paths;
  }
  fishPose(world, id, now = this.frameTime) {
    const fish = world.data.fishes[id];
    if (!fish || world !== this.cachedWorld) return fish;
    const progress = this.swimProgress(now);
    if (progress >= 1) return fish;
    const direction = this.swimIndex()?.get(id);
    if (direction === undefined) return fish;
    const poses = this.frameFish ||= new Map();
    let pose = poses.get(id);
    if (pose?.time === now) return pose;
    if (!pose) {
      pose = { x: 0, y: 0, facing: fish.facing, cx: fish.cx, cy: fish.cy, time: now };
      poses.set(id, pose);
    }
    pose.cx = fish.cx; pose.cy = fish.cy; pose.time = now;
    return swimPose(pose, fish, direction, progress);
  }
  swimProgress(now) {
    if (this.frameRate === null) return 1;
    // The first drawn frame already samples the new swim, even when the
    // browser can paint immediately. Later frames keep the settlement phase.
    const cellPixels = this.cell * this.scale * (this.dpr ?? 1);
    const halfPixel = cellPixels > 0 ? .5 / cellPixels : 0;
    return Math.max(halfPixel, (now - this.swimStart) / CONFIG.step);
  }
  cellIndex(world) {
    if (this.cachedWorld !== world) {
      this.swims = null;
      if (this.cachedWorld) delete this.cachedWorld.surfaceCandidates;
      world.surfaceCandidates = x => this.currentIndex(world)?.query(x, x, 0, 0);
    }
    if (this.viewport?.data !== world.data || this.cachedWorld !== world) {
      this.fishRuns = this.characters = undefined;
      this.viewport = new ViewportCells(world.data, true);
      this.cachedWorld = world;
    } else if (this.indexInvalid || world.dirty || this.indexedTick !== world.data.tick) {
      this.fishRuns = this.characters = undefined;
      this.viewport.reconcile();
    }
    this.indexInvalid = false;
    this.indexedTick = world.data.tick;
    world.dirty = false;
    return this.viewport;
  }
  draw(world, now = performance.now()) {
    this.world = world;
    this.frameTime = now;
    const ctx = this.ctx, size = this.cell * this.scale, paint = this.scene3d || this;
    if (this.scene3d) this.scene3d.background(this, world, size, now);
    else this.background(ctx, this.width, this.height, this.camera, size);
    const left = this.camera.x - this.width / 2 / size - 2, right = this.camera.x + this.width / 2 / size + 2, top = this.camera.y - this.height / 2 / size - 2, bottom = this.camera.y + this.height / 2 / size + 2;
    this.weather(world, size);
    const visible = p => Math.abs(deltaX(p.x, this.camera.x)) <= (right - left) / 2 && p.y >= top && p.y <= bottom;
    this.drawPopulation(world, size, visible);
    const index = this.cellIndex(world);
    index.advance();
    this.paintedCells ||= new Map();
    this.paintedCells.clear();
    const paintedFish = this.paintedFish ||= [], owners = this.paintedFishOwners ||= [];
    let painted = 0;
    this.paintedLeft = this.camera.x - this.width / (2 * size);
    this.paintedTop = this.camera.y - this.height / (2 * size);
    this.paintedSize = size;
    // Leave room for a visible fish's swim and for fish that light a nearby memory.
    const characters = index.query(left - 2, right + 2, top - 2, bottom + 2, !this.scene3d);
    if (this.characters !== characters) {
      this.characters = characters;
      this.echoes = undefined;
      this.fishRuns = fishRuns(characters, this.fishRuns);
    }
    this.echoes ??= echoCells(world.data, characters);
    if (!this.paintedCoordinates || this.paintedCoordinates.length < characters.length * 2) {
      this.paintedCoordinates = new Float64Array(Math.max(characters.length * 2, (this.paintedCoordinates?.length || 0) * 2));
    }
    const coordinates = this.paintedCoordinates;
    const legend = activeLegend(world.data, Date.now());
    if (legend) this.drawLegend(world, legend, Date.now(), size, visible, false);
    const occasion = activeEvent(world.data, Date.now());
    if (occasion?.kind === 'whale') this.drawEvent(world, occasion, Date.now(), size, visible);
    for (const c of characters) if (c.kind === 'scene') { const s = world.data.scenes[c.entity]; if (!s) continue; const p = { x: s.x + c.x, y: s.y + c.y }; if (!visible(p)) continue; this.paintedCells.set(worldKey(p.x, p.y), { id: c.id, entity: c.entity }); const pixel = this.screen(p.x, p.y), selected = this.selected === c.entity && (!c.chat || this.selectedCell === c.id), echo = this.echoes.has(c.id); paint.glyph(ctx, c.ch, echo ? '#d7efe1' : c.color, pixel.x, pixel.y, size, selected ? 1 : echo ? .8 + .2 * Math.sin(Date.now() / 450) : .85, echo, c.kind); if (selected) { ctx.strokeStyle = '#b7f7de55'; ctx.strokeRect(pixel.x, pixel.y, size, size); } }
    this.scene3d?.drawFishLinks?.(this, world, characters, size, visible);
    const batchFish = !this.scene3d && Number.isInteger(size) && Number.isInteger(size * this.dpr) && right - left < CONFIG.width / 2;
    const camera = this.camera, horizontalRange = (right - left) / 2;
    const fishes = world.data.fishes, rows = SimulationRows.current(fishes);
    const coordinatesOnly = { x: 0, y: 0, facing: 1 }, progress = this.swimProgress(now);
    const paths = progress >= 1 ? null : this.swimIndex();
    const layers = this.observedFish ? 2 : 1;
    for (let layer = 0; layer < layers; layer++) {
      const observed = layer === 1;
      for (const run of this.fishRuns) {
        if ((run.id === this.observedFish) !== observed) continue;
        const slot = rows?.at(run.id), frame = slot?.frame;
        const fish = frame ? frame.readPose(slot.index, coordinatesOnly) : slot ? slot.value : fishes[run.id];
        if (!fish) continue;
        const direction = paths?.get(run.id, slot);
        const pose = direction === undefined ? fish : swimPose(coordinatesOnly, fish, direction, progress);
        let canBatch = batchFish && !observed && run.cells.length > 1, stamp;
        for (let index = 0; index < run.cells.length; index++) {
          const cell = run.cells[index], y = pose.y + cell.y;
          if (y < top || y > bottom) continue;
          const dx = deltaX(pose.x + pose.facing * cell.x, camera.x);
          if (Math.abs(dx) > horizontalRange) continue;
          const pixelX = (camera.x + dx - camera.x) * size + this.width / 2;
          const pixelY = (y - camera.y) * size + this.height / 2;
          coordinates[painted * 2] = pixelX;
          coordinates[painted * 2 + 1] = pixelY;
          paintedFish[painted] = cell;
          owners[painted++] = run.id;
          if (canBatch) {
            canBatch = false;
            const first = run.cells[0];
            const x = pixelX + (first.x - cell.x) * pose.facing * size, y = pixelY + (first.y - cell.y) * size;
            stamp = (this.fishSprites ??= new FishSprites()).get(this, run, size, pose.facing, x, y);
            if (stamp) {
              ctx.drawImage(stamp.image, x + stamp.left, y + stamp.top, stamp.image.width / this.dpr, stamp.image.height / this.dpr);
            }
          }
          if (stamp) continue;
          if (observed) { ctx.fillStyle = '#9aeee015'; ctx.fillRect(pixelX, pixelY, size, size); }
          paint.glyph(ctx, cell.ch, cell.color, pixelX, pixelY, size, 1, EYES.has(cell.ch), cell.kind, cell, pose.facing);
          if (observed) { ctx.strokeStyle = '#9aeee077'; ctx.lineWidth = 1; ctx.strokeRect(pixelX, pixelY, size, size); }
        }
      }
    }
    paintedFish.length = owners.length = painted;
    for (const c of characters) if ((c.kind === 'food' || c.kind === 'seaweed') && visible(c)) { const pixel = c.kind === 'seaweed' ? this.seaweedScreen(c) : this.screen(c.x, c.y); paint.glyph(ctx, c.ch, c.color, pixel.x, pixel.y, size, c.kind === 'seaweed' ? weedAlpha(c, world.data.ecology, Date.now()) : 1, false, c.kind); if (c.kind === 'food' && world.data.tick - c.born >= CONFIG.foodLife) { ctx.strokeStyle = '#84a2b355'; ctx.strokeRect(pixel.x + size * .2, pixel.y + size * .2, size * .6, size * .6); } }
    const bubbleNow = Date.now();
    const illnesses = world.data.population?.illnesses;
    if (illnesses && Object.keys(illnesses).length) {
      const checked = new Set();
      for (const { id, cells } of this.fishRuns) {
        if (checked.has(id)) continue;
        checked.add(id);
        if (!illnessOf(world.data, id)) continue;
        const fish = this.fishPose(world, id);
        if (!fish) continue;
        const point = cellPosition(fish, cells[0]);
        if (!visible(point)) continue;
        const pixel = this.screen(point.x, point.y - 1.2);
        this.glyph(ctx, '郁', '#c1a0d8', pixel.x, pixel.y, size, .9);
      }
    }
    if (legend) this.drawLegend(world, legend, bubbleNow, size, visible, true);
    for (const bubble of Object.values(world.data.bubbles || {})) { const state = bubbleState(bubble, bubbleNow); if (!state || state.y > bottom || state.y + state.size < top || Math.abs(deltaX(state.x + state.size / 2, this.camera.x)) > (right - left) / 2 + state.size) continue; for (let y = 0; y < state.size; y++) for (let x = 0; x < state.size; x++) { const p = { x: state.x + x, y: state.y + y }; if (visible(p)) { const pixel = this.screen(p.x, p.y); paint.glyph(ctx, bubbleGlyph(bubble), BUBBLE_COLOR, pixel.x, pixel.y, size, 1, false, 'bubble'); } } }
    const { life } = world.data;
    if (this.greetingLife !== life || bubbleNow < this.greetingCheckedAt) {
      this.greetingLife = life;
      this.greetingCheckedAt = bubbleNow;
      this.greetings = greetingStories(life, bubbleNow);
    }
    for (const signal of friendSignals(world.data, bubbleNow, this.greetings)) {
      const fish = this.fishPose(world, signal.fish), cells = index.fishCells(signal.fish); if (!cells.length) continue;
      const xs = cells.map(c => fish.facing * c.x), p = { x: fish.x + (Math.min(...xs) + Math.max(...xs)) / 2, y: fish.y + Math.min(...cells.map(c => c.y)) - 1.4 }; if (!visible(p)) continue;
      const pixel = this.screen(p.x, p.y); this.glyph(ctx, signal.ch, '#d5eee0', pixel.x, pixel.y, size, signal.alpha, true);
    }
    if (occasion && occasion.kind !== 'whale') this.drawEvent(world, occasion, bubbleNow, size, visible);
    const monument = world.monument; monument.rows.forEach((row, dy) => Array.from(row).forEach((ch, dx) => { if (ch === ' ') return; const p = { x: monument.x + dx, y: monument.y + dy }; if (visible(p)) { const pixel = this.screen(p.x, p.y); paint.glyph(ctx, ch, '#b8b797', pixel.x, pixel.y, size, 1, false, 'monument'); } }));
    if (this.preview) { const p = this.preview; for (const c of p.cells || [{ x: 0, y: 0, ch: p.ch, color: p.color }]) { const pixel = this.screen(p.x + c.x, p.y + c.y); ctx.fillStyle = '#9fecd918'; ctx.fillRect(pixel.x, pixel.y, size, size); paint.glyph(ctx, c.ch, p.valid === false ? '#efaa99' : c.color, pixel.x, pixel.y, size, .65, false, p.kind === 'fish' ? 'fishPreview' : p.kind === 'scene' ? 'beadPreview' : 'preview'); } }
  }
  drawPopulation(world, size, visible) {
    if (this.rockWorld !== world || !this.rockCells) { this.rockCells = Object.values(world.data.rocks || {}); this.rockWorld = world; }
    const paint = this.scene3d || this;
    for (const c of this.rockCells) if (visible(c)) { const p = this.screen(c.x, c.y); paint.glyph(this.ctx, '岩', '#7c838b', p.x, p.y, size, .95, false, 'scene'); }
    for (const npc of Object.values(world.data.population?.predators || {})) for (const c of predatorCells(npc)) if (visible(c)) { const p = this.screen(c.x, c.y); paint.glyph(this.ctx, c.ch, c.color, p.x, p.y, size, 1, c.ch === '鲨', 'legend'); }
    const e = world.data.population?.eruption;
    if (!e) return;
    if (Date.now() < e.at + POPULATION.warning) { const p = { x: e.x, y: world.floorAt(e.x) - 2 }; if (visible(p)) { const pixel = this.screen(p.x, p.y); this.glyph(this.ctx, '震', '#eeb07a', pixel.x, pixel.y, size, .9, true); } }
    for (const c of Object.values(e.particles)) if (visible(c)) { const p = this.screen(c.x, c.y), hot = Date.now() < c.born + POPULATION.cooling; paint.glyph(this.ctx, hot ? '浆' : '岩', hot ? '#ff493b' : '#7c838b', p.x, p.y, size, 1, hot, hot ? 'breath' : 'scene'); }
  }
  drawLegend(world, legend, now, size, visible, beam) {
    const paint = this.scene3d || this;
    const colors = { cthulhu: { 克: '#a1b998', 苏: '#8db2a0', 鲁: '#6e988e' }, godzilla: { 哥: '#a3bb9d', 斯: '#719d92', 拉: '#a5c8bc' }, ship: { 幽: '#899f9c', 灵: '#c2d3ce', 船: '#a6bcb1' } };
    const scenery = legend.kind === 'ship' ? undefined : this.legendOccupants(world);
    const age = now - legend.started, fade = Math.max(0, Math.min(1, (legend.ends - now) / (legend.kind === 'ship' ? 8000 : 30000)));
    if (!beam && legend.kind !== 'ship' && age < 10000) for (let dx = -1; dx <= 1; dx++) { const p = { x: legend.x + dx, y: legend.floor - 1 }; if (visible(p)) { const pixel = this.screen(p.x, p.y); this.glyph(this.ctx, Array.from(legend.kind === 'cthulhu' ? '克苏鲁' : '哥斯拉')[dx + 1], '#a2beb4', pixel.x, pixel.y, size, .35 + .25 * Math.sin(age / 500), true); } }
    for (const cell of legendGeometry(world.data, legend, now, scenery)) {
      if ((cell.role === 'beam') !== beam || !visible(cell) || legend.kind !== 'ship' && !world.waterAt(cell.x, cell.y)) continue;
      const pixel = this.screen(cell.x, cell.y), glow = cell.role === 'beam' || cell.role === 'charge';
      paint.glyph(this.ctx, cell.ch, cell.role === 'beam' ? '#a8e5ff' : cell.role === 'charge' ? '#d0f0ff' : colors[legend.kind][cell.ch], pixel.x, pixel.y, size, fade * (legend.kind === 'ship' ? .82 : 1), glow, cell.role === 'beam' ? 'breath' : 'legend');
    }
  }
  legendOccupants(world) {
    if (this.legendSceneryTick !== world.data.tick || this.legendSceneryWorld !== world) {
      this.legendScenery = world.sceneryMap(true, this.currentIndex(world)?.sceneCells());
      this.legendSceneryTick = world.data.tick;
      this.legendSceneryWorld = world;
    }
    return this.legendScenery;
  }
  drawEvent(world, event, now, size, visible) {
    const bodies = (event.fishes || []).flatMap(id => this.viewport.fishCells(id));
    for (const glyph of eventGlyphs(world.data, event, now, bodies)) {
      if (!visible(glyph) || !world.waterAt(Math.round(glyph.x), Math.round(glyph.y))) continue;
      const pixel = this.screen(glyph.x, glyph.y); this.glyph(this.ctx, glyph.ch, glyph.color, pixel.x, pixel.y, size, glyph.alpha, glyph.glow);
    }
  }
  eventHit(x, y) {
    const point = this.point(x, y), state = this.world.data.population, eruption = state?.eruption;
    if (Object.values(state?.predators || {}).some(p => predatorCells(p).some(c => c.x === point.x && c.y === point.y))) return { kind: 'ecosystem', id: 'predator' };
    if (eruption && (Object.values(eruption.particles).some(c => c.x === point.x && c.y === point.y) || Date.now() < eruption.at + POPULATION.warning && Math.abs(deltaX(point.x, eruption.x)) <= 2 && point.y >= this.world.floorAt(eruption.x) - 3)) return { kind: 'ecosystem', id: 'volcano' };
    if ((this.rockCells || []).some(c => c.x === point.x && c.y === point.y)) return { kind: 'ecosystem', id: 'rock' };
    const legend = activeLegend(this.world.data, Date.now());
    if (legend) for (const c of legendGeometry(this.world.data, legend, Date.now(), legend.kind === 'ship' ? undefined : this.legendOccupants(this.world))) { const p = this.screen(c.x, c.y), size = this.cell * this.scale; if (x >= p.x && x <= p.x + size && y >= p.y && y <= p.y + size) return { kind: 'legend', id: legend.id }; }
    const event = activeEvent(this.world.data, Date.now()); if (event?.kind !== 'bottle') return null;
    const p = this.screen(eventPosition(event, Date.now()).x, eventPosition(event, Date.now()).y), size = this.cell * this.scale;
    return x >= p.x - size && x <= p.x + 2 * size && y >= p.y - size && y <= p.y + 1.5 * size ? { kind: 'event', id: event.id } : null;
  }
  weather(world, size) {
    const weather = weatherAt(world.data, Date.now()); if (!weather.active) return;
    const ctx = this.ctx, progress = (Date.now() - weather.started) / 1000;
    ctx.save();
    // A faint backdrop leaves characters legible, including on small screens.
    if (weather.type === 'light') {
      const y = this.screen(0, lightDepth(weather)).y, reach = 6 * size, gradient = ctx.createLinearGradient(0, y - reach, 0, y + reach);
      gradient.addColorStop(0, '#dbecbd00'); gradient.addColorStop(.5, '#dbecbd24'); gradient.addColorStop(1, '#dbecbd00'); ctx.fillStyle = gradient; ctx.fillRect(0, y - reach, this.width, reach * 2);
      const x = this.width * (.25 + .5 * progress / 55), surface = this.screen(0, 0).y; ctx.fillStyle = '#dbecbd0c'; ctx.beginPath(); ctx.moveTo(x, surface); ctx.lineTo(x + 34, surface); ctx.lineTo(x + 200, y + reach); ctx.lineTo(x + 100, y + reach); ctx.closePath(); ctx.fill();
    }
    if (weather.type === 'current') {
      ctx.strokeStyle = '#a5d8e32b'; ctx.lineWidth = 1;
      for (let row = 0; row < 8; row++) { const y = this.screen(0, 8 + row * 9).y; if (y < 0 || y > this.height) continue; for (let column = 0; column < 5; column++) { const x = ((column * this.width / 4 + progress * size * weather.direction) % (this.width + 80) + this.width + 80) % (this.width + 80) - 40; ctx.beginPath(); ctx.moveTo(x, y); ctx.quadraticCurveTo(x + 14, y - 4, x + 30, y); ctx.stroke(); } }
    }
    ctx.restore();
  }
  hit(x, y, paintedFrame = this) {
    const world = paintedFrame.world ?? this.world;
    if (!world) return null;
    const { paintedLeft, paintedTop, paintedSize, paintedFish, paintedCoordinates, paintedFishOwners, paintedCells } = paintedFrame;
    const p = { x: wrapX(Math.floor(paintedLeft + x / paintedSize)), y: Math.floor(paintedTop + y / paintedSize) };
    const monument = world.monument;
    if (p.x >= monument.x && p.x < monument.x + 8 && p.y >= monument.y && p.y < monument.y + 5) return { kind: 'monument' };
    // Select the last painted frame, including while the next index is building.
    for (let i = (paintedFish?.length || 0) - 1; i >= 0; i--) {
      const left = paintedCoordinates[i * 2], top = paintedCoordinates[i * 2 + 1];
      if (x < left || y < top || x >= left + paintedSize || y >= top + paintedSize) continue;
      const drawn = paintedFish[i], live = world.data.chars[drawn.id];
      if (live?.kind === 'fish' && live.entity === paintedFishOwners[i] && world.data.fishes[live.entity]) return { kind: 'fish', id: live.entity };
    }
    const painted = paintedCells?.get(worldKey(p.x, p.y));
    const live = painted && world.data.chars[painted.id];
    if (live?.kind === 'scene' && live.entity === painted.entity && world.data.scenes[live.entity]) return { kind: 'scene', id: live.entity, cell: live.id };
    return world === this.world ? this.eventHit(x, y) : null;
  }
  beginSnapshot(world, canvas) {
    const size = snapshotSize;
    canvas.width = Math.ceil(CONFIG.width * size);
    canvas.height = Math.ceil(CONFIG.depth * size);
    const ctx = canvas.getContext('2d');
    this.background(ctx, canvas.width, canvas.height, { x: CONFIG.width / 2, y: CONFIG.depth / 2 }, size, world);
    return (ch, color, x, y) => this.glyph(ctx, ch, color, x, y, size);
  }
  *snapshotGlyphs(world, draw) {
    const size = snapshotSize;
    const legend = activeLegend(world.data, world.data.tick); if (legend) for (const c of legendGeometry(world.data, legend, world.data.tick, world.sceneryMap())) if (legend.kind === 'ship' || world.waterAt(c.x, c.y)) draw(c.ch, c.role === 'beam' ? '#a8e5ff' : '#91b3a4', c.x * size, c.y * size);
    let visited = 0, fishTable, fishId, fish;
    const coordinates = {};
    for (const c of Object.values(world.data.rocks || {})) { if (++visited % 256 === 0) yield; draw('岩', '#7c838b', c.x * size, c.y * size); }
    for (const p of Object.values(world.data.population?.predators || {})) for (const c of predatorCells(p)) draw(c.ch, c.color, c.x * size, c.y * size);
    for (const c of Object.values(world.data.population?.eruption?.particles || {})) { const hot = world.data.tick < c.born + POPULATION.cooling; draw(hot ? '浆' : '岩', hot ? '#ff493b' : '#7c838b', c.x * size, c.y * size); }
    for (const id in world.data.chars) {
      if (++visited % 256 === 0) {
        yield;
        fishTable = undefined;
      }
      const c = world.data.chars[id]; if (!c) continue;
      if (c.kind === 'fish') {
        const fishes = world.data.fishes;
        if (fishes !== fishTable || c.entity !== fishId) {
          fishTable = fishes;
          fishId = c.entity;
          const slot = SimulationRows.current(fishes)?.at(fishId);
          fish = slot?.frame && Object.getOwnPropertyDescriptor(fishes, fishId)?.get === slot.read
            ? slot.frame.readPose(slot.index, coordinates) : fishes[fishId];
        }
        if (fish) draw(c.ch, c.color, wrapX(fish.x + fish.facing * c.x) * size, (fish.y + c.y) * size);
      } else if (c.kind === 'scene') {
        const scene = world.data.scenes[c.entity];
        if (scene) draw(c.ch, c.color, wrapX(scene.x + c.x) * size, (scene.y + c.y) * size);
      } else if (c.kind === 'food' || c.kind === 'seaweed') draw(c.ch, c.color, wrapX(c.x) * size, c.y * size);
    }
    for (const bubble of Object.values(world.data.bubbles || {})) { const state = bubbleState(bubble, world.data.tick); if (!state) continue; for (let y = 0; y < state.size; y++) for (let x = 0; x < state.size; x++) draw(bubbleGlyph(bubble), BUBBLE_COLOR, wrapX(state.x + x) * size, (state.y + y) * size); }
  }
  *paintSnapshot(world, canvas) {
    yield* this.snapshotGlyphs(world, this.beginSnapshot(world, canvas));
  }
  snapshot(world) {
    const canvas = document.createElement('canvas');
    const painting = this.paintSnapshot(world, canvas);
    while (!painting.next().done) { /* synchronous backup/export reader */ }
    return canvas.toDataURL('image/webp', .82);
  }
  async snapshotAsync(world) {
    if (typeof Worker === 'function' && typeof OffscreenCanvas === 'function') return this.snapshotInWorker(world);
    const canvas = document.createElement('canvas');
    let start = performance.now();
    for (const _ of this.paintSnapshot(world, canvas)) {
      if (performance.now() - start < 5) continue;
      await new Promise(resolve => setTimeout(resolve, 0));
      start = performance.now();
    }
    const blob = await new Promise(resolve => canvas.toBlob(resolve, 'image/webp', .82));
    return snapshotDataUrl(blob);
  }
  async snapshotInWorker(world) {
    const worker = new Worker(new URL('./snapshot-worker.js', import.meta.url), { type: 'module' });
    let closed = false;
    const picture = new Promise((resolve, reject) => {
      worker.onmessage = ({ data }) => data.error ? reject(new Error(data.error)) : resolve(data.blob);
      worker.onerror = worker.onmessageerror = event => reject(new Error(event.message || '无法生成世界合影'));
    });
    const sendGlyphs = async () => {
      worker.postMessage({ depths: Array.from({ length: CONFIG.width }, (_, x) => world.floorAt(x)) });
      let glyphs = [], start = performance.now();
      const draw = (ch, color, x, y) => { glyphs.push(ch, color, x, y); };
      for (const _ of this.snapshotGlyphs(world, draw)) {
        if (performance.now() - start < 1 && glyphs.length < 4096) continue;
        worker.postMessage({ glyphs });
        glyphs = [];
        await new Promise(resolve => setTimeout(resolve, 0));
        if (closed) return;
        start = performance.now();
      }
      if (glyphs.length) worker.postMessage({ glyphs });
      worker.postMessage({ finish: true });
    };
    try {
      const [blob] = await Promise.all([picture, sendGlyphs()]);
      return snapshotDataUrl(blob);
    } finally {
      closed = true;
      worker.terminate();
    }
  }
}
