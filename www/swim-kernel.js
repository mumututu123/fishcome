import { WORLD_WIDTH, MAX_FLOOR } from './geography.js';
import { swimProgram } from './swim-program.js';

const poseBytes = 5 * Float64Array.BYTES_PER_ELEMENT;
const inputBytes = 32;
const pageBytes = 65536;
const grids = new WeakMap();

// Non-integer positions and breeding units retain their existing geometry
// predicates. Movement order, remainders and turn decisions live in the module.
let geometry;
const scalar = new WebAssembly.Instance(swimProgram, { geometry: {
  fits: (x, y, facing) => geometry.fits(x, y, facing),
  turns: (x, y, facing) => geometry.turns(x, y, facing)
} }).exports;
const scalarOffset = Number(scalar.__heap_base.value);
const scalarPose = new Float64Array(scalar.memory.buffer, scalarOffset, 5);
export function swimOne(fish, pivot, dt, speedX, speedY, direction, offset, avoid, probes) {
  scalarPose[0] = fish.x; scalarPose[1] = fish.y; scalarPose[2] = fish.facing;
  scalarPose[3] = fish.cx || 0; scalarPose[4] = fish.cy || 0;
  geometry = probes;
  try {
    return scalar.swim_one(scalarOffset, pivot, dt, speedX, speedY, direction.dx, direction.dy, offset, avoid);
  } finally {
    geometry = undefined;
  }
}
export const singlePose = scalarPose;

// The native input stores each axis as a signed two-bit value.
export function swimHeading({ dx, dy }) {
  return (dx & 3) | ((dy & 3) << 2);
}

export function packedGrid(grid, count) {
  let packed = grids.get(grid);
  if (!packed) {
    packed = new PackedGrid(grid);
    grids.set(grid, packed);
  }
  packed.prepare(count);
  return packed;
}

// Numeric grid operations use compiled hulls. Only single legacy moves call back into world geometry.
export function gridProgram() {
  const missingHull = () => { throw new Error('Missing packed fish hull'); };
  return new WebAssembly.Instance(swimProgram, { geometry: { fits: missingHull, turns: missingHull } }).exports;
}

class PackedGrid {
  constructor(grid) {
    this.program = gridProgram();
    this.grid = grid;
    this.ownersOffset = Number(this.program.__heap_base.value);
    this.maskOffset = this.ownersOffset + grid.cells.byteLength;
    this.poseOffset = Math.ceil((this.maskOffset + WORLD_WIDTH * MAX_FLOOR) / 8) * 8;
    this.capacity = 0;
    this.ownersLength = grid.cells.length;
  }
  reserve(bytes) {
    const { memory } = this.program;
    const pages = Math.ceil((bytes - memory.buffer.byteLength) / pageBytes);
    if (pages > 0) memory.grow(pages);
    if (this.words?.buffer === memory.buffer) return;
    const { cells, obstacles } = this.grid;
    this.words = new Int32Array(memory.buffer);
    this.doubles = new Float64Array(memory.buffer);
    this.grid.cells = new Int32Array(memory.buffer, this.ownersOffset, this.ownersLength);
    this.grid.obstacles = new Uint8Array(memory.buffer, this.maskOffset, WORLD_WIDTH * MAX_FLOOR);
    // Growing WebAssembly memory keeps its contents and invalidates the old
    // views. Import the existing JS tables only when first attaching the grid.
    if (cells.length && cells.buffer !== memory.buffer) this.grid.cells.set(cells);
    if (obstacles?.length && obstacles.buffer !== memory.buffer) this.grid.obstacles.set(obstacles);
  }
  prepare(count) {
    if (this.capacity < count || this.shapes?.size > this.grid.layout.geometryLimit) {
      this.capacity = Math.max(this.capacity, count);
      this.inputOffset = this.poseOffset + this.capacity * poseBytes;
      this.trailsOffset = this.inputOffset + this.capacity * inputBytes;
      this.shapeEnd = this.trailsOffset + this.capacity * 4;
      this.shapes = new Map();
      this.swimmers = [];
      this.hulls = [];
      this.reserve(this.shapeEnd);
    }
  }
  shape(hull) {
    let ptr = this.shapes.get(hull);
    if (ptr !== undefined) return ptr;
    ptr = this.shapeEnd;
    const { xy, sweep, bounds } = hull;
    this.shapeEnd += 4 * (6 + xy.length + sweep.length);
    this.reserve(this.shapeEnd);
    const word = ptr / 4;
    this.words.set([xy.length / 2, bounds.minX, bounds.maxX, bounds.minY, bounds.maxY, sweep.length / 3], word);
    this.words.set(xy, word + 6);
    this.words.set(sweep, word + 6 + xy.length);
    this.shapes.set(hull, ptr);
    return ptr;
  }
  put(index, swimmer, heading, avoidanceSeed, previous) {
    const fish = swimmer.fish, pose = this.poseOffset / 8 + index * 5;
    const input = (this.inputOffset + index * inputBytes) / 8, word = input * 2;
    if (!previous || this.swimmers[index] !== swimmer || this.hulls[index] !== swimmer.hull) {
      const hull = this.shape(swimmer.hull);
      this.swimmers[index] = swimmer;
      this.hulls[index] = swimmer.hull;
      this.doubles[input] = swimmer.speedX;
      this.doubles[input + 1] = swimmer.speedY;
      this.words[word + 4] = swimmer.slot;
      this.words[word + 5] = hull;
      this.words[word + 7] = avoidanceSeed;
    }
    const doubles = this.doubles;
    if (!previous || previous[swimmer.ordinal] !== index + 1) {
      doubles[pose] = fish.x;
      doubles[pose + 1] = fish.y;
      doubles[pose + 2] = fish.facing;
    }
    doubles[pose + 3] = fish.cx || 0;
    doubles[pose + 4] = fish.cy || 0;
    this.aim(index, heading);
  }
  aim(index, heading) {
    const word = (this.inputOffset + index * inputBytes) / 4;
    this.words[word + 6] = heading;
  }
  aimAvoidance(first, order, start, end, nearFood, escape, aimFallback) {
    // The input rows are already installed for this run. Write the confirmed
    // headings in place and retain the full decision for exceptions.
    const words = this.words, stride = inputBytes / 4;
    let word = this.inputOffset / 4 + first * stride + 6, allWander = true;
    for (let i = start; i < end; i++, word += stride) {
      const entry = order[i], swimmer = entry[3];
      const seesFood = nearFood && (swimmer.slot === undefined || nearFood[swimmer.slot]);
      const heading = seesFood ? undefined : escape(entry[0], swimmer.fish, swimmer.rank);
      if (heading === undefined) {
        if (!aimFallback(entry, first + i - start, false, Boolean(seesFood))) allWander = false;
      } else {
        words[word] = heading;
        allWander = false;
      }
    }
    return allWander;
  }
  advance(count, dt, start, avoidanceOrder) {
    this.program.swim(count, this.ownersOffset, this.maskOffset, WORLD_WIDTH, MAX_FLOOR,
      this.poseOffset + start * poseBytes, this.inputOffset + start * inputBytes, this.trailsOffset + start * 4, dt, avoidanceOrder);
  }
}
