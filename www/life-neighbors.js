import { WORLD_WIDTH, MAX_FLOOR, deltaX } from './geography.js';
import { gridProgram } from './swim-kernel.js';

export function fishNeighbors(geometry, canSeeLine, halfGrid, packed) {
  const { ordered, ranks } = geometry, n = ordered.length;
  const uniqueRanks = n === 0 || ranks.get(ordered[n - 1]) === n - 1;
  const size = uniqueRanks ? 5 : 10;
  halfGrid ??= ordered.every(p => Number.isInteger(2 * p.x) && Number.isInteger(2 * p.y));
  const stride = 2 ** Math.ceil(Math.log2(Math.max(1, n))), columns = WORLD_WIDTH / size;
  // Twice the distance is exact on a half-cell grid. Unique ranks fit below the stride.
  const numericOrder = halfGrid && uniqueRanks && stride * 25 < 2 ** 32;
  const scratch = geometry.scratch ??= {
    found: [], hits: new Uint32Array(n), distances: new Float64Array(n)
  };
  const { found, hits, distances } = scratch;
  let rows;
  function prepareBuckets() {
    if (rows) return rows;
    const buckets = geometry.buckets ??= { rows: [], bins: [] };
    rows = buckets.rows;
    for (const bin of buckets.bins) bin.length = 0;
    // In legacy ties, preserve the original order of bodies in each bin.
    for (const p of geometry.points?.values() ?? ordered) {
      const row = rows[Math.floor(p.y / size)] ??= [];
      const col = Math.floor(p.x / size);
      if (!row[col]) { row[col] = []; buckets.bins.push(row[col]); }
      row[col].push(p);
    }
    return rows;
  }
  function collect(p, radius) {
    const rows = prepareBuckets();
    const extent = radius + Number.EPSILON * WORLD_WIDTH * 4;
    const lo = Math.floor((p.y - extent) / size), hi = Math.floor((p.y + extent) / size);
    found.length = 0;
    for (let bx = Math.floor((p.x - extent) / size); bx <= Math.floor((p.x + extent) / size); bx++) {
      const column = (bx + columns) % columns;
      for (let by = lo; by <= hi; by++) {
        const bin = rows[by]?.[column];
        if (bin?.length) found.push(bin);
      }
    }
    return found;
  }
  function visitPairPartners(p, remaining, obstacles, visit) {
    const indexed = geometry.ordinalIds && !obstacles[p.slot] && packedIndex();
    if (indexed) {
      const { program, base, head, link, bits, words, hitsAt, bondHits } = indexed;
      const count = program.bond_neighbors(base, p.slot, WORLD_WIDTH * 2, MAX_FLOOR * 2, size * 2,
        base + head * 4, base + link * 4, base + bits * 4, words, remaining, base + hitsAt * 4);
      for (let i = 0; i < count; i++) visit(p, ordered[bondHits[i]]);
      return count;
    }
    let count = 0;
    for (const bin of collect(p, 12)) for (const q of bin) {
      if (geometry.ordinalIds ? p.slot >= q.slot : p.id >= q.id) continue;
      if (Math.abs(p.y - q.y) > 12) continue;
      const forward = horizontalDistance(p.x, q.x) <= 12;
      if (forward && (!obstacles[p.slot] || canSeeLine(p, q)) ||
          (halfGrid ? forward : horizontalDistance(q.x, p.x) <= 12) && (!obstacles[q.slot] || canSeeLine(q, p))) {
        hits[count++] = q.slot;
      }
    }
    const partners = hits.subarray(0, count).sort();
    count = Math.min(count, remaining);
    for (let i = 0; i < count; i++) visit(p, ordered[partners[i]]);
    return count;
  }
  function horizontalDistance(a, b) {
    if (!halfGrid) return Math.abs(deltaX(a, b));
    const gap = Math.abs(a - b);
    return Math.min(gap, WORLD_WIDTH - gap);
  }
  const compare = (a, b) => distances[a] - distances[b] || ranks.get(ordered[a]) - ranks.get(ordered[b]);
  function scanSchoolBin(p, obstacle, available, bx, by, visible) {
    const col = bx < 0 ? bx + columns : bx >= columns ? bx - columns : bx;
    const bin = rows[by]?.[col];
    if (!bin) return visible;
    const x = bx < 0 ? p.x + WORLD_WIDTH : bx >= columns ? p.x - WORLD_WIDTH : p.x;
    for (const q of bin) {
      if (q === p || !available[q.slot]) continue;
      const distance = Math.max(Math.abs(x - q.x), Math.abs(p.y - q.y));
      const rank = distance * 2 * stride + q.slot;
      if (distance > 12 || visible === 4 && rank >= hits[3] || obstacle && !canSeeLine(p, q)) continue;
      const last = Math.min(visible, 3);
      let i = last;
      while (i > 0 && hits[i - 1] > rank) { hits[i] = hits[i - 1]; i--; }
      hits[i] = rank;
      visible = last + 1;
    }
    return visible;
  }
  function schoolPartners(p, obstacle, available, out) {
    prepareBuckets();
    const col = Math.floor(p.x / size), row = Math.floor(p.y / size);
    const x = p.x - col * size, y = p.y - row * size;
    const edge = Math.min(x, size - x, y, size - y);
    let visible = scanSchoolBin(p, obstacle, available, col, row, 0);
    // Visit the center, then one border of bins at a time. Every later bin is
    // at least this far away. At equal distance its fish can still win by ID.
    for (let ring = 1; (ring - 1) * size + edge <= 12; ring++) {
      if (visible === 4 && Math.floor(hits[3] / stride) / 2 < (ring - 1) * size + edge) break;
      for (let bx = col - ring; bx <= col + ring; bx++) {
        visible = scanSchoolBin(p, obstacle, available, bx, row - ring, visible);
        visible = scanSchoolBin(p, obstacle, available, bx, row + ring, visible);
      }
      for (let by = row - ring + 1; by < row + ring; by++) {
        visible = scanSchoolBin(p, obstacle, available, col - ring, by, visible);
        visible = scanSchoolBin(p, obstacle, available, col + ring, by, visible);
      }
    }
    out.length = visible;
    for (let i = 0; i < visible; i++) out[i] = ordered[hits[i] & (stride - 1)];
    return out;
  }
  function sorted(p, obstacle, available, out = []) {
    if (numericOrder && available) {
      if (available === packed?.available) {
        const { program, base, head, link, selection, school, selected } = packed;
        out.length = program.school_companions(base, p.slot, WORLD_WIDTH * 2, MAX_FLOOR * 2, size * 2,
          base + head * 4, base + link * 4, base + school * 4, base + selection * 4);
        for (let i = 0; i < out.length; i++) {
          const candidate = ordered[selected[i]];
          // Blocking cannot change the order of the candidates that remain.
          if (obstacle && !canSeeLine(p, candidate)) return schoolPartners(p, obstacle, available, out);
          out[i] = candidate;
        }
        return out;
      }
      return schoolPartners(p, obstacle, available, out);
    }
    const bins = collect(p, 12);
    let visible = 0;
    for (const bin of bins) for (const q of bin) {
      const j = q.slot;
      if (q === p || available && !available[j]) continue;
      const distance = Math.max(horizontalDistance(p.x, q.x), Math.abs(q.y - p.y));
      if (distance > 12) continue;
      const rank = distance * 2 * stride + j;
      if (obstacle && !canSeeLine(p, q)) continue;
      if (numericOrder) hits[visible++] = rank;
      else { hits[visible++] = j; distances[j] = distance; }
    }
    out.length = available ? Math.min(4, visible) : visible;
    if (numericOrder) {
      if (visible > 1) hits.subarray(0, visible).sort();
      for (let i = 0; i < out.length; i++) out[i] = ordered[hits[i] & (stride - 1)];
    } else {
      if (visible > 1) hits.subarray(0, visible).sort(compare);
      for (let i = 0; i < out.length; i++) out[i] = ordered[hits[i]];
    }
    return out;
  }
  function closest(p, obstacle) {
    let best, bestDistance = 12, bestRank = Infinity;
    for (const bin of collect(p, 12)) for (const q of bin) {
      if (q === p) continue;
      const distance = Math.max(horizontalDistance(p.x, q.x), Math.abs(q.y - p.y));
      if (distance > bestDistance) continue;
      const rank = numericOrder ? q.slot : ranks.get(q);
      if (distance === bestDistance && rank >= bestRank || obstacle && !canSeeLine(p, q)) continue;
      best = q;
      bestDistance = distance;
      bestRank = rank;
    }
    return best;
  }
  function crowded(p, radius, obstacle, bins = collect(p, radius)) {
    let best, bestGap = 2, bestRank = Infinity, bestDistance = Infinity;
    for (const bin of bins) for (const q of bin) {
      const j = q.slot;
      if (q === p) continue;
      const horizontal = horizontalDistance(q.x, p.x), vertical = Math.abs(q.y - p.y);
      const gap = Math.max(horizontal - p.halfWidth - q.halfWidth, vertical - p.halfHeight - q.halfHeight);
      if (gap > bestGap) continue;
      const distance = Math.max(halfGrid ? horizontal : horizontalDistance(p.x, q.x), vertical);
      if (distance > 12 || obstacle && !canSeeLine(p, q)) continue;
      const rank = numericOrder ? j : ranks.get(q);
      if (gap < bestGap || rank < bestRank || rank === bestRank && distance < bestDistance) {
        best = q; bestGap = gap; bestRank = rank; bestDistance = distance;
      }
    }
    return best;
  }
  let inspected = 0;
  function packedIndex() {
    if (numericOrder && geometry.denseCrowd) packed ??= packCrowdedBodies(geometry, size) || false;
    return packed || undefined;
  }
  function schoolAvailability() { return packedIndex()?.available ?? new Uint8Array(n); }
  function packedSchools() {
    if (!packed) return;
    const { program, base, head, link, school, leadersAt, schoolLeaders } = packed;
    program.school_leaders(base, n, WORLD_WIDTH * 2, MAX_FLOOR * 2, size * 2,
      base + head * 4, base + link * 4, base + school * 4, base + leadersAt * 4);
    return schoolLeaders;
  }
  function nearestBody(p, radius, obstacle) {
    if (!geometry.denseCrowd) {
      const bins = collect(p, radius);
      for (const bin of bins) inspected += bin.length;
      if (inspected < n) return crowded(p, radius, obstacle, bins);
      geometry.denseCrowd = true;
    }
    const slots = packedIndex()?.result;
    if (!slots) return crowded(p, radius, obstacle);
    const best = ordered[slots[p.slot]];
    if (!best || !obstacle || canSeeLine(p, best)) return best;
    return crowded(p, radius, obstacle); // A blocked nearest fish can have a visible runner-up.
  }
  return { visitPairPartners, sorted, closest, packedCrowd: packedIndex, schoolAvailability, packedSchools, crowded: numericOrder ? nearestBody : crowded };
}

