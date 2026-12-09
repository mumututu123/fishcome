import test from 'node:test';
import assert from 'node:assert/strict';
import { GlyphAtlasRGBA } from '../www/render/glyph-atlas-rgba.js';

function fixture(options = {}) {
  const uploads = [], deleted = [], textures = [], paints = [];
  let bound;
  const gl = {
    TEXTURE_2D: 1, RGBA8: 2, RGBA: 3, UNSIGNED_BYTE: 4,
    TEXTURE_MIN_FILTER: 5, TEXTURE_MAG_FILTER: 6, LINEAR: 7,
    TEXTURE_WRAP_S: 8, TEXTURE_WRAP_T: 9, CLAMP_TO_EDGE: 10,
    UNPACK_PREMULTIPLY_ALPHA_WEBGL: 11,
    createTexture() { const texture = {}; textures.push(texture); return texture; },
    bindTexture(_, texture) { bound = texture; },
    texStorage2D() {}, texImage2D() {}, texParameteri() {}, pixelStorei() {},
    getParameter() { return false; },
    texSubImage2D(_, level, x, y, ...args) {
      const canvas = args.at(-1);
      uploads.push({ texture: bound, x, y, size: canvas.width, paint: paints.at(-1) });
    },
    deleteTexture(texture) { deleted.push(texture); },
  };
  const context = { clearRect() {}, fillText(ch) { paints.push({ ch, color: this.fillStyle, blur: this.shadowBlur }); } };
  const canvas = { width: 0, height: 0, getContext() { return context; } };
  return { atlas: new GlyphAtlasRGBA(gl, { pageSize: 128, maxPages: 2, createCanvas: () => canvas, ...options }),
    uploads, deleted, textures, canvas, gl };
}

function overlap(a, b) {
  return a.page === b.page && a.u0 < b.u1 && b.u0 < a.u1 && a.v0 < b.v1 && b.v0 < a.v1;
}

test('atlas constructor enforces an integer page count from one through eight', () => {
  const { gl, textures } = fixture();
  for (const maxPages of [9, 0, -1, 1.5, NaN, Infinity, '8']) {
    assert.throws(() => new GlyphAtlasRGBA(gl, { maxPages }), RangeError);
  }
  for (const maxPages of [1, 8]) assert.doesNotThrow(() => new GlyphAtlasRGBA(gl, { maxPages }));
  assert.equal(textures.length, 0);
});

test('grapheme clusters and distinct colors/glow are rasterized whole into padded, disjoint UV slots', () => {
  const { atlas, uploads } = fixture();
  atlas.beginFrame();
  const chars = ['鱼', '𠮷', 'e\u0301', '👨‍👩‍👧‍👦', '👩‍🚀'];
  const entries = chars.map(ch => atlas.acquire(ch, '#12345680', 20, true));
  for (const [i, entry] of entries.entries()) {
    assert(entry.u0 >= 0 && entry.v0 >= 0 && entry.u1 <= 1 && entry.v1 <= 1);
    assert(entry.u1 > entry.u0 && entry.v1 > entry.v0);
    assert(entry.slotSize > entry.contentSize && entry.padRatio > 0);
    for (const previous of entries.slice(0, i)) assert(!overlap(entry, previous));
    assert.deepEqual(uploads[i].paint, { ch: chars[i], color: '#12345680', blur: uploads[i].paint.blur });
    assert(uploads[i].paint.blur > 0);
  }
  assert.deepEqual(atlas.acquire(chars[0], '#12345680', 21, true), entries[0]);
  assert.equal(uploads.length, 5);
  const plain = atlas.acquire(chars[0], '#12345680', 20, false);
  assert(!overlap(plain, entries[0]));
  assert.equal(uploads.at(-1).paint.blur, 0);
  atlas.acquire(chars[0], '#abcdef', 20, false);
  assert.equal(uploads.at(-1).paint.color, '#abcdef');
  atlas.dispose();
});

