import { WebGL2Scene3D } from './webgl2-3d-scene.js';
import { WebGL2Entities3D } from './webgl2-3d-entities.js';
import { checkGL } from './gl-resources.js';
import { GLYPH_FRAGMENT } from './glyph-fragment.js';
import { GlyphAtlasRGBA, MAX_ATLAS_PAGES } from './glyph-atlas-rgba.js';
import { HitGrid } from './hit-grid.js';
import { fishPoseVersion, normalizeViewSnapshot, EYES } from './view-adapter.js';
import { deltaX, wrapX } from '../geography.js';

const RECT_VERTEX = `#version 300 es
layout(location=0) in vec4 rect;
layout(location=1) in vec4 color;
layout(location=2) in vec3 shape;
uniform vec2 viewport;
out vec4 tint;
void main() {
  vec2 p = vec2(float(gl_VertexID & 1), float(gl_VertexID >> 1));
  vec2 pixel = rect.xy + p * rect.zw + vec2(p.y * (shape.x + p.x * shape.y), 0.);
  gl_Position = vec4(pixel / viewport * vec2(2., -2.) + vec2(-1., 1.), 0., 1.);
  tint = vec4(color.rgb, mix(color.a, shape.z, p.y));
}`;
const RECT_FRAGMENT = `#version 300 es
precision highp float;
in vec4 tint;
out vec4 outputColor;
void main() { outputColor = vec4(tint.rgb * tint.a, tint.a); }`;
const GLYPH_VERTEX = `#version 300 es
layout(location=0) in vec4 rect;
layout(location=1) in vec4 uv;
layout(location=2) in vec2 opacityPage;
uniform vec2 viewport;
out vec2 texCoord;
out float alpha;
flat out int page;
void main() {
  vec2 p = vec2(float(gl_VertexID & 1), float(gl_VertexID >> 1));
  gl_Position = vec4((rect.xy + p * rect.zw) / viewport * vec2(2., -2.) + vec2(-1., 1.), 0., 1.);
  texCoord = mix(uv.xy, uv.zw, p);
  alpha = opacityPage.x;
  page = int(opacityPage.y);
}`;
function program(gl, vertex, fragment) {
  const shaders = [];
  const result = gl.createProgram();
  if (!result) throw new Error('Failed to create WebGL program');
  try {
    checkGL(gl, 'createProgram');
    for (const [type, source] of [[gl.VERTEX_SHADER, vertex], [gl.FRAGMENT_SHADER, fragment]]) {
      const shader = gl.createShader(type);
      if (!shader) throw new Error('Failed to create WebGL shader');
      shaders.push(shader);
      checkGL(gl, 'createShader');
      gl.shaderSource(shader, source);
      gl.compileShader(shader);
      if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) throw new Error(gl.getShaderInfoLog(shader));
      gl.attachShader(result, shader);
    }
    gl.linkProgram(result);
    if (!gl.getProgramParameter(result, gl.LINK_STATUS)) throw new Error(gl.getProgramInfoLog(result));
    checkGL(gl, 'linkProgram');
    for (const shader of shaders) gl.detachShader?.(result, shader);
    return result;
  } catch (error) {
    gl.deleteProgram(result);
    throw error;
  } finally {
    for (const shader of shaders) gl.deleteShader(shader);
  }
}

