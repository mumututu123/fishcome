import { WORLD_WIDTH, MAX_FLOOR, terrainOf, wrapX, worldKey } from './geography.js';
import { markObstacles } from './motion-hull.js';
import { EYES } from './engine.js';

const occupancyRows = MAX_FLOOR + 1;
// deltaX subtracts the query position and then adds half a turn before wrapping.
const maxExactDelta = Number.MAX_SAFE_INTEGER - 2 * WORLD_WIDTH - WORLD_WIDTH / 2;
const eyesOf = cells => cells.filter(cell => EYES.has(cell.ch));

export function foreignOwner(owners, id, pair) {
  if (owners) for (const owner of owners) {
    if (pair?.status === 'active' ? owner !== pair.male && owner !== pair.female : owner !== id) return true;
  }
  return false;
}

// The moving population probes an integer sea. Most occupied cells have one
// owner, so the cells of one fish can share a read-only singleton.
export class MovementGrid {
  cells = new Int32Array(WORLD_WIDTH * occupancyRows);
  slots = new Map();
  owners = [undefined];
  singles = [];
  overlaps = new Map();
  fractional = new Map();
  overlapped = false;
  integerCells = true;
  constructor(layout) { this.layout = layout; }
  swimmers(world, speed) {
    const roster = world.stableFishRoster?.();
    if (!roster) return this.layout.ordered;
    const changed = this.layout.reshaped;
    if (changed && this.roster === roster && this.swimmerGroups === changed.before) {
      for (const id of changed.ids) {
        const entry = this.swimmerBodies.get(changed.before.get(id)), cells = this.layout.groups.get(id);
        this.swimmerBodies.delete(entry[1]);
        const hull = this.layout.hull(cells);
        entry[1] = cells;
        Object.assign(entry[3], { hull, eyes: eyesOf(cells), speedX: hull && speed * hull.bounds.width / cells.length,
          speedY: hull && speed * hull.bounds.height / cells.length });
        this.swimmerBodies.set(cells, entry);
      }
      this.swimmerGroups = this.layout.groups;
    }
    if (this.roster !== roster || this.swimmerGroups !== this.layout.groups) {
      this.roster = roster;
      this.swimmerGroups = this.layout.groups;
      const entries = this.swimmerBodies ??= new WeakMap();
      this.swimmersById = this.layout.ordered.map(([id, cells], rank) => {
        const fish = world.readFish(id), cached = entries.get(cells);
        if (cached && cached[0] === id && cached[3].fish === fish) {
          cached[3].rank = rank;
          return cached;
        }
        const hull = this.layout.hull(cells);
        const entry = [id, cells, null, { fish, rank, ordinal: world.swimOrdinal?.(id), hull, eyes: eyesOf(cells), slot: this.slots.get(id),
          speedX: hull && speed * hull.bounds.width / cells.length, speedY: hull && speed * hull.bounds.height / cells.length,
          intended: undefined, avoidanceSeed: undefined }];
        entries.set(cells, entry);
        return entry;
      });
    }
    return this.swimmersById;
  }
  index(x, y) {
    if (!Number.isInteger(x) || !Number.isInteger(y) || y < 0 || y >= occupancyRows) return worldKey(x, y);
    return y * WORLD_WIDTH + (x >= 0 && x < WORLD_WIDTH ? x : wrapX(x));
  }
  get(x, y) {
    const k = this.index(x, y);
    if (typeof k !== 'number') return this.fractional.get(k);
    const slot = this.cells[k];
    if (slot <= 0) return slot && this.overlaps.get(k) || undefined;
    return this.singles[slot] ??= new Set([this.owners[slot]]);
  }
  has(x, y) {
    const cell = this.index(x, y);
    return typeof cell === 'number' ? this.cells[cell] !== 0 : this.fractional.has(cell);
  }
  foodContacts(food, scenery, canEat) {
    const { x, y } = food;
    if (!this.integerCells || this.overlapped || this.unsafeHorizontal || !Number.isInteger(x) ||
        !Number.isInteger(y) || x < 0 || x >= WORLD_WIDTH || y <= 0 || y >= occupancyRows - 1) return;
    if (scenery.has(worldKey(x, y))) return [];
    const center = this.cells[y * WORLD_WIDTH + x], slots = [], eligible = [];
    // Preserve the first occurrence even if that cell's diagonal is blocked.
    // A second cell of the same body can still have a clear edge to the food.
    for (let dx = -1; dx <= 1; dx++) {
      const column = dx < 0 && !x ? WORLD_WIDTH - 1 : dx > 0 && x === WORLD_WIDTH - 1 ? 0 : x + dx;
      for (let dy = -1; dy <= 1; dy++) {
        if (!dx && !dy) continue;
        const owner = this.cells[(y + dy) * WORLD_WIDTH + column];
        if (!owner || owner === center) continue;
        let index = slots.indexOf(owner);
        if (index < 0) { index = slots.length; slots.push(owner); }
        if (!dx || !dy || !scenery.has(worldKey(column, y)) && !scenery.has(worldKey(x, y + dy))) eligible[index] = true;
      }
    }
    const found = [];
    for (let i = 0; i < slots.length; i++) {
      const id = this.owners[slots[i]];
      if (eligible[i] && canEat(id)) found.push(id);
    }
    return found;
  }
  clear(x, y) {
    const k = this.index(x, y);
    if (typeof k !== 'number') { this.fractional.delete(k); return; }
    if (this.cells[k] < 0) this.overlaps.delete(k);
    this.cells[k] = 0;
  }
  slot(id) {
    let slot = this.slots.get(id);
    if (slot === undefined) {
      slot = this.owners.length;
      this.slots.set(id, slot);
      this.owners.push(id);
    }
    return slot;
  }
  setCell(x, y, id, slot, remove) {
    if (x < -maxExactDelta || x > maxExactDelta) this.unsafeHorizontal = true;
    const k = this.index(x, y);
    if (typeof k !== 'number') {
      if (!Number.isInteger(x) || !Number.isInteger(y)) this.integerCells = false;
      let group = this.fractional.get(k);
      if (remove) {
        if (group?.delete(id) && !group.size) this.fractional.delete(k);
      } else {
        if (!group) this.fractional.set(k, group = new Set());
        group.add(id);
        if (group.size > 1) this.overlapped = true;
      }
      return;
    }
    const current = this.cells[k];
    if (!remove && !current) { this.cells[k] = slot; return; }
    if (current === slot) { if (remove) this.cells[k] = 0; return; }
    if (current < 0) {
      const group = this.overlaps.get(k);
      if (!remove) group.add(id);
      else if (group.delete(id) && group.size === 1) {
        this.cells[k] = this.slots.get(group.values().next().value);
        this.overlaps.delete(k);
      }
    } else if (!remove) {
      this.overlapped = true;
      this.cells[k] = -1;
      this.overlaps.set(k, new Set([this.owners[current], id]));
    }
  }
  add(x, y, id) {
    const slot = this.slot(id);
    this.setCell(x, y, id, slot, false);
    (this.additions ??= []).push([x, y, id, slot]);
  }
  reconcile(world, layout, bodies, poses) {
    if (this.overlapped || !this.integerCells) return false;
    const changed = new Set([...bodies, ...poses.keys()]);
    for (const id of changed) {
      const oldBody = this.layout.groups.get(id);
      if (oldBody && !this.layout.hull(oldBody)) return false;
    }
    for (const [x, y, id, slot] of this.additions || []) this.setCell(x, y, id, slot, true);
    this.additions = undefined;
    for (const id of changed) {
      const old = this.layout.groups.get(id), previous = poses.has(id) ? poses.get(id) : world.readFish(id);
      if (!old || !previous) continue;
      const { xy } = this.layout.hull(old), slot = this.slots.get(id);
      for (let i = 0; i < xy.length; i += 2) {
        this.setCell(previous.x + previous.facing * xy[i], previous.y + xy[i + 1], id, slot, true);
      }
    }
    // Movement order and the adjacent-pair search use the same current body collection.
    this.layout = layout;
    for (const id of changed) {
      const fish = world.readFish(id), body = layout.groups.get(id);
      if (fish && body) this.update(fish, body);
    }
    return !this.overlapped;
  }
  ownersNear(positions, radius) {
    // Share the scan of completely covered sectors, but clip their edges to
    // the actual range. Callers still check sight, walls and eligibility.
    if (this.overlapped || this.fractional.size || this.unsafeHorizontal) return;
    const size = 10, columns = WORLD_WIDTH / size, rows = Math.ceil(occupancyRows / size);
    const sectors = new Uint8Array(rows * columns), nearby = new Uint8Array(this.owners.length), seen = new Set();
    for (const position of positions) {
      if (!Number.isSafeInteger(position.x) || !Number.isSafeInteger(position.y) || Math.abs(position.x) > 2 * WORLD_WIDTH) return;
      const x = wrapX(position.x), left = Math.ceil(x - radius), right = Math.floor(x + radius) + 1;
      const top = Math.max(0, Math.ceil(position.y - radius)), bottom = Math.min(occupancyRows, Math.floor(position.y + radius) + 1);
      if (top >= bottom) continue;
      const location = position.y * WORLD_WIDTH + x;
      if (seen.has(location)) continue;
      seen.add(location);
      for (let y = Math.floor(top / size); y * size < bottom; y++) {
        const startY = Math.max(top, y * size), endY = Math.min(bottom, (y + 1) * size);
        for (let bx = Math.floor(left / size); bx * size < right; bx++) {
          const column = (bx + columns) % columns, sector = y * columns + column;
          if (sectors[sector]) continue;
          const startX = Math.max(0, left - bx * size), endX = Math.min(size, right - bx * size);
          if (startX === 0 && endX === size && startY === y * size && endY === Math.min((y + 1) * size, occupancyRows)) sectors[sector] = 1;
          for (let cy = startY; cy < endY; cy++) {
            const offset = cy * WORLD_WIDTH + column * size;
            for (let i = offset + startX; i < offset + endX; i++) {
              const slot = this.cells[i];
              if (slot) nearby[slot] = 1;
            }
          }
        }
      }
    }
    return nearby;
  }
  prepareMovement(data, scenery, foods, weeds) {
    const depths = terrainOf(data).depths;
    const mask = this.obstacles ??= new Uint8Array(WORLD_WIDTH * MAX_FLOOR);
    const marked = this.markedObstacles ??= [];
    if (this.depths !== depths) {
      this.depths = depths;
      const terrain = this.terrain = new Uint8Array(WORLD_WIDTH * MAX_FLOOR);
      for (let x = 0; x < WORLD_WIDTH; x++) for (let y = Math.max(0, Math.ceil(depths[x])); y < MAX_FLOOR; y++) {
        terrain[y * WORLD_WIDTH + x] = 3;
      }
      mask.set(terrain);
    } else for (const index of marked) mask[index] = this.terrain[index];
    marked.length = 0;
    markObstacles(scenery, foods, weeds, mask, marked);
  }
  clearCell(x, y, id, pair, obstacle) {
    const column = x >= 0 && x < WORLD_WIDTH ? x : wrapX(x);
    if (y < 0 || y >= this.depths[column]) return false;
    const index = y * WORLD_WIDTH + column;
    if (this.obstacles[index] & obstacle) return false;
    const slot = this.cells[index];
    if (!slot) return true;
    if (slot < 0) return !foreignOwner(this.overlaps.get(index), id, pair);
    const owner = this.owners[slot];
    return pair?.status === 'active' ? owner === pair.male || owner === pair.female : owner === id;
  }
  update(fish, cells, remove = false) {
    const { x, y, facing, id } = fish, slot = this.slot(id), xy = this.layout.hull(cells)?.xy;
    if (xy) {
      for (let i = 0; i < xy.length; i += 2) this.setCell(x + facing * xy[i], y + xy[i + 1], id, slot, remove);
    } else {
      for (const cell of cells) this.setCell(x + facing * cell.x, y + cell.y, id, slot, remove);
    }
  }
  moveFish(fish, body, x, y, facing, hull, slot) {
    if (slot !== undefined && !this.overlapped && y + hull.bounds.minY >= 0 && y + hull.bounds.maxY < occupancyRows &&
        fish.y + hull.bounds.minY >= 0 && fish.y + hull.bounds.maxY < occupancyRows) {
      const { xy, bounds, offsetsRight, offsetsLeft, moveEdges } = hull, cells = this.cells;
      const { x: nextX, y: nextY, facing: nextFacing } = fish;
      const left = facing === 1 ? bounds.minX : -bounds.maxX, right = facing === 1 ? bounds.maxX : -bounds.minX;
      const dx = nextX - x, dy = nextY - y;
      if (nextFacing === facing && Math.abs(dx) <= 1 && Math.abs(dy) <= 1 &&
          Math.min(x, nextX) + left >= 0 && Math.max(x, nextX) + right < WORLD_WIDTH) {
        const direction = (dy + 1) * 3 + dx * facing + 1;
        let edges = moveEdges[direction];
        if (!edges) {
          const leaving = [], entering = [], offset = dx * facing + dy * 2 * WORLD_WIDTH;
          const positions = [];
          for (let i = 0; i < xy.length; i += 2) positions.push(xy[i] + xy[i + 1] * 2 * WORLD_WIDTH);
          const occupied = new Set(positions);
          for (let i = 0; i < offsetsRight.length; i++) {
            if (!occupied.has(positions[i] - offset)) leaving.push(i);
            if (!occupied.has(positions[i] + offset)) entering.push(i);
          }
          edges = moveEdges[direction] = { leaving, entering };
        }
        const offsets = facing === 1 ? offsetsRight : offsetsLeft;
        const origin = y * WORLD_WIDTH + x, target = nextY * WORLD_WIDTH + nextX;
        for (let i = 0; i < edges.leaving.length; i++) cells[origin + offsets[edges.leaving[i]]] = 0;
        for (let i = 0; i < edges.entering.length; i++) cells[target + offsets[edges.entering[i]]] = slot;
        return;
      }
      for (let i = 0; i < xy.length; i += 2) {
        const column = x + facing * xy[i];
        cells[(y + xy[i + 1]) * WORLD_WIDTH + (column >= 0 && column < WORLD_WIDTH ? column : wrapX(column))] = 0;
      }
      for (let i = 0; i < xy.length; i += 2) {
        const column = nextX + nextFacing * xy[i];
        cells[(nextY + xy[i + 1]) * WORLD_WIDTH + (column >= 0 && column < WORLD_WIDTH ? column : wrapX(column))] = slot;
      }
    } else {
      this.update({ id: fish.id, x, y, facing }, body, true);
      this.update(fish, body);
    }
  }
}