function packCrowdedBodies(geometry, size) {
  const { ordered } = geometry, count = ordered.length;
  const bins = (WORLD_WIDTH / size) * (Math.floor(MAX_FLOOR / size) + 1);
  if (!geometry.crowdIndex) {
    const program = gridProgram(), base = Number(program.__heap_base.value);
    const link = count * 4, nearest = link + count, gap = nearest + count, head = gap + count;
    const selection = head + bins, school = selection + 4;
    const bits = school + Math.ceil(count / 4), words = Math.ceil(count / 32), hitsAt = bits + words;
    const leadersAt = hitsAt + count, bytes = base + (leadersAt + count) * Int32Array.BYTES_PER_ELEMENT;
    const pages = Math.ceil((bytes - program.memory.buffer.byteLength) / 65536);
    if (pages > 0) program.memory.grow(pages);
    geometry.crowdIndex = { program, base, link, nearest, gap, head, selection, school, bits, words, hitsAt, leadersAt,
      coordinates: new Int32Array(program.memory.buffer, base, link),
      result: new Int32Array(program.memory.buffer, base + nearest * 4, count),
      escapeDirections: new Int32Array(program.memory.buffer, base + gap * 4, count),
      selected: new Int32Array(program.memory.buffer, base + selection * 4, 4),
      available: new Uint8Array(program.memory.buffer, base + school * 4, count),
      bondHits: new Int32Array(program.memory.buffer, base + hitsAt * 4, count),
      schoolLeaders: new Int32Array(program.memory.buffer, base + leadersAt * 4, count) };
  }
  const { program, base, link, nearest, gap, head, coordinates } = geometry.crowdIndex;
  let widest = 0;
  for (let i = 0; i < count; i++) {
    const { x, y, halfWidth, halfHeight } = ordered[i], offset = i * 4;
    const width = 2 * halfWidth, height = 2 * halfHeight;
    if (!(x >= 0 && x < WORLD_WIDTH && y >= 0 && y <= MAX_FLOOR &&
        Number.isInteger(width) && width >= 0 && width < 2 * WORLD_WIDTH &&
        Number.isInteger(height) && height >= 0 && height < 2 * WORLD_WIDTH)) return;
    coordinates[offset] = x * 2;
    coordinates[offset + 1] = y * 2;
    coordinates[offset + 2] = width;
    coordinates[offset + 3] = height;
    widest = Math.max(widest, width, height);
  }
  program.nearest_bodies(base, count, WORLD_WIDTH * 2, MAX_FLOOR * 2, size * 2, widest,
    base + head * 4, base + link * 4, base + nearest * 4, base + gap * 4);
  return geometry.crowdIndex;
}