test('pages expand before reclamation and retain all active entries', () => {
  const { atlas, uploads } = fixture({ pageSize: 64 });
  atlas.beginFrame();
  const entries = [];
  let n = 0;
  while (atlas.stats().pages < 2 && n < 100) entries.push(atlas.acquire(String(n++), '#fff', 24, false));
  assert.equal(atlas.stats().pages, 2);
  assert.equal(atlas.stats().entries, n);
  assert.equal(atlas.stats().evictions, 0);
  for (let i = 0; i < n; i++) assert.deepEqual(atlas.acquire(String(i), '#fff', 24, false), entries[i]);
  assert.equal(uploads.length, n);
  atlas.dispose();
});

test('older slots are reclaimed without overwriting a slot acquired this epoch', () => {
  const { atlas, uploads } = fixture({ pageSize: 64, maxPages: 1 });
  atlas.beginFrame();
  const pinned = atlas.acquire('pinned', '#fff', 24, false);
  const capacity = Math.floor(64 / pinned.slotSize) ** 2;
  assert(capacity >= 2);
  for (let i = 1; i < capacity; i++) atlas.acquire(String(i), '#fff', 24, false);
  atlas.beginFrame();
  assert.deepEqual(atlas.acquire('pinned', '#fff', 24, false), pinned);
  const fresh = atlas.acquire('fresh', '#fff', 24, false, () => assert.fail('old slot available'));
  assert(!overlap(fresh, pinned));
  assert.equal(atlas.stats().evictions, 1);
  assert.equal(uploads.length, capacity + 1);
  atlas.dispose();
});

test('single-frame exhaustion submits all pending slots before recycling a page', () => {
  const { atlas, uploads } = fixture({ pageSize: 64, maxPages: 2 });
  atlas.beginFrame();
  const first = atlas.acquire('first', '#fff', 24, false);
  const capacity = Math.floor(64 / first.slotSize) ** 2 * 2;
  let flushed = 0;
  for (let i = 1; i <= capacity; i++) atlas.acquire(String(i), '#fff', 24, false, () => {
    assert.equal(uploads.length, capacity);
    assert.equal(atlas.stats().entries, capacity);
    flushed++;
  });
  assert.equal(flushed, 1);
  assert.equal(atlas.stats().flushes, 1);
  assert.equal(uploads.length, capacity + 1);
  atlas.dispose();
});

test('dispose deletes every allocated texture and releases the raster surface, idempotently', () => {
  const { atlas, textures, deleted, canvas } = fixture({ pageSize: 64 });
  atlas.beginFrame();
  const entry = atlas.acquire('a', '#fff', 24, false);
  for (let i = 0; i < Math.floor(64 / entry.slotSize) ** 2; i++) atlas.acquire(String(i), '#fff', 24, false);
  atlas.dispose();
  atlas.dispose();
  assert.deepEqual(deleted, textures);
  assert.equal(canvas.width, 0);
  assert.equal(canvas.height, 0);
  assert.deepEqual(atlas.stats(), { pages: 0, entries: 0, evictions: 0, flushes: 0 });
});

test('a stale larger slot can satisfy a smaller glyph without flushing a pinned page', () => {
  const { atlas } = fixture({ pageSize: 128, maxPages: 1 });
  atlas.beginFrame();
  const pinned = atlas.acquire('large-pinned', '#fff', 48, false);
  const capacity = Math.floor(128 / pinned.slotSize) ** 2;
  assert(capacity > 1);
  for (let i = 1; i < capacity; i++) atlas.acquire('old' + i, '#fff', 48, false);
  atlas.beginFrame();
  atlas.acquire('large-pinned', '#fff', 48, false);
  const small = atlas.acquire('small', '#fff', 24, false, () => assert.fail('a stale suitable slot exists'));
  assert(!overlap(small, pinned));
  assert.equal(small.contentSize, 24);
  assert.equal(atlas.stats().flushes, 0);
  atlas.dispose();
});

