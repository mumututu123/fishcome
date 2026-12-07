import { CHAT_FLOOR } from './chat.js';
import { WORLD_WIDTH, wrapX } from './geography.js';
import { SimulationRows } from './simulation-rows.js';

const side = 32;
const columns = Math.ceil(WORLD_WIDTH / side);
const sector = (x, y) => Math.floor(wrapX(x) / side) + columns * Math.floor(y / side);
const drawable = kind => kind === 'fish' || kind === 'scene' || kind === 'food' || kind === 'seaweed';

// Intersect the anchor positions that keep each glyph in its current sector.
// This also covers bodies spanning several sectors and turns about their anchor.
function sectorRange(group) {
  if (!Number.isInteger(group.x) || group.x < 0 || group.x >= WORLD_WIDTH ||
      !Number.isInteger(group.y) || Math.abs(group.y) > WORLD_WIDTH || Math.abs(group.facing) !== 1) return;
  let left = -Infinity, right = Infinity, flippedLeft = -Infinity, flippedRight = Infinity;
  let top = -Infinity, bottom = Infinity;
  for (const entry of group) {
    if (!Number.isInteger(entry.x) || !Number.isInteger(entry.y) ||
        Math.abs(entry.x) > WORLD_WIDTH || Math.abs(entry.y) > WORLD_WIDTH) return;
    const x = group.x + group.facing * entry.x, y = group.y + entry.y;
    const wrapped = wrapX(x), column = wrapped - wrapped % side, row = Math.floor(y / side) * side;
    const start = x - wrapped + column, end = start + Math.min(side, WORLD_WIDTH - column);
    left = Math.max(left, start - entry.x); right = Math.min(right, end - entry.x);
    flippedLeft = Math.max(flippedLeft, start + entry.x); flippedRight = Math.min(flippedRight, end + entry.x);
    top = Math.max(top, row - entry.y); bottom = Math.min(bottom, row + side - entry.y);
  }
  return { left, right, flippedLeft, flippedRight, top, bottom };
}

function staysInSector(group, x, y, facing) {
  if (!Number.isInteger(x) || !Number.isInteger(y) || Math.abs(facing) !== 1) return false;
  const range = group.range ??= sectorRange(group);
  if (!range || y < range.top || y >= range.bottom) return false;
  return facing === 1 ? x >= range.left && x < range.right : x >= range.flippedLeft && x < range.flippedRight;
}

function bodyBounds(group) {
  let left = Infinity, right = -Infinity, top = Infinity, bottom = -Infinity;
  for (const { x, y } of group) {
    if (!Number.isInteger(x) || !Number.isInteger(y) || Math.abs(x) > WORLD_WIDTH || Math.abs(y) > WORLD_WIDTH) return false;
    left = Math.min(left, x); right = Math.max(right, x);
    top = Math.min(top, y); bottom = Math.max(bottom, y);
  }
  return { left, right, top, bottom };
}

const outside = 0, partial = 1, inside = 2;
// Only integer bodies fully contained by the selected sectors skip the glyph
// test. A body straddling the window can have empty cells inside its bounds.
function fishSectorCoverage(bounds, x, y, facing, x1, x2, y1, y2, wraps, all) {
  if (!bounds || !Number.isInteger(x) || x < 0 || x >= WORLD_WIDTH ||
      !Number.isInteger(y) || Math.abs(y) > WORLD_WIDTH || (facing !== 1 && facing !== -1)) return partial;
  const top = y + bounds.top, bottom = y + bounds.bottom;
  if (top >= y2 || bottom < y1) return outside;
  const containedRows = top >= y1 && bottom < y2;
  if (all) return containedRows ? inside : partial;
  const left = x + (facing === 1 ? bounds.left : -bounds.right);
  const right = x + (facing === 1 ? bounds.right : -bounds.left);
  if (wraps) {
    if (containedRows && (left >= x1 && right < WORLD_WIDTH || left >= 0 && right < x2)) return inside;
    return left < x2 || right >= x1 ? partial : outside;
  }
  if (left < x2 && right >= x1) return containedRows && left >= x1 && right < x2 ? inside : partial;
  if (left >= 0 && right < WORLD_WIDTH) return outside;
  return (left + WORLD_WIDTH < x2 && right + WORLD_WIDTH >= x1) ||
    (left - WORLD_WIDTH < x2 && right - WORLD_WIDTH >= x1) ? partial : outside;
}