class InstanceBatch {
  constructor(gl, vertex, fragment, fields) {
    this.gl = gl;
    this.used = 0;
    try {
      this.program = program(gl, vertex, fragment);
      this.viewport = gl.getUniformLocation(this.program, 'viewport');
      this.buffer = gl.createBuffer();
      if (!this.buffer) throw new Error('Failed to create WebGL instance buffer');
      checkGL(gl, 'createBuffer');
      this.vao = gl.createVertexArray();
      if (!this.buffer || !this.vao) throw new Error('Failed to create WebGL instance buffer or vertex array');
      checkGL(gl, 'createVertexArray');
      this.stride = fields.reduce((a, b) => a + b, 0);
      this.data = new Float32Array(this.stride * 256);
      gl.bindVertexArray(this.vao);
      gl.bindBuffer(gl.ARRAY_BUFFER, this.buffer);
      gl.bufferData(gl.ARRAY_BUFFER, this.data, gl.STREAM_DRAW, 0, this.data.length);
      checkGL(gl, 'instance buffer allocation');
      let offset = 0;
      for (let i = 0; i < fields.length; i++) {
        gl.enableVertexAttribArray(i);
        gl.vertexAttribPointer(i, fields[i], gl.FLOAT, false, this.stride * 4, offset * 4);
        gl.vertexAttribDivisor(i, 1);
        offset += fields[i];
      }
      checkGL(gl, 'instance setup');
      gl.bindVertexArray(null);
    } catch (error) {
      this.dispose();
      throw error;
    }
  }
  reserve() {
    const i = this.used;
    this.used += this.stride;
    if (this.used > this.data.length) {
      const larger = new Float32Array(this.data.length * 2);
      larger.set(this.data);
      this.data = larger;
    }
    return i;
  }
  append(data) {
    const end = this.used + data.length;
    if (end > this.data.length) {
      const larger = new Float32Array(Math.max(end, this.data.length * 2));
      larger.set(this.data);
      this.data = larger;
    }
    this.data.set(data, this.used);
    this.used = end;
  }
  draw(width, height) {
    if (!this.used) return false;
    const gl = this.gl;
    gl.useProgram(this.program);
    gl.uniform2f(this.viewport, width, height);
    gl.bindVertexArray(this.vao);
    gl.bindBuffer(gl.ARRAY_BUFFER, this.buffer);
    // Replace the buffer's contents in one streaming upload. Previously
    // submitted batches can consume their data while the next is uploaded.
    gl.bufferData(gl.ARRAY_BUFFER, this.data, gl.STREAM_DRAW, 0, this.used);
    gl.drawArraysInstanced(gl.TRIANGLE_STRIP, 0, 4, this.used / this.stride);
    this.used = 0;
    return true;
  }
  dispose() {
    const gl = this.gl;
    if (this.buffer) gl.deleteBuffer(this.buffer);
    if (this.vao) gl.deleteVertexArray(this.vao);
    if (this.program) gl.deleteProgram(this.program);
    this.buffer = this.vao = this.program = null;
    this.used = 0;
    this.data = null;
  }
}

const clamp = x => Math.max(0, Math.min(1, x));
const LEGEND_COLORS = {
  cthulhu: { 克: '#a1b998', 苏: '#8db2a0', 鲁: '#6e988e' },
  godzilla: { 哥: '#a3bb9d', 斯: '#719d92', 拉: '#a5c8bc' },
  ship: { 幽: '#899f9c', 灵: '#c2d3ce', 船: '#a6bcb1' },
};
const EMPTY = [];
const ownValues = object => Array.isArray(object) ? object : Object.values(object ?? {});
const positive = n => Number.isFinite(n) && n > 0;
const MAX_SURFACE_SIZE = 16384;
const validDimensions = (width, height, dpr, maxSurfaceSize) => positive(width) && positive(height) && positive(dpr) &&
  width <= MAX_SURFACE_SIZE && height <= MAX_SURFACE_SIZE &&
  width * dpr <= maxSurfaceSize && height * dpr <= maxSurfaceSize &&
  Math.round(width * dpr) > 0 && Math.round(height * dpr) > 0;
const ATLAS_UNITS = MAX_ATLAS_PAGES;