test('submitting a full eight-page batch releases every page for individual slot reclamation', () => {
  const { atlas, uploads } = fixture({ pageSize: 64, maxPages: 8 });
  atlas.beginFrame();
  const first = atlas.acquire('first', '#fff', 24);
  const capacity = Math.floor(64 / first.slotSize) ** 2 * 8;
  for (let i = 1; i < capacity; i++) atlas.acquire('old' + i, '#fff', 24);
  const epoch = atlas.epoch;
  let flushed = 0;
  const onFlush = () => {
    assert.equal(uploads.length, capacity);
    flushed++;
  };
  const fresh = Array.from({ length: capacity }, (_, i) => atlas.acquire('new' + i, '#fff', 24, false, onFlush));
  assert.equal(flushed, 1);
  assert.equal(atlas.epoch, epoch + 1);
  assert.deepEqual([...new Set(fresh.slice(0, 8).map(entry => entry.page))].sort(), [0, 1, 2, 3, 4, 5, 6, 7]);
  assert.equal(atlas.stats().entries, capacity);
  assert.equal(atlas.stats().evictions, capacity);
  for (let i = 0; i < fresh.length; i++) {
    assert.equal(atlas.acquire('new' + i, '#fff', 24), fresh[i]);
    for (const previous of fresh.slice(0, i)) assert(!overlap(fresh[i], previous));
  }
  assert.equal(uploads.length, capacity * 2);
});

test('exhaustion without a flush callback preserves all pinned entries', () => {
  const { atlas, uploads } = fixture({ pageSize: 32, maxPages: 1 });
  atlas.beginFrame();
  const pinned = atlas.acquire('pinned', '#fff', 24);
  for (const callback of [undefined, null, true]) {
    assert.throws(() => atlas.acquire('new', '#fff', 24, false, callback), {
      message: 'GlyphAtlasRGBA overflow requires an onFlush callback'
    });
    assert.equal(atlas.acquire('pinned', '#fff', 24), pinned);
    assert.equal(uploads.length, 1);
  }
  assert.deepEqual(atlas.stats(), { pages: 1, entries: 1, evictions: 0, flushes: 0 });
});

test('repartitioned pages sample the centers of the edge texels rather than neighboring slots', () => {
  const { atlas, uploads } = fixture({ pageSize: 128, maxPages: 1 });
  atlas.beginFrame();
  atlas.acquire('small', '#fff', 24);
  atlas.beginFrame();
  const first = atlas.acquire('large', '#fff', 48, false, () => assert.fail('an unused page is available'));
  const second = atlas.acquire('neighbor', '#fff', 48);
  for (const [entry, upload] of [[first, uploads[1]], [second, uploads[2]]]) {
    assert.equal(entry.u0, (upload.x + .5) / 128);
    assert.equal(entry.v0, (upload.y + .5) / 128);
    assert.equal(entry.u1, (upload.x + upload.size - .5) / 128);
    assert.equal(entry.v1, (upload.y + upload.size - .5) / 128);
    assert.equal(entry.padRatio, ((entry.slotSize - entry.contentSize) / 2 - .5) / entry.contentSize);
  }
  assert.equal(second.u0 - first.u1, 1 / 128);
});

test('invalid pixel sizes fail before allocating textures or uploading glyphs', () => {
  const { atlas, textures, uploads } = fixture();
  for (const pixelSize of [0, -1, NaN, Infinity, -Infinity, undefined, '24']) {
    assert.throws(() => atlas.acquire('a', '#fff', pixelSize), {
      name: 'RangeError', message: 'Invalid glyph pixelSize'
    });
  }
  assert.equal(uploads.length, 0);
  assert.equal(textures.length, 0);
});

test('a failed WebGL texture creation is reported without registering a page', () => {
  const { atlas, gl, uploads, deleted } = fixture();
  gl.createTexture = () => null;
  assert.throws(() => atlas.acquire('a', '#fff', 24), { message: 'Failed to create WebGL texture' });
  assert.equal(atlas.stats().pages, 0);
  assert.equal(uploads.length, 0);
  assert.equal(deleted.length, 0);
});

test('texture setup failures release the partially initialized texture', () => {
  for (const stage of ['texStorage2D', 'texParameteri']) {
    const { atlas, gl, textures, deleted } = fixture();
    const error = new Error(stage + ' failed');
    gl[stage] = () => { throw error; };
    assert.throws(() => atlas.acquire('a', '#fff', 24), error);
    assert.deepEqual(deleted, textures);
    assert.equal(atlas.stats().pages, 0);
    atlas.dispose();
    assert.equal(deleted.length, 1);
  }
});