function outsidePackedColumns(frame, row, bounds, left, right, wraps) {
  if (frame.records?.[row]) return false;
  const offset = frame.offsetAt(row);
  if (!offset) return false;
  const { motion } = frame, x = motion[offset - 1], facing = motion[offset + 1];
  if (!Number.isInteger(x) || Math.abs(facing) !== 1) return false;
  const first = x + (facing === 1 ? bounds.left : -bounds.right);
  const last = x + (facing === 1 ? bounds.right : -bounds.left);
  // Crossing the seam and legacy poses still use the complete coverage test.
  if (first < 0 || last >= WORLD_WIDTH) return false;
  return wraps ? last < left && first >= right : last < left || first >= right;
}

function mayJoinFishRuns(entries) {
  let previous;
  for (const entry of entries) {
    if (entry.kind !== 'fish') continue;
    if (previous && previous.entity === entry.entity && previous.order + 1 !== entry.order) return true;
    previous = entry;
  }
  return false;
}

// Fish groups read their committed poses when queried. Other cells retain
// sector membership and share the same order used by painting and hit testing.
export class ViewportCells {
  constructor(data, progressive = false) {
    this.data = data;
    this.cells = new Map();
    this.owners = { fish: new Map(), scene: new Map() };
    this.sectors = new Map();
    this.order = 0;
    this.remaining = this.initialCells();
    this.appended = new Set();
    if (!progressive) this.advance(Infinity);
  }
  *initialCells() {
    for (const id in this.data.chars) yield id;
  }
  advance(budget = 5) {
    if (!this.remaining) return;
    const start = performance.now();
    this.queryKey = undefined;
    for (let n = 0; ; n++) {
      const next = this.remaining.next();
      if (next.done) {
        this.remaining = null;
        for (const id of this.appended) {
          if (!this.cells.has(id) && this.data.chars[id]) this.put(id, this.data.chars[id]);
        }
        this.appended.clear();
        return;
      }
      const cell = this.data.chars[next.value];
      if (cell) this.put(next.value, cell);
      if (n % 128 === 127 && performance.now() - start >= budget) return;
    }
  }

  place(entry) {
    if (entry.kind === 'fish') {
      entry.owner.bounds = undefined;
      this.queryKey = undefined;
      return;
    }
    const { cell } = entry;
    let x = cell.x, y = cell.y;
    if (entry.owner) {
      const owner = this.data.scenes[cell.entity];
      if (!owner) return this.move(entry, undefined);
      x = owner.x + x;
      y += owner.y;
    }
    this.move(entry, sector(x, y));
  }

  move(entry, next) {
    if (entry.sector === next) return;
    if (this.queriedSectors?.has(entry.sector) || this.queriedSectors?.has(next)) this.queryKey = undefined;
    if (entry.sector !== undefined) {
      const previous = this.sectors.get(entry.sector);
      previous.delete(entry);
      if (!previous.size) this.sectors.delete(entry.sector);
    }
    entry.sector = next;
    if (next !== undefined) {
      if (!this.sectors.has(next)) this.sectors.set(next, new Set());
      this.sectors.get(next).add(entry);
    }
  }

  remove(id) {
    const entry = this.cells.get(id);
    if (!entry) return;
    this.move(entry, undefined);
    if (entry.owner) {
      entry.owner.delete(entry);
      entry.owner.range = null;
      if (entry.kind === 'fish') {
        entry.owner.bounds = undefined;
        this.queryKey = undefined;
      }
      if (!entry.owner.size) {
        this.owners[entry.kind].delete(entry.entity);
        if (entry.kind === 'fish') this.fishGroups = null;
      }
    }
    this.cells.delete(id);
    return entry.order;
  }

