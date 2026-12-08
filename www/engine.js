import { hash } from './world-hash.js';
import { wrapX, worldKey, deltaX, makeTerrain, terrainOf, floorAt, waterAt, nearX } from './geography.js';
import { WORLD_WIDTH, WORLD_DEPTH, WORLD_STEP, FOOD_LIFE, EYES, monumentForDepths } from './world-constants.js';
import { operationValue, emptyArchiveState } from './archive.js';
import { newLife } from './life.js';
import { newLegends } from './legends.js';
import { newPopulation, populationScenery } from './population.js';
import { newEcology } from './ecology.js';
import { fishOrigin, activeBreeding } from './breeding.js';
export { EYES, MONUMENT } from './world-constants.js';
export { hash };
export const CONFIG = Object.freeze({ width: WORLD_WIDTH, depth: WORLD_DEPTH, shallow: 60, sightShallow: 20, sightDeep: 10, step: WORLD_STEP, speed: 2, foodLife: FOOD_LIFE, hunger: 86400000, initial: 20, offlineLife: 240 * 60 * 60 * 1000 });
// The fixed monument provides one memory entrance, separate from scenery entities.
export const sceneryCount = data => Object.keys(data.scenes).filter(id => data.ops[id]?.kind === 'scene').length + 1;
export const NEIGHBORS = [-1, 0, 1].flatMap(x => [-1, 0, 1].map(y => [x, y])).filter(([x, y]) => x || y);
export const clone = value => structuredClone(value);
export const key = worldKey;
export const ordinal = (a, b) => a === b ? 0 : a > b ? 1 : -1;
export function validGlyph(ch) { return typeof ch === 'string' && Array.from(ch).length === 1 && !/\s/u.test(ch) && (/^[\x21-\x7e]$/.test(ch) || /\p{Script=Han}/u.test(ch) || /^[\u3001-\u303f\uff01-\uff65]$/u.test(ch)); }
export function bounds(cells) {
  if (!cells.length) return { minX: 0, minY: 0, maxX: 0, maxY: 0, width: 0, height: 0 };
  let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
  for (const { x, y } of cells) {
    minX = Math.min(minX, x); maxX = Math.max(maxX, x);
    minY = Math.min(minY, y); maxY = Math.max(maxY, y);
  }
  return { minX, minY, maxX, maxY, width: maxX - minX + 1, height: maxY - minY + 1 };
}
export function components(cells) {
  const remaining = new Map(cells.map(c => [key(c.x, c.y), c])), groups = [];
  while (remaining.size) { const start = remaining.values().next().value, queue = [start], group = []; remaining.delete(key(start.x, start.y));
    for (let i = 0; i < queue.length; i++) { const c = queue[i]; group.push(c); for (const [dx, dy] of NEIGHBORS) { const p = key(c.x + dx, c.y + dy); if (remaining.has(p)) { queue.push(remaining.get(p)); remaining.delete(p); } } } groups.push(group);
  } return groups;
}
export function validateDrawing(cells, kind, balance = Infinity) {
  const size = kind === 'fish' ? 15 : 20;
  if (!Array.isArray(cells) || cells.length < 2) return '至少需要两个相连的鱼元';
  if (kind === 'fish' && cells.length > 15) return '创建鱼最多使用 15 个鱼元';
  if (cells.length > balance) return '鱼元余额不足';
  if (cells.some(c => !Number.isInteger(c.x) || !Number.isInteger(c.y) || c.x < 0 || c.y < 0 || c.x >= size || c.y >= size || !validGlyph(c.ch) || !/^#[0-9a-f]{6}$/i.test(c.color))) return '每格只能有一个中文或 ASCII 鱼元及有效颜色';
  if (new Set(cells.map(c => key(c.x, c.y))).size !== cells.length) return '鱼元位置不能重复';
  if (components(cells).length !== 1) return '所有鱼元必须八方向连成一个整体';
  return '';
}
export function cellPosition(fish, cell) { return { x: fish.x + fish.facing * cell.x, y: fish.y + cell.y }; }
export function velocities(cells, b = bounds(cells)) { return { x: CONFIG.speed * b.width / Math.max(1, cells.length), y: CONFIG.speed * b.height / Math.max(1, cells.length) }; }
export const sightRadius = depth => depth < CONFIG.shallow ? CONFIG.sightShallow : CONFIG.sightDeep;
export function canSee(fish, cells, food) { return cells.some(c => { if (!EYES.has(c.ch)) return false; const p = cellPosition(fish, c); return Math.max(Math.abs(deltaX(food.x, p.x)), Math.abs(p.y - food.y)) <= sightRadius(p.y); }); }
export function touching(fish, cells, food, scenery = new Map()) { return cells.some(c => { const p = cellPosition(fish, c), dx = Math.abs(deltaX(food.x, p.x)), dy = Math.abs(p.y - food.y); return dx <= 1 && dy <= 1 && (dx || dy) && !(dx && dy && (scenery.has(key(p.x, food.y)) || scenery.has(key(food.x, p.y)))); }); }
export function displayNick(value) { return typeof value === 'string' ? value.trim() : ''; }
export const maskNick = displayNick; // Old test fixtures and saved tools can keep importing this alias.

function compareTransition(a, b) {
  if (a.id === b.id && JSON.stringify(a) === JSON.stringify(b)) return 0;
  if (a.t !== b.t) return a.t < b.t ? 1 : -1;
  if (a.reason === 'expire' && b.reason === 'eat') return 1;
  if (b.reason === 'expire' && a.reason === 'eat') return -1;
  if (a.reason === 'eat' && b.reason === 'eat' && a.rank !== b.rank) return a.rank > b.rank ? 1 : -1;
  const ha = hash(JSON.stringify(a)), hb = hash(JSON.stringify(b)); return ha === hb ? ordinal(JSON.stringify(a), JSON.stringify(b)) : ha > hb ? 1 : -1;
}
export function chooseClaim(a, b) {
  const deadA = a.path?.some(e => ['ecoDeath', 'ecoDissolve'].includes(e.reason)), deadB = b.path?.some(e => ['ecoDeath', 'ecoDissolve'].includes(e.reason));
  if (deadA !== deadB) return deadA ? a : b;
  const burnedA = a.path?.some(e => e.reason === 'legendBurn'), burnedB = b.path?.some(e => e.reason === 'legendBurn');
  if (burnedA !== burnedB) return burnedA ? a : b;
  const aa = a.path || [], bb = b.path || []; let i = 0;
  while (i < Math.min(aa.length, bb.length)) { const c = compareTransition(aa[i], bb[i]); if (c) return c > 0 ? a : b; i++; }
  if (aa.length !== bb.length) return aa.length > bb.length ? a : b;
  if ((a.moveAt || 0) !== (b.moveAt || 0)) return (a.moveAt || 0) > (b.moveAt || 0) ? a : b;
  if ((a.editAt || 0) !== (b.editAt || 0)) return (a.editAt || 0) > (b.editAt || 0) ? a : b;
  return ordinal(JSON.stringify(a), JSON.stringify(b)) >= 0 ? a : b;
}

// Read-only world-shaped fixture for isolated renderer tests. The app uses NativeWorldAdapter.
export class World {
  constructor(now = Date.now(), id = crypto.randomUUID()) {
    this.data = { protocol: 1, roots: { [id]: now }, terrain: makeTerrain(id, now), tick: now,
      seaweedHour: Math.floor(now / 3600000), bubbleMinute: Math.floor(now / 60000),
      bubbles: {}, chars: {}, fishes: {}, breeding: {}, contacts: {}, contactAt: now,
      scenes: {}, ops: {}, participants: {}, notices: [], chats: {}, chatSources: {}, pendingChatGlyphs: 0, travel: {},
      life: newLife(now), legends: newLegends(now), ecology: newEcology(now), population: newPopulation(now), rocks: {}, archives: emptyArchiveState(now) };
    this.dirty = true;
  }
  get id() { return Object.keys(this.data.roots).sort()[0]; }
  get roots() { return Object.keys(this.data.roots); }
  floorAt(x) { return floorAt(this.data, x); }
  waterAt(x, y) { return waterAt(this.data, x, y); }
  get monument() { return monumentForDepths(terrainOf(this.data).depths); }
  serialize() { return clone(this.data); }
  attachArchives(store) { this.archives = store; Object.defineProperty(this.data, 'archivedCatalog', { configurable: true, get: () => store.summary.catalog }); }
  readFish(id) { return this.data.fishes[id]; }
  fishValues() { return Object.values(this.data.fishes); }
  fishOrigin(id) { return fishOrigin(this.data, id); }
  breedingState(id) { return activeBreeding(this.data, id); }
  swimVelocities(id, fishCells = fishId => this.fishCells(fishId)) { const record = this.breedingState(id); if (!record) return velocities(fishCells(id)); const cells = [record.male, record.female].flatMap(parent => fishCells(parent).map(cell => { const p = cellPosition(this.data.fishes[parent], cell); return { ...cell, x: nearX(p.x, this.data.fishes[record.male].x), y: p.y }; })); return velocities(cells); }
  myFishes(actor) { return Object.values(this.data.fishes).filter(fish => this.fishOrigin(fish.id)?.actor === actor).sort((a, b) => a.created - b.created || a.id.localeCompare(b.id)); }
  charValues(...kinds) {
    const cells = Object.values(this.data.chars);
    return kinds[0] === undefined ? cells : cells.filter(cell => kinds.includes(cell.kind));
  }
  fishCells(id) { return this.charValues('fish').filter(c => c.entity === id); }
  sceneCells(id) { return this.charValues('scene').filter(c => c.entity === id); }
  fishGroups() { const map = new Map(); for (const c of this.charValues('fish')) { if (!map.has(c.entity)) map.set(c.entity, []); map.get(c.entity).push(c); } return map; }

  wallet(actor) {
    let value = CONFIG.initial + (this.archives?.summary.ledger[actor] || 0);
    for (const [id, op] of Object.entries(this.data.ops)) {
      const archived = this.archives?.summary.ops[id];
      if (archived) value -= operationValue(archived, actor);
      value += operationValue(op, actor);
    }
    return value;
  }
  surfaceBlocked(x) {
    const { chars, fishes, scenes } = this.data;
    const occupies = cell => {
      const fish = cell.kind === 'fish';
      const owner = fish ? fishes[cell.entity] : cell.kind === 'scene' ? scenes[cell.entity] : undefined;
      return owner && owner.y + cell.y === 0 && wrapX(owner.x + (fish ? owner.facing : 1) * cell.x) === x;
    };
    const candidates = this.surfaceCandidates?.(x);
    if (candidates) return candidates.some(occupies);
    for (const id in chars) if (occupies(chars[id])) return true;
    return false;
  }
  sceneryMap(natural = true) {
    const map = new Map();
    for (const c of this.charValues('scene')) {
      const scene = this.data.scenes[c.entity];
      if (scene) map.set(key(scene.x + c.x, scene.y + c.y), { scene, cell: c });
    }
    return natural ? populationScenery(this.data, map) : map;
  }
  counts() { const chars = Object.values(this.data.chars); return { fish: Object.keys(this.data.fishes).length, scene: sceneryCount(this.data), food: chars.filter(c => c.kind === 'food' && this.data.tick - c.born < CONFIG.foodLife).length, characters: chars.filter(c => c.kind !== 'burn').length }; }
}