test('a missing 2D glyph rasterization context fails explicitly', () => {
  const { atlas, canvas, uploads } = fixture();
  canvas.getContext = () => null;
  assert.throws(() => atlas.acquire('a', '#fff', 24), { message: 'Failed to create 2D glyph rasterization context' });
  assert.equal(uploads.length, 0);
  assert.equal(atlas.stats().entries, 0);
  atlas.dispose();
});

test('atlas page dimensions respect the physical MAX_TEXTURE_SIZE limit', () => {
  const { gl, textures } = fixture();
  gl.MAX_TEXTURE_SIZE = 3379;
  gl.getParameter = parameter => parameter === gl.MAX_TEXTURE_SIZE ? 64 : false;
  assert.throws(() => new GlyphAtlasRGBA(gl, { pageSize: 128 }), {
    name: 'RangeError', message: 'Atlas pageSize exceeds WebGL MAX_TEXTURE_SIZE',
  });
  assert.equal(textures.length, 0);
  assert.doesNotThrow(() => new GlyphAtlasRGBA(gl, { pageSize: 64 }));
});

function injectGLError(gl, stage) {
  gl.NO_ERROR = 0;
  gl.OUT_OF_MEMORY = 1285;
  let pending = gl.NO_ERROR;
  let checks = 0;
  const original = gl[stage];
  gl.getError = () => {
    checks++;
    const error = pending;
    pending = gl.NO_ERROR;
    return error;
  };
  gl[stage] = (...args) => {
    original.apply(gl, args);
    pending = gl.OUT_OF_MEMORY;
  };
  return { restore: () => { gl[stage] = original; }, checks: () => checks };
}

test('a WebGL allocation error deletes the broken texture without registering its page', () => {
  const { atlas, gl, textures, deleted, uploads } = fixture();
  const failure = injectGLError(gl, 'texStorage2D');
  assert.throws(() => atlas.acquire('new', '#fff', 24), /texStorage2D failed with WebGL error 1285/);
  assert.deepEqual(deleted, textures);
  assert.equal(atlas.stats().pages, 0);
  assert.equal(atlas.stats().entries, 0);
  assert.equal(uploads.length, 0);
  failure.restore();
  atlas.acquire('new', '#fff', 24);
  assert.equal(atlas.stats().pages, 1);
  assert.equal(atlas.stats().entries, 1);
  atlas.dispose();
});

test('a WebGL upload error does not register the glyph slot or its key, and retry can reuse the slot', () => {
  const { atlas, gl, uploads } = fixture();
  const failure = injectGLError(gl, 'texSubImage2D');
  assert.throws(() => atlas.acquire('new', '#fff', 24), /texSubImage2D failed with WebGL error 1285/);
  assert.equal(atlas.stats().entries, 0);
  assert.equal(atlas.pages[0].slots.length, 0);
  failure.restore();
  const entry = atlas.acquire('new', '#fff', 24);
  assert.equal(atlas.pages[0].slots[0], entry);
  assert.equal(uploads.length, 2);
  assert.equal(uploads[0].x, uploads[1].x);
  assert.equal(uploads[0].y, uploads[1].y);
  const checks = failure.checks();
  atlas.beginFrame();
  assert.equal(atlas.acquire('new', '#fff', 24), entry);
  assert.equal(failure.checks(), checks, 'cache hits must not query WebGL error state');
  atlas.dispose();
});

test('a failed upload to a reclaimed slot cannot leave stale glyph metadata or consume another slot', () => {
  const { atlas, gl } = fixture({ pageSize: 32, maxPages: 1 });
  atlas.beginFrame();
  const old = atlas.acquire('old', '#fff', 24);
  atlas.beginFrame();
  const failure = injectGLError(gl, 'texSubImage2D');
  assert.throws(() => atlas.acquire('new', '#fff', 24), /texSubImage2D failed with WebGL error 1285/);
  assert.equal(atlas.stats().entries, 0);
  assert.equal(atlas.pages[0].slots[0], undefined);
  failure.restore();
  const fresh = atlas.acquire('new', '#fff', 24, false, () => assert.fail('unused slot should be available'));
  assert(overlap(old, fresh));
  assert.equal(atlas.acquire('new', '#fff', 24), fresh);
  assert.equal(atlas.stats().entries, 1);
  assert.equal(atlas.stats().evictions, 1);
  atlas.dispose();
});