  put(id, cell) {
    const oldOrder = this.remove(id);
    if (!drawable(cell.kind)) return;
    const entry = { cell, kind: cell.kind, entity: cell.entity, x: cell.x, y: cell.y, order: oldOrder ?? this.order++ };
    const owners = this.owners[cell.kind];
    if (owners) {
      if (!owners.has(cell.entity)) {
        const group = new Set();
        if (cell.kind === 'fish') {
          group.id = cell.entity;
          this.fishGroups = null;
        } else {
          const pose = this.data.scenes[cell.entity];
          if (pose) { group.x = pose.x; group.y = pose.y; group.facing = pose.facing; }
        }
        owners.set(cell.entity, group);
      }
      entry.owner = owners.get(cell.entity);
      entry.owner.add(entry);
      entry.owner.range = null;
    }
    this.cells.set(id, entry);
    this.place(entry);
    return entry;
  }

  moveOwner(group, pose) {
    this.moveOwnerTo(group, pose?.x, pose?.y, pose?.facing);
  }

  moveOwnerTo(group, x, y, facing) {
    if (!group || group.x === x && group.y === y && group.facing === facing) return;
    const inside = Math.abs(group.facing) === 1 && staysInSector(group, x, y, facing);
    group.x = x; group.y = y; group.facing = facing;
    if (!inside) {
      group.range = null;
      for (const entry of group) this.move(entry, x === undefined ? undefined : sector(x + entry.x, y + entry.y));
    }
  }

  refresh(id, cell) {
    const entry = this.cells.get(id);
    if (!drawable(cell?.kind)) { this.remove(id); return; }
    if (!entry || entry.kind !== cell.kind || entry.entity !== cell.entity) return this.put(id, cell);
    entry.cell = cell;
    if (entry.x !== cell.x || entry.y !== cell.y) {
      entry.x = cell.x;
      entry.y = cell.y;
      if (entry.owner) entry.owner.range = null;
      this.place(entry);
    }
    return entry;
  }

  reconcileMerge({ chars, fishes, scenes }) {
    if (chars.size) this.queryKey = undefined;
    for (const id of chars) this.refresh(id, this.data.chars[id]);
    if (fishes.size) this.fishQueryDirty = true;
    for (const id of scenes) this.moveOwner(this.owners.scene.get(id), this.data.scenes[id]);
  }

  reconcile() {
    const { chars } = this.data;
    this.queryKey = undefined;
    this.remaining = null;
    this.appended.clear();
    let order = 0;
    for (const id in chars) {
      const entry = this.refresh(id, chars[id]);
      if (entry) entry.order = order++;
    }
    if (order !== this.cells.size) for (const id of this.cells.keys()) if (!Object.hasOwn(chars, id)) this.remove(id);
    this.order = order;
    for (const [id, group] of this.owners.scene) this.moveOwner(group, this.data.scenes[id]);
  }

  update(tables) {
    const { chars, fishes, scenes } = tables;
    if (!chars && !fishes && !scenes) return;
    if (fishes) this.fishQueryDirty = true;
    for (const id of chars?.remove || []) this.remove(id);
    for (const [id, cell] of chars?.set || []) {
      if (this.remaining && !this.cells.has(id)) this.appended.add(id);
      else {
        const entry = this.refresh(id, cell);
        if (entry?.kind === 'fish' || entry && this.queriedSectors?.has(entry.sector)) this.queryKey = undefined;
      }
    }
    if (scenes) {
      for (const id of scenes.remove || []) this.moveOwner(this.owners.scene.get(id));
      for (const [id, pose] of scenes.set || []) this.moveOwner(this.owners.scene.get(id), pose);
    }
  }

  fishCells(id) { return Array.from(this.owners.fish.get(id) || [], entry => entry.cell); }
  *sceneCells() {
    for (const group of this.owners.scene.values()) for (const entry of group) yield entry.cell;
  }