export class WebGL2Renderer {
  constructor(canvas, options = {}) {
    this.canvas = canvas;
    const gl = this.gl = canvas.getContext('webgl2', {
      alpha: false, antialias: false, desynchronized: true, powerPreference: 'high-performance',
    });
    if (!gl) throw new Error('WebGL2 is unavailable');
    const maxTex = gl.getParameter?.(gl.MAX_TEXTURE_SIZE);
    this.maxSurfaceSize = Number.isFinite(maxTex) && maxTex > 0 ? Math.min(maxTex, MAX_SURFACE_SIZE) : MAX_SURFACE_SIZE;
    this.atlas = new GlyphAtlasRGBA(gl, options.atlas ?? options);
    this.hitGrid = new HitGrid(options.hitGrid);
    this.targetValidator = null;
    this.mode = '2d';
    this.width = this.height = 0;
    this.dpr = 1;
    this.frame = this.drawCalls = this.glyphCount = 0;
    this.glyphCache = [new Map(), new Map()];
    this.paletteEntries = [];
    this.flush = () => {
      this.flushGlyphs();
      this.entities3d?.flushAtlasConsumers();
      // A full page can now be recycled; no cached UV may survive the flush.
      for (const cache of this.glyphCache) cache.clear();
      this.paletteEntries.length = 0;
    };
    try {
      this.rects = new InstanceBatch(gl, RECT_VERTEX, RECT_FRAGMENT, [4, 4, 3]);
      this.glyphs = new InstanceBatch(gl, GLYPH_VERTEX, GLYPH_FRAGMENT, [4, 4, 2]);
      gl.useProgram(this.glyphs.program);
      for (let i = 0; i < ATLAS_UNITS; i++) gl.uniform1i(gl.getUniformLocation(this.glyphs.program, `uAtlas${i}`), i);
      gl.disable(gl.DEPTH_TEST);
      gl.disable(gl.CULL_FACE);
      gl.enable(gl.BLEND);
      gl.blendFunc(gl.ONE, gl.ONE_MINUS_SRC_ALPHA);
    } catch (error) {
      this.dispose();
      throw error;
    }
  }
  resize({ width, height, dpr = 1 }) {
    if (this.disposed || !validDimensions(width, height, dpr, this.maxSurfaceSize)) return;
    if (width === this.width && height === this.height && dpr === this.dpr) return;
    this.width = width; this.height = height; this.dpr = dpr;
    this.canvas.width = Math.round(width * dpr);
    this.canvas.height = Math.round(height * dpr);
    this.gl.viewport(0, 0, this.canvas.width, this.canvas.height);
  }
  rect(x, y, w, h, r, g, b, a = 1, shift = 0, spread = 0, bottomAlpha = a) {
    if (w <= 0 || h <= 0 || y + h < 0 || y >= this.height) return;
    if (this.glyphs.used) this.flushGlyphs();
    const buffer = this.rects, i = buffer.reserve(), data = buffer.data;
    data[i] = x; data[i + 1] = y; data[i + 2] = w; data[i + 3] = h;
    data[i + 4] = r / 255; data[i + 5] = g / 255; data[i + 6] = b / 255; data[i + 7] = a;
    data[i + 8] = shift; data[i + 9] = spread; data[i + 10] = bottomAlpha;
  }
  border(x, y, size, r, g, b, a) {
    this.rect(x, y, size, 1, r, g, b, a);
    this.rect(x, y + size - 1, size, 1, r, g, b, a);
    this.rect(x, y + 1, 1, size - 2, r, g, b, a);
    this.rect(x + size - 1, y + 1, 1, size - 2, r, g, b, a);
  }
  screenX(x) { return deltaX(x, this.cameraX) * this.size + this.width / 2; }
  screenY(y) { return (y - this.cameraY) * this.size + this.height / 2; }
  visible(x, y) {
    const s = this.size;
    return x > -2 * s && x < this.width + s && y > -2 * s && y < this.height + s;
  }
  background(v) {
    const w = this.width, h = this.height, s = this.size, top = this.screenY(0);
    // Opaque water bands cover the middle. Overlap their edges by one CSS
    // pixel so fractional camera positions round identically at every DPR.
    this.rect(0, 0, w, Math.min(h, top + 1), 4, 18, 31);
    const bottom = Math.max(0, top + Math.ceil(v.worldDepth / 3) * 3 * s);
    this.rect(0, bottom, w, h - bottom, 4, 18, 31);
    for (let row = 0; row < v.worldDepth; row += 3) {
      const d = row / v.worldDepth;
      this.rect(0, top + row * s, w, 3 * s + 1, Math.round(26 - d * 23), Math.round(79 - d * 61), Math.round(108 - d * 74));
    }
    this.rect(0, top, w, Math.max(1, s / 7), 109, 191, 197, .3);
    this.rect(0, top, w, s, 109, 191, 197, .06);
    for (let y = Math.max(0, Math.floor(top)); y < h; y += s) this.rect(0, y, w, 1, 184, 238, 238, .02);
    for (let x = Math.floor(this.left) - 1; x <= Math.ceil(this.left + w / s); x++) {
      const py = this.screenY(v.terrainDepths[wrapX(x)]), px = (x - this.left) * s;
      this.rect(px, py, s + 1, h - py, 16, 45, 54);
    }
    this.weather(v);
  }
  weather(v) {
    const w = this.width, h = this.height, s = this.size, top = this.screenY(0);
    const weather = v.weather;
    if (!weather || weather.active === false) return;
    const progress = (v.now - weather.started) / 1000;
    if (weather.type === 'light') {
      const y = this.screenY(weather.depth ?? 29), reach = 6 * s;
      this.rect(0, y - reach, w, reach, 219, 236, 189, 0, 0, 0, .14);
      this.rect(0, y, w, reach, 219, 236, 189, .14, 0, 0, 0);
      this.rect(w * (.25 + .5 * progress / 55), top, 34, y + reach - top, 219, 236, 189, .047, 100, 66);
    } else if (weather.type === 'current') {
      for (let row = 0; row < 8; row++) {
        const y = this.screenY(8 + row * 9);
        if (y < 0 || y > h) continue;
        for (let column = 0; column < 5; column++) {
          const x = ((column * w / 4 + progress * s * weather.direction) % (w + 80) + w + 80) % (w + 80) - 40;
          // Two gently slanted, one-pixel segments approximate the CPU arc.
          this.rect(x, y - 2, 15, 1, 165, 216, 227, .17);
          this.rect(x + 15, y - 1, 15, 1, 165, 216, 227, .17);
        }
      }
    }
  }
  flushGlyphs() {
    if (!this.glyphs?.used) return;
    const gl = this.gl;
    const pages = this.atlas.pages;
    for (let i = 0; i < ATLAS_UNITS; i++) {
      gl.activeTexture(gl.TEXTURE0 + i);
      gl.bindTexture(gl.TEXTURE_2D, (pages[i] ?? pages[0]).texture);
    }
    gl.activeTexture(gl.TEXTURE0);
    if (this.glyphs.draw(this.width, this.height)) this.drawCalls++;
  }
  flushRects() {
    if (this.rects.draw(this.width, this.height)) this.drawCalls++;
  }
  glyph(ch, color, x, y, alpha = 1, glow = false, style = this.is3d ? 'extruded:scene' : 'plain') {
    if (!ch || ch === ' ' || !(alpha > 0) || !this.visible(x, y)) return;
    this.emitGlyph(ch, color, x, y, alpha, glow, style);
  }
  emitGlyph(ch, color, x, y, alpha, glow, style = 'plain') {
    if (this.rects.used) this.flushRects();
    color ??= '#ffffff';
    const cache = this.glyphCache[glow ? 1 : 0];
    const key = style === 'plain' ? ch : style + '\0' + ch;
    let byChar = cache.get(color), entry = byChar?.get(key);
    if (!entry) {
      entry = this.atlas.acquire(ch, color, this.pixelSize, glow, this.flush, style);
      // acquire can synchronously flush and invalidate every cached entry.
      byChar = cache.get(color);
      if (!byChar) cache.set(color, byChar = new Map());
      byChar.set(key, entry);
    }
    this.writeGlyph(entry, x, y, alpha);
  }
  writeGlyph(entry, x, y, alpha) {
    const pad = entry.padRatio * this.size, extent = this.size + 2 * pad;
    const buffer = this.glyphs, i = buffer.reserve(), data = buffer.data;
    data[i] = x - pad; data[i + 1] = y - pad; data[i + 2] = extent; data[i + 3] = extent;
    data[i + 4] = entry.u0; data[i + 5] = entry.v0; data[i + 6] = entry.u1; data[i + 7] = entry.v1; data[i + 8] = alpha; data[i + 9] = entry.page;
    this.glyphCount++;
  }
  glyphCell(c, alpha = c.alpha ?? 1, glow = c.glow ?? false, color = c.color, style) {
    this.glyph(c.ch, color, this.screenX(c.x), this.screenY(c.y), alpha, glow, style);
  }
  target(kind, id, x, y, width = this.size, height = this.size) {
    if (x + width >= 0 && y + height >= 0 && x < this.width && y < this.height) {
      this.hitGrid.addEventTarget(kind, id, x, y, x + width, y + height);
    }
  }
  previewCells(p) { return p.cells ?? [{ x: 0, y: 0, ch: p.ch, color: p.color }]; }
  population(v) {
    // Hit targets intentionally retain the CPU priority predator > volcano > rock.
    for (const c of v.predators) this.target('ecosystem', 'predator', this.screenX(c.x), this.screenY(c.y));
    const e = v.eruption;
    if (e) {
      if (v.now < e.at + 30000) {
        const y = this.screenY(v.terrainDepths[wrapX(e.x)] - 3);
        this.hitGrid.addEventTarget('ecosystem', 'volcano', this.screenX(e.x - 2), y, this.screenX(e.x - 2) + 5 * this.size, this.height);
      }
      for (const c of ownValues(e.particles)) this.target('ecosystem', 'volcano', this.screenX(c.x), this.screenY(c.y));
    }
    for (const c of v.rocks) {
      const x = this.screenX(c.x), y = this.screenY(c.y);
      this.glyph('岩', '#7c838b', x, y, .95);
      this.target('ecosystem', 'rock', x, y);
    }
    for (const c of v.predators) this.glyphCell(c, 1, c.glow ?? c.ch === '鲨', c.color ?? '#d9ab86', this.is3d ? 'extruded:legend' : 'plain');
    if (e) {
      if (v.now < e.at + 30000) this.glyph('震', '#eeb07a', this.screenX(e.x), this.screenY(v.terrainDepths[wrapX(e.x)] - 2), .9, true, this.is3d ? 'extruded:breath' : 'plain');
      for (const c of ownValues(e.particles)) {
        const hot = v.now < c.born + 600000;
        this.glyph(hot ? '浆' : '岩', hot ? '#ff493b' : '#7c838b', this.screenX(c.x), this.screenY(c.y), 1, hot);
      }
    }
  }
  legend(v, beam) {
    const l = v.legend;
    if (!l) return;
    const fade = l.ends === undefined ? 1 : clamp((l.ends - v.now) / (l.kind === 'ship' ? 8000 : 30000));
    const age = v.now - l.started;
    if (!beam && l.kind !== 'ship' && age < 10000 && Number.isFinite(l.floor)) {
      const chars = l.kind === 'cthulhu' ? '克苏鲁' : '哥斯拉';
      for (let i = 0; i < 3; i++) this.glyph(chars[i], '#a2beb4', this.screenX(l.x + i - 1), this.screenY(l.floor - 1), .35 + .25 * Math.sin(age / 500), true, this.is3d ? 'extruded:legend' : 'plain');
    }
    for (const c of l.cells ?? EMPTY) {
      if ((c.role === 'beam') !== beam) continue;
      const x = this.screenX(c.x), y = this.screenY(c.y);
      if (l.kind !== 'ship' && (c.y < 0 || c.y >= v.terrainDepths[Math.floor(wrapX(c.x))])) continue;
      this.glyph(c.ch, c.color ?? (beam ? '#a8e5ff' : c.role === 'charge' ? '#d0f0ff' : LEGEND_COLORS[l.kind]?.[c.ch]), x, y,
        c.alpha ?? fade * (l.kind === 'ship' ? .82 : 1), c.glow ?? (beam || c.role === 'charge'), this.is3d ? (beam ? 'extruded:breath' : 'extruded:legend') : 'plain');
      if (l.id != null) this.target('legend', l.id, x, y);
    }
  }
  event(v) {
    const e = v.event;
    if (!e) return;
    for (const c of e.glyphs ?? EMPTY) {
      const rx = Math.round(c.x), ry = Math.round(c.y);
      if (!Number.isFinite(rx) || !Number.isFinite(ry) || ry < 0 || ry >= v.terrainDepths[wrapX(rx)]) continue;
      this.glyphCell(c);
    }
    if (e.kind === 'bottle' && e.position) {
      const p = e.position, s = this.size;
      this.target('event', e.id, this.screenX(p.x) - s, this.screenY(p.y) - s, 3 * s, 2.5 * s);
    }
  }
  fish(v, fish) {
    const s = this.size, w = this.width, h = this.height;
    const baseX = deltaX(fish.x, this.cameraX), baseY = this.screenY(fish.y);
    const bound = fish.bounds;
    if (bound && (baseY + bound.maxY * s < -2 * s || baseY + bound.minY * s > h + s ||
      Math.abs(baseX) > w / (2 * s) + 2 + Math.max(Math.abs(bound.minX), Math.abs(bound.maxX)))) return;
    let sick = v.sickFishIds.has(fish.id) && !this.sickDrawn.has(fish.id);
    const observed = v.observedFish === fish.id;
    const palette = v.fishGlyphPalette, glyphIndices = fish.glyphIndices;
    for (let i = 0; i < fish.cells.length; i++) {
      const c = fish.cells[i];
      const y = baseY + c.y * s;
      if (y <= -2 * s || y >= h + s) continue;
      let dx = baseX + fish.facing * c.x;
      if (dx < -500 || dx >= 500) dx = deltaX(fish.x + fish.facing * c.x, this.cameraX);
      const x = dx * s + w / 2;
      if (x <= -2 * s || x >= w + s) continue;
      if (observed) this.rect(x, y, s, s, 154, 238, 224, 0x15 / 255);
      if (palette && glyphIndices) {
        const index = glyphIndices[i];
        if (index >= 0) {
          if (this.rects.used) this.flushRects();
          let entry = this.paletteEntries[index];
          if (!entry) {
            const style = palette[index];
            entry = this.atlas.acquire(style.ch, style.color, this.pixelSize, style.glow, this.flush);
            this.paletteEntries[index] = entry;
          }
          this.writeGlyph(entry, x, y, 1);
        }
      } else if (c.ch && c.ch !== ' ') this.emitGlyph(c.ch, c.color, x, y, 1, EYES.has(c.ch));
      if (observed) this.border(x, y, s, 154, 238, 224, 0x77 / 255);
      this.hitGrid.addFishCell(x, y, s, c.id, fish.id, this.order++);
      if (sick) {
        sick = false;
        this.sickDrawn.add(fish.id);
        this.sickPositions.push({ x, y });
      }
    }
  }
  setTargetValidator(fn) {
    if (fn != null && typeof fn !== 'function') throw new TypeError('WebGL2Renderer.setTargetValidator requires a function or null');
    this.targetValidator = fn ?? null;
  }
  drawFish2D(v) {
    const pose = v.observedFish == null && !v.sickFishIds.size && fishPoseVersion(v.fishes, v.fishGlyphPalette);
    const cached = this.fishLayer;
    const sameView = pose && cached?.pose === pose && cached.size === this.size && cached.dpr === this.dpr &&
      cached.x === this.cameraX && cached.y === this.cameraY && cached.width === this.width && cached.height === this.height;
    if (sameView && cached.vertices && cached.evictions === this.atlas.evictions) {
      // Pin the retained UVs until these instances have been submitted.
      for (const entry of cached.entries) entry.epoch = this.atlas.epoch;
      if (cached.vertices.length && this.rects.used) this.flushRects();
      this.glyphs.append(cached.vertices);
      this.glyphCount += cached.vertices.length / this.glyphs.stride;
      this.order = cached.order;
      this.hitGrid.current.fishSource = cached.hits;
      return;
    }
    const start = this.glyphs.used, flushes = this.atlas.flushes;
    for (const fish of v.fishes) if (fish.id !== v.observedFish) this.fish(v, fish);
    if (v.observedFish != null) for (const fish of v.fishes) if (fish.id === v.observedFish) this.fish(v, fish);
    // Capture only a repeated, settled view. A moving camera or interpolated
    // pose keeps streaming its normal batch without making an extra copy.
    if (sameView && this.atlas.flushes === flushes) {
      cached.vertices = this.glyphs.data.slice(start, this.glyphs.used);
      cached.entries = this.paletteEntries.filter(Boolean);
      cached.evictions = this.atlas.evictions;
      cached.hits = this.hitGrid.current;
      cached.order = this.order;
      cached.hits.retained = true;
    } else {
      this.fishLayer = pose ? { pose, size: this.size, dpr: this.dpr, x: this.cameraX, y: this.cameraY,
        width: this.width, height: this.height } : null;
    }
  }
  setMode(mode) {
    this.mode = mode === '3d' ? '3d' : '2d';
  }
  ensure3D() {
    if (this.scene3d) return;
    let scene;
    try {
      scene = new WebGL2Scene3D(this.gl);
      this.entities3d = new WebGL2Entities3D(this.gl);
      this.scene3d = scene;
    } catch (error) {
      scene?.dispose();
      throw error;
    }
  }
  draw(snapshot, now = performance.now()) {
    if (this.disposed) return;
    const v = normalizeViewSnapshot({ width: this.width, height: this.height, dpr: this.dpr, ...snapshot, mode: snapshot?.mode ?? this.mode });
    const s = v.cell * v.scale;
    if (!validDimensions(v.width, v.height, v.dpr, this.maxSurfaceSize) || !positive(v.cell) || !positive(v.scale) || !positive(s) ||
      !positive(s * v.dpr) || !Number.isFinite(v.camera.x) || !Number.isFinite(v.camera.y) ||
      Math.ceil(v.width / s) > MAX_SURFACE_SIZE || Math.ceil(v.height / s) > MAX_SURFACE_SIZE ||
      !positive(v.worldDepth) || v.worldDepth > 4096) return;
    this.is3d = v.mode === '3d';
    const gl = this.gl, activeTexture = this.is3d ? gl.getParameter(gl.ACTIVE_TEXTURE) : null;
    const initializing3D = this.is3d && !this.scene3d;
    try {
    if (this.is3d) this.ensure3D();
    this.resize(v);
    this.size = s;
    this.pixelSize = s * this.dpr;
    this.cameraX = wrapX(v.camera.x); this.cameraY = v.camera.y;
    this.left = this.cameraX - this.width / (2 * s);
    const top = this.cameraY - this.height / (2 * s);
    this.drawCalls = this.glyphCount = this.order = 0;
    this.atlas.beginFrame();
    for (const cache of this.glyphCache) cache.clear();
    this.paletteEntries.length = 0;
    this.hitGrid.beginFrame({ revision: v.revision ?? ++this.frame, at: now, paintedLeft: this.left, paintedTop: top,
      paintedSize: s, width: this.width, height: this.height, monument: v.monument });
    if (this.is3d) {
      this.drawCalls += this.scene3d.drawBackdrop(v);
      this.drawCalls += this.scene3d.drawWaterLight(v, now);
      this.weather(v);
    } else {
      this.background(v);
      for (let x = Math.floor(this.left) - 1; x <= Math.ceil(this.left + this.width / s); x++) {
      const py = this.screenY(v.terrainDepths[wrapX(x)]);
      this.glyph('底', '#527d72', (x - this.left) * s, py, .8);
    }
    }
    this.population(v);
    this.legend(v, false);
    if (v.event?.kind === 'whale') this.event(v);
    if (this.is3d) {
      this.entities3d.begin(this, v, now);
      this.entities3d.scenery(v);
    } else {
    const pulse = .8 + .2 * Math.sin(v.now / 450);
    for (const c of v.sceneCells) {
      const x = this.screenX(c.x), y = this.screenY(c.y);
      if (!this.visible(x, y)) continue;
      const selected = v.selected === c.entity && (!c.chat || v.selectedCell === c.id), echo = v.echoIds.has(c.id);
      this.glyph(c.ch, echo ? '#d7efe1' : c.color, x, y, selected ? 1 : echo ? pulse : .85, echo);
      this.hitGrid.addSceneCell(c.x, c.y, c.id, c.entity);
      if (selected) this.border(x, y, s, 183, 247, 222, 0x55 / 255);
    }
    }
    (this.sickDrawn ??= new Set()).clear();
    (this.sickPositions ??= []).length = 0;
    if (this.is3d) this.entities3d.fish(v);
    else this.drawFish2D(v);
    for (const c of v.consumables) {
      const x = this.screenX(c.x), y = this.screenY(c.y);
      if (!this.visible(x, y)) continue;
      this.glyph(c.ch, c.color, x, y, c.alpha ?? 1, c.glow ?? false, this.is3d ? 'extruded:' + c.kind : 'plain');
      if (c.kind === 'food' && v.tick - c.born >= v.foodLifeMs) {
        this.border(x + s * .2, y + s * .2, s * .6, 132, 162, 179, 0x55 / 255);
      }
    }
    for (const p of this.sickPositions) this.glyph('郁', '#c1a0d8', p.x, p.y - 1.2 * s, .9);
    this.legend(v, true);
    for (const b of v.bubbles) for (let y = 0; y < b.size; y++) for (let x = 0; x < b.size; x++) {
      this.glyph(b.ch ?? '泡', b.color ?? '#ffffff', this.screenX(b.x + x), this.screenY(b.y + y), b.alpha ?? 1, false, this.is3d ? 'extruded:bubble' : 'plain');
    }
    for (const signal of v.friendSignals) {
      let x = signal.x, y = signal.y;
      if (x === undefined || y === undefined) {
        let baseFish;
        let minX = Infinity, maxX = -Infinity, minY = Infinity;
        for (const fish of v.fishes) {
          if (fish.id !== signal.fish) continue;
          baseFish ??= fish;
          for (const c of fish.cells) {
            const dx = fish.facing * c.x;
            minX = Math.min(minX, dx); maxX = Math.max(maxX, dx); minY = Math.min(minY, c.y);
          }
        }
        if (!baseFish || minX === Infinity) continue;
        x = baseFish.x + (minX + maxX) / 2; y = baseFish.y + minY - 1.4;
      }
      this.glyph(signal.ch, '#d5eee0', this.screenX(x), this.screenY(y), signal.alpha ?? 1, true);
    }
    if (v.event?.kind !== 'whale') this.event(v);
    if (v.monument) {
      const m = v.monument;
      for (let y = 0; y < m.rows.length; y++) {
        let x = 0;
        for (const ch of m.rows[y]) this.glyph(ch, '#b8b797', this.screenX(m.x + x++), this.screenY(m.y + y), 1, false, this.is3d ? 'extruded:monument' : 'plain');
      }
    }
    if (v.preview) {
      for (const c of this.previewCells(v.preview)) {
        const x = this.screenX(v.preview.x + c.x), y = this.screenY(v.preview.y + c.y);
        if (!this.visible(x, y)) continue;
        this.rect(x, y, s, s, 159, 236, 217, 0x18 / 255);
        const color = v.preview.valid === false ? '#efaa99' : c.color;
        if (this.is3d) {
          this.flushRects(); this.flushGlyphs();
          this.entities3d.preview(v.preview, c, color, x, y);
        } else this.glyph(c.ch, color, x, y, .65);
      }
    }
    this.flushRects();
    this.flushGlyphs();
    this.hitGrid.endFrame();
    } catch (error) {
      if (initializing3D) {
        this.scene3d?.dispose();
        this.entities3d?.dispose();
        this.scene3d = this.entities3d = null;
      }
      throw error;
    } finally {
      if (Number.isFinite(activeTexture)) gl.activeTexture(activeTexture);
    }
  }
  hit(x, y, options = {}) {
    const callerValidate = options?.validate;
    const boundValidator = this.targetValidator;
    const live = callerValidate ?? boundValidator;
    if (typeof live !== 'function' || (callerValidate != null && typeof callerValidate !== 'function')) {
      throw new TypeError('WebGL2Renderer.hit requires a live validate function');
    }
    const validate = callerValidate && boundValidator ? target => callerValidate(target) && boundValidator(target) : live;
    return this.hitGrid.hit(x, y, { ...options, validate });
  }
  stats() {
    return { drawCalls: this.drawCalls, glyphs: this.glyphCount, atlas: this.atlas.stats(), frames: this.hitGrid.frames.length };
  }
  dispose() {
    this.fishLayer = null;
    if (this.disposed) return;
    this.disposed = true;
    this.gl.useProgram(null);
    this.gl.bindVertexArray(null);
    this.gl.bindBuffer(this.gl.ARRAY_BUFFER, null);
    this.gl.bindTexture(this.gl.TEXTURE_2D, null);
    this.scene3d?.dispose();
    this.entities3d?.dispose();
    this.atlas.dispose();
    this.hitGrid.dispose();
    this.rects?.dispose();
    this.glyphs?.dispose();
    for (const cache of this.glyphCache) cache.clear();
    this.paletteEntries.length = 0;
    this.sickDrawn?.clear();
    if (this.sickPositions) this.sickPositions.length = 0;
    this.targetValidator = null;
    this.mode = '2d';
    this.drawCalls = this.glyphCount = 0;
  }
}