  query(left, right, top, bottom, clipFish = false) {
    const first = Math.floor(wrapX(left) / side), last = Math.floor(wrapX(right) / side);
    const upper = Math.floor(top / side), lower = Math.floor(bottom / side);
    const all = right - left >= WORLD_WIDTH;
    const wraps = Math.floor(left / WORLD_WIDTH) !== Math.floor(right / WORLD_WIDTH);
    const clipLeft = Math.floor(left), clipRight = Math.floor(right) + 1;
    const clipTop = Math.floor(top), clipBottom = Math.floor(bottom) + 1;
    const key = (clipFish ? [clipLeft, clipRight, clipTop, clipBottom] : [first, last, upper, lower, all, wraps]).join(',');
    if (key === this.queryKey && !this.fishQueryDirty) return this.result;
    const previous = key === this.queryKey && this.result;
    // Fish belong to owner groups. Other entries occupy one sector each.
    const entries = this.queryEntries ??= [];
    let count = 0;
    const sectors = this.queriedSectors ??= new Set();
    sectors.clear();
    const visit = (a, b) => {
      for (let row = upper; row <= lower; row++) for (let col = a; col <= b; col++) {
        const id = row * columns + col;
        sectors.add(id);
        for (const entry of this.sectors.get(id) || []) {
          entries[count++] = entry;
          if (clipFish && entry.entity === CHAT_FLOOR && entry.cell.chat) clipFish = false;
        }
      }
    };
    // A nearly full turn can reach the same sector from both sides.
    if (all || (wraps && first <= last)) visit(0, columns - 1);
    else if (wraps) { visit(first, columns - 1); visit(0, last); }
    else visit(first, last);
    const columnLeft = first * side, columnRight = Math.min(WORLD_WIDTH, (last + 1) * side);
    const cullColumns = !all && (!wraps || first > last);
    const x1 = clipFish ? wrapX(clipLeft) : columnLeft;
    const x2 = clipFish ? wrapX(clipRight) || WORLD_WIDTH : columnRight;
    const y1 = clipFish ? clipTop : upper * side, y2 = clipFish ? clipBottom : (lower + 1) * side;
    const fishAll = clipFish ? clipRight - clipLeft >= WORLD_WIDTH : all;
    const fishWrap = clipFish ? Math.floor(clipLeft / WORLD_WIDTH) !== Math.floor((clipRight - 1) / WORLD_WIDTH) : wraps;
    const { fishes } = this.data, rows = SimulationRows.current(fishes);
    const coordinates = { x: 0, y: 0, facing: 1 };
    if (!this.fishGroups || this.fishRows !== rows) {
      this.fishGroups = [...this.owners.fish.values()];
      for (const group of this.fishGroups) group.slot = rows?.at(group.id);
      this.fishRows = rows;
    }
    for (const group of this.fishGroups) {
      let slot = group.slot;
      if (rows && (!slot || slot.removed)) slot = group.slot = rows.at(group.id);
      const frame = slot?.frame;
      if (cullColumns && frame && group.bounds && outsidePackedColumns(frame, slot.index, group.bounds, columnLeft, columnRight, wraps)) continue;
      const pose = frame ? frame.readPose(slot.index, coordinates) : slot ? slot.value : SimulationRows.readPose(fishes, group.id, coordinates);
      if (pose?.x === undefined) continue;
      const { x, y, facing } = pose;
      const bounds = group.bounds ??= bodyBounds(group);
      const coverage = fishSectorCoverage(bounds, x, y, facing, x1, x2, y1, y2, fishWrap, fishAll);
      if (coverage === outside) continue;
      if (coverage === partial) {
        let visible = false;
        for (const part of group) if (sectors.has(sector(x + facing * part.x, y + part.y))) { visible = true; break; }
        if (!visible) continue;
      }
      // Fish shapes, eye placement and echo effects use the entire visible body.
      for (const part of group) entries[count++] = part;
    }
    this.fishQueryDirty = false;
    this.queryKey = key;
    entries.length = count;
    const sameLength = previous?.length === count, matches = (entry, i) => entry.cell === previous[i];
    const sameOrder = sameLength && entries.every(matches);
    if (!sameOrder) entries.sort((a, b) => a.order - b.order);
    // A clipped body can stand between two parts of another fish in paint order.
    if (clipFish && mayJoinFishRuns(entries)) {
      const unclipped = this.query(left, right, top, bottom);
      this.queryKey = key;
      return unclipped;
    }
    if (!sameOrder && (!sameLength || !entries.every(matches))) this.result = entries.map(entry => entry.cell);
    return this.result;
  }
}
