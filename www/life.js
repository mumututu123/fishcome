import { bounds, CONFIG, hash } from './engine.js';
import { fishNeighbors } from './life-neighbors.js';
import { schoolMembership } from './fish-school.js';
import { hasActiveBreeding } from './breeding.js';
import { advanceBond, bondLimit, bondSecondsAt, compareBondIntervals, familiarSeconds } from './bond-interval.js';
import { WORLD_WIDTH, wrapX, deltaX, worldKey } from './geography.js';
import { EVENTS, activeEvent, updateEvents, validEvent, eventSchedule, eventNarration, eventMotion } from './random-events.js';
import { validLegendStory } from './legends.js';
import { swimHeading } from './swim-kernel.js';

// Ambient life has no player commands. All randomness is tied to world/fish IDs.
export const LIFE = Object.freeze({ wanderPeriod: 12000, weatherPeriod: 180000, weatherDuration: 55000, familiar: familiarSeconds, haunt: 45, reunion: 180000, storyLimit: 512, bondLimit, planktonLife: 75000 });
const followsFamiliar = now => now % 180000 < 45000;
const TYPES = ['quiet', 'social', 'deep', 'curious'];
const HABITS = { quiet: '喜欢独自慢慢游', social: '喜欢往热闹的地方凑', deep: '喜欢在海底附近闲逛', curious: '喜欢绕着造景探索' };
const KINDS = new Set(['arrive', 'meal', 'grass', 'friend', 'reunion', 'haunt', 'birth', 'depart', 'revisit', 'rediscover', 'ambient', 'captured', 'cthulhuDepart', 'atomicSurvivor', 'shipMeal', 'depressed', 'recovered']);
function choose(a, b) {
  if (!a || a === b) return b;
  if (!b) return a;
  const left = Object.keys(a), right = Object.keys(b);
  if (left.length === right.length && left.every((key, i) => key === right[i] && a[key] === b[key])) return b;
  return JSON.stringify(a) < JSON.stringify(b) ? a : b;
}
const trim = (map, limit, score = r => r.at) => Object.fromEntries(Object.entries(map).sort(([a, x], [b, y]) => score(y) - score(x) || a.localeCompare(b)).slice(0, limit));
const distance = (a, b) => Math.max(Math.abs(deltaX(a.x, b.x)), Math.abs(a.y - b.y));
export const personality = id => TYPES[hash(`habit:${id}`) % TYPES.length];
export const personalityText = id => HABITS[personality(id)];
export const lightDepth = weather => 18 + hash(`light:${weather.seed}:${weather.slot}`) % 22;
export const pairKey = (a, b) => [a, b].sort().join('|');
export function newLife(now) { return { at: now, bonds: {}, places: {}, haunts: {}, stories: {}, bloomThrough: {}, events: {}, eventThrough: {} }; }
function state(world, now) { return world.data.life ||= newLife(now); }
export function weatherAt(data, now = data.tick) {
  const seed = data.terrain?.seed || Object.keys(data.roots).sort()[0], slot = Math.floor(now / LIFE.weatherPeriod), started = slot * LIFE.weatherPeriod;
  const type = ['calm', 'current', 'light', 'plankton'][hash(`weather:${seed}:${slot}`) % 4], active = now >= started && now < started + LIFE.weatherDuration && type !== 'calm' && !(type === 'plankton' && started < data.roots[seed]);
  return { seed, slot, started, type: active ? type : 'calm', active, direction: hash(`current:${seed}:${slot}`) % 2 ? 1 : -1, label: active ? { current: '一阵轻轻的水流', light: '光带正在海里漫游', plankton: '浮游食物路过这片海' }[type] : '海里风平浪静' };
}
export function planktonSource(data, seed, slot, index) {
  const { roots } = data, born = slot * LIFE.weatherPeriod;
  if (!Number.isInteger(slot) || slot < 0 || !Number.isInteger(index) || index < 0 || index >= 10 ||
      roots[seed] === undefined || born < roots[seed] || weatherAt({ roots, terrain: { seed } }, born).type !== 'plankton') return null;
  return planktonCell(seed, slot, index);
}
function planktonCell(seed, slot, index) {
  const id = `plankton:${seed}:${slot}:${index}`, r = hash(id);
  return { id, ch: '*', color: '#d8ebb1', x: r % 1000, y: 5 + Math.floor(r / 1000) % 24, born: slot * LIFE.weatherPeriod };
}
export function validPlankton(cell, roots) {
  const source = cell?.plankton, initial = source && planktonSource({ roots }, source.seed, source.slot, source.index);
  const eaten = cell?.path?.some(event => event.reason === 'eat');
  return !!initial && cell.id === initial.id && cell.created === initial.born && cell.payer === '' && (['scene', 'burn'].includes(cell.kind) && eaten || cell.color === initial.color) && ['burn', 'fish', 'food', 'scene'].includes(cell.kind) && (eaten || (cell.kind !== 'scene' && cell.ch === initial.ch && cell.born === initial.born));
}
export const freshPlankton = cell => !!cell.plankton && !cell.path.some(event => event.reason === 'eat');
function makeStory(kind, fish, at, extra) {
  const id = `${kind}:${fish}${extra.other ? ':' + extra.other : ''}${extra.scene ? ':' + extra.scene : ''}${kind === 'reunion' ? ':' + Math.floor(at / 600000) : ''}${extra.visit !== undefined ? ':' + extra.visit : ''}${extra.event ? ':' + extra.event : ''}${extra.legendary ? ':' + extra.legendary : ''}`;
  return { id, kind, fish, at, ...extra };
}
export function recordStory(world, kind, fish, at, extra = {}) {
  if (world.activeStoryWriter) return world.activeStoryWriter(world, kind, fish, at, extra);
  const life = state(world, at), story = makeStory(kind, fish, at, extra);
  life.stories[story.id] = choose(life.stories[story.id], story);
  if (Object.keys(life.stories).length > LIFE.storyLimit) life.stories = trim(life.stories, LIFE.storyLimit);
  world.dirty = true;
}
export function withStoryBatch(world, work) {
  if (world.activeStoryWriter) return work(world.activeStoryWriter);
  let life, stories, storyCount;
  function retainStories() {
    if (storyCount <= LIFE.storyLimit) return;
    stories = trim(stories, LIFE.storyLimit);
    storyCount = LIFE.storyLimit;
  }
  function record(_, kind, fish, at, extra = {}) {
    if (!stories) {
      life = state(world, at);
      stories = { ...(world.readStories?.() ?? life.stories) };
      storyCount = Object.keys(stories).length;
    }
    const story = makeStory(kind, fish, at, extra), id = story.id;
    // Rank distinct additions together when the batch closes. A repeated ID
    // must first see whether its previous story survived.
    if (stories[id]) retainStories();
    if (stories[id]) stories[id] = choose(stories[id], story);
    else { stories[id] = story; storyCount++; }
  }
  world.activeStoryWriter = record;
  try {
    return work(record);
  } finally {
    world.activeStoryWriter = undefined;
    if (stories) {
      retainStories();
      life.stories = stories;
      world.dirty = true;
    }
  }
}
function clearLine(a, b, blockedRows, blockers) {
  const dx = deltaX(b.x, a.x), dy = b.y - a.y, steps = Math.ceil(Math.max(Math.abs(dx), Math.abs(dy)));
  for (let i = 1; i < steps; i++) {
    const y = Math.round(a.y + dy * i / steps), row = blockedRows[y];
    if (!row) continue;
    const x = Math.round(a.x + dx * i / steps);
    const column = x < 0 ? x + WORLD_WIDTH : x >= WORLD_WIDTH ? x - WORLD_WIDTH : x;
    if (row[column]) {
      if (blockers) {
        const key = worldKey(column, y);
        if (!blockers.has(key)) blockers.set(key, a.slot);
      }
      return false;
    }
  }
  return true;
}
function indexPoints(points) {
  const size = 10, columns = WORLD_WIDTH / size, bins = Array(columns);
  for (const p of points) {
    const column = Math.floor(wrapX(p.x) / size), row = Math.floor(p.y / size);
    const rows = bins[column] ??= new Map();
    if (!rows.has(row)) rows.set(row, []);
    rows.get(row).push(p);
  }
  return (p, radius) => {
    // Include boundary cells even when deltaX rounds a saved fractional coordinate.
    const extent = radius + Number.EPSILON * WORLD_WIDTH * 4;
    const x = wrapX(p.x), row = Math.floor(p.y / size);
    const firstColumn = Math.floor((x - extent) / size), lastColumn = Math.floor((x + extent) / size);
    const firstOffset = Math.floor((p.y - extent) / size) - row, lastOffset = Math.floor((p.y + extent) / size) - row;
    const found = [];
    for (let column = firstColumn; column <= lastColumn; column++) {
      const rows = bins[(column + columns) % columns];
      if (!rows) continue;
      for (let offset = firstOffset; offset <= lastOffset; offset++) {
        const bin = rows.get(row + offset);
        if (bin) for (const point of bin) found.push(point);
      }
    }
    return found;
  };
}
function schoolGeometry(world, layout, roster, previous) {
  const centerByBody = previous?.centerByBody ?? new WeakMap();
  if (layout.reshaped && previous?.roster === roster && previous.groups === layout.reshaped.before) {
    for (const id of layout.reshaped.ids) {
      const point = previous.points.get(id);
      if (!point) continue;
      const cells = layout.groups.get(id), box = layout.hull(cells)?.bounds ?? bounds(cells);
      const center = previous.centers[point.order];
      point.halfWidth = (box.maxX - box.minX) / 2;
      point.halfHeight = (box.maxY - box.minY) / 2;
      center.localX = (box.maxX + box.minX) / 2;
      center.localY = (box.maxY + box.minY) / 2;
      centerByBody.delete(layout.reshaped.before.get(id));
      centerByBody.set(cells, center);
      // The radius is a search bound. The exact gaps are tested for each fish.
      previous.maxRadius = Math.max(previous.maxRadius, point.halfWidth, point.halfHeight);
    }
    previous.groups = layout.groups;
    return previous;
  }
  const points = new Map(), centers = [], ordered = [], ranks = new Map();
  let subset = !!previous?.orderedPairs, maxRadius = 0, rank = 0;
  for (const [id, cells] of layout.groups) {
    const fish = world.readFish(id);
    if (!fish || !cells.length) continue;
    let center = centerByBody.get(cells);
    if (!center || center.fish !== fish) {
      const box = layout.hull(cells)?.bounds ?? bounds(cells);
      const point = { id, x: 0, y: 0, halfWidth: (box.maxX - box.minX) / 2, halfHeight: (box.maxY - box.minY) / 2 };
      center = { fish, point, ordinal: world.swimOrdinal?.(id), localX: (box.minX + box.maxX) / 2, localY: (box.minY + box.maxY) / 2 };
      centerByBody.set(cells, center);
    }
    if (subset && !previous.points.has(id)) subset = false;
    const { point } = center;
    point.order = centers.length;
    maxRadius = Math.max(maxRadius, point.halfWidth, point.halfHeight);
    points.set(id, point);
    centers.push(center);
  }
  for (const [id] of layout.ordered) {
    const point = points.get(id);
    if (!point) continue;
    if (ordered.length && (subset || ordered.at(-1).id.localeCompare(id))) rank++;
    ranks.set(point, rank);
    point.slot = ordered.length;
    ordered.push(point);
  }
  // Check that each leading ID owns a disjoint range in the actual locale's
  // pair-key ordering. Legacy names with overlapping ranges use the bounded sort.
  const first = ordered[0]?.id, last = ordered.at(-1)?.id;
  const orderedPairs = subset && ordered.length > 0 || rank + 1 === ordered.length && ordered.every((p, i) =>
    /^[a-z0-9:-]+$/.test(p.id) && (!i || (ordered[i - 1].id + '|' + last).localeCompare(p.id + '|' + first) < 0));
  const ordinalIds = ordered.every((p, i) => !i || ordered[i - 1].id < p.id);
  return { groups: layout.groups, roster, points, centers, centerByBody, ordered, ranks, orderedPairs, ordinalIds, maxRadius };
}

export function indexSchoolBodies(world, layout) {
  const roster = world.fishValues(), previous = layout.school;
  if (previous?.groups === layout.groups && previous.roster === roster) return previous;
  return layout.school = schoolGeometry(world, layout, roster, previous);
}

function readSchoolCenters(geometry, poses) {
  const data = poses?.grid.doubles, base = poses?.grid.poseOffset / 8;
  let halfGrid = true;
  for (const { fish, point: p, ordinal, localX, localY } of geometry.centers) {
    const row = poses?.index[ordinal];
    if (row) {
      const i = base + (row - 1) * 5;
      p.x = wrapX(data[i] + data[i + 2] * localX);
      p.y = data[i + 1] + localY;
    } else {
      p.x = wrapX(fish.x + fish.facing * localX);
      p.y = fish.y + localY;
    }
    halfGrid &&= Number.isInteger(2 * p.x) && Number.isInteger(2 * p.y);
  }
  return halfGrid;
}

const sectorSize = 10, sectorColumns = WORLD_WIDTH / sectorSize;
function sightWalls(scenery) {
  const blocked = [], sectors = [], marked = new Set();
  // Sight extends twelve cells. Mark the surrounding ten-cell sectors once
  // per obstacle so swimmers away from scenery need no wall search.
  for (const key of scenery.keys()) {
    const comma = key.indexOf(','), x = Number(key.slice(0, comma)), y = Number(key.slice(comma + 1));
    const col = Math.floor(x / sectorSize), row = Math.floor(y / sectorSize);
    const sector = row * sectorColumns + col;
    if (!marked.has(sector)) {
      marked.add(sector);
      for (let dy = -2; dy <= 2; dy++) {
        const nearby = sectors[row + dy] ??= new Uint8Array(sectorColumns);
        for (let dx = -2; dx <= 2; dx++) nearby[(col + dx + sectorColumns) % sectorColumns] = 1;
      }
    }
    if (Number.isInteger(x) && Number.isInteger(y)) (blocked[y] ??= new Uint8Array(WORLD_WIDTH))[x] = 1;
  }
  return { blocked, sectors };
}
function nearWall(p, sectors) {
  return sectors[Math.floor(p.y / sectorSize)]?.[Math.floor(p.x / sectorSize)] || 0;
}
function keepsWalls(scenery, walls) {
  for (const key of walls.keys()) if (!scenery.has(key)) return false;
  return true;
}
function chooseSchools(world, ordered, neighbors, obstacles, breeding, onGroup, resume) {
  const { sorted, schoolAvailability, packedSchools } = neighbors;
  const available = schoolAvailability().fill(1);
  if (breeding) for (const p of ordered) if (world.breedingState(p.id)) available[p.slot] = 0;
  return (!onGroup && !obstacles?.includes(1) && packedSchools()) ||
    schoolMembership(ordered, available, (point, free, out) => sorted(point, obstacles?.[point.slot], free, out), onGroup, resume);
}

function visitNeighborPairs(ordered, { visitPairPartners }, obstacles, visit) {
  let remaining = LIFE.bondLimit;
  for (const point of ordered) {
    remaining -= visitPairPartners(point, remaining, obstacles, visit);
    if (!remaining) break;
  }
}

function visitPreparedPairs(pairs, visit) {
  for (let i = 0; i < pairs.length; i += 3) visit(pairs[i].id, pairs[i + 1].id, pairs[i + 2]);
}

// The roster fixes both slot numbers. Retain names for repeated encounters.
function bondKey(geometry, a, b) {
  const pairNames = geometry.pairNames ??= new Map();
  const slot = a.slot * geometry.ordered.length + b.slot;
  let name = pairNames.get(slot);
  if (name === undefined) {
    if (pairNames.size >= LIFE.bondLimit * 2) pairNames.clear();
    name = a.id + '|' + b.id;
    pairNames.set(slot, name);
  }
  return name;
}

export function prepareDenseNeighbors(world, tick, initial = false) {
  const previous = world.movingPopulation?.grid.layout, poses = world.currentSwimColumns?.();
  const geometry = previous?.school;
  if (!geometry || geometry.roster !== world.fishValues()) return;
  if (initial) {
    // Large admissions will need the packed index on their first step.
    if (geometry.ordered.length < WORLD_WIDTH) return;
    geometry.denseCrowd = true;
  } else if (!geometry.crowdIndex || !poses) return;
  const groups = world.fishGroups();
  let layout = previous;
  if (layout.groups !== groups) {
    if (!world.bodyEdits?.(layout.groups, groups)?.sameOrder) return;
    layout = world.bodyLayout(groups);
    if (layout.school !== geometry) return;
  }
  if (geometry.groups !== layout.groups) {
    // Eating changes a body without moving its row in the existing workspace.
    if (layout.reshaped?.before !== geometry.groups) return;
    indexSchoolBodies(world, layout);
  }
  const halfGrid = readSchoolCenters(geometry, poses);
  let blocked, blockers;
  const neighbors = fishNeighbors(geometry, (p, q) => clearLine(p, q, blocked, blockers), halfGrid), packed = neighbors.packedCrowd();
  if (!packed) return;
  let schools, schoolSight, pairs, bonds;
  const settled = world.data.tick;
  const schoolElapsed = tick % 60000;
  // The first step can pass without a request for the new formation.
  const opening = schoolElapsed < 2 * CONFIG.step || Math.floor(tick / 60000) > Math.floor(settled / 60000);
  const prepareSchools = schoolElapsed < 18000 && (opening || geometry.schoolsAt === settled) && !hasActiveBreeding(world.data);
  const previousAt = world.data.life?.at, elapsed = tick - previousAt;
  const preparePairs = geometry.orderedPairs && geometry.ordinalIds && elapsed >= 1000 && elapsed <= 2500;
  const { ordered } = geometry;
  if (preparePairs) {
    // Prepare the observation from committed positions and the published bond
    // table. The next step still decides whether these inputs are current.
    pairs = [];
    visitNeighborPairs(ordered, neighbors, [], (a, b) => pairs.push(a, b, bondKey(geometry, a, b)));
    const spans = elapsed === 1000 && world.activeBondSpans?.(previousAt);
    if (spans) {
      bonds = observeOrderedBonds(visit => visitPreparedPairs(pairs, visit), spans.table, tick, previousAt, 1, spans);
      if (followsFamiliar(tick)) {
        const { active, head } = bonds;
        bonds.familiar = familiarFishIds(head.filter(key => bondSecondsAt(active[key], tick) >= LIFE.familiar));
      }
    }
  }
  if (prepareSchools) {
    const scenery = world.sceneryMap();
    let obstacles;
    if (scenery.size) {
      const walls = sightWalls(scenery);
      blocked = walls.blocked;
      obstacles = Uint8Array.from(ordered, point => nearWall(point, walls.sectors));
      if (obstacles.includes(1)) {
        blockers = new Map();
        schoolSight = { scenery, blocked, obstacles, blockers };
      }
    }
    schools = chooseSchools(world, ordered, neighbors, obstacles, false);
  }
  geometry.prepared = { poses, revision: world.poseRevision?.(), groups: layout.groups, halfGrid, packed, tick, schools, schoolSight, pairs, bonds };
}

export function familiarFishIds(keys) {
  const ids = new Set();
  // Older IDs may contain a pipe. Keep every possible split for the exact bond lookup.
  for (const key of keys) for (let i = key.indexOf('|'); i >= 0; i = key.indexOf('|', i + 1)) {
    ids.add(key.slice(0, i));
    ids.add(key.slice(i + 1));
  }
  return ids;
}

export function lifeContext(world, now, scenery, groups, sharedLayout) {
  const layout = sharedLayout || world.bodyLayout(groups);
  // Only the simulation loop lends its workspace to the next tick. Public
  // contexts requested by tools and the renderer retain their own positions.
  const geometry = sharedLayout ? indexSchoolBodies(world, layout) : schoolGeometry(world, layout, world.fishValues());
  const { points, ordered, maxRadius } = geometry;
  const sortedNeighbors = new Map(), scenes = new Map();
  const sceneryPoints = [];
  for (const { scene, cell } of scenery.values()) {
    if (world.data.ops[scene.id]?.kind === 'scene') {
      sceneryPoints.push({ id: scene.id, x: wrapX(scene.x + cell.x), y: scene.y + cell.y });
    }
  }
  const nearScenery = sceneryPoints.length ? indexPoints(sceneryPoints) : null;
  const poses = world.currentSwimColumns?.(), ready = geometry.prepared;
  const prepared = ready && ready.poses === poses && ready.groups === groups &&
    ready.revision === world.poseRevision?.() ? ready : undefined;
  geometry.prepared = undefined;
  const schools = prepared?.tick === now && prepared.schools;
  const schoolSight = schools ? prepared.schoolSight : undefined;
  // The movement pass may add sediment to scenery after this sight snapshot.
  const sameSchoolWalls = schoolSight?.scenery.size === scenery.size && keepsWalls(scenery, schoolSight.scenery);
  const checkedSight = sameSchoolWalls && schoolSight;
  const { blocked: blockedRows, sectors } = checkedSight || sightWalls(scenery);
  const nearObstacle = checkedSight?.obstacles ?? (geometry.obstacles ??= new Uint8Array(ordered.length));
  let firstReopened = ordered.length;
  if (schoolSight && !sameSchoolWalls) for (const [key, leader] of schoolSight.blockers) {
    if (!scenery.has(key)) firstReopened = Math.min(firstReopened, leader);
  }
  const halfGrid = prepared?.halfGrid ?? readSchoolCenters(geometry, poses);
  if (!scenery.size) nearObstacle.fill(0);
  else if (!checkedSight || nearScenery) for (const p of points.values()) {
    if (!checkedSight) nearObstacle[p.slot] = nearWall(p, sectors);
    if (!nearScenery || !nearObstacle[p.slot]) continue;
    const spots = nearScenery(p, 16);
    let closest, closestDistance = 16;
    for (const q of spots) {
      const separation = distance(p, q);
      if (separation <= closestDistance && (!closest || separation < closestDistance || q.id.localeCompare(closest.id) < 0)) {
        closest = q;
        closestDistance = separation;
      }
    }
    if (closest) scenes.set(p.id, closest);
  }
  let spatial;
  const neighborhood = () => spatial ??= fishNeighbors(geometry, (p, q) => clearLine(p, q, blockedRows), halfGrid, prepared?.packed);
  if (!sharedLayout) neighborhood();
  const neighbors = {
    get(id) {
      if (sortedNeighbors.has(id)) return sortedNeighbors.get(id);
      const p = points.get(id);
      if (!p) return;
      const result = neighborhood().sorted(p, nearObstacle[p.slot]);
      sortedNeighbors.set(id, result);
      return result;
    },
    *[Symbol.iterator]() { for (const id of points.keys()) yield [id, this.get(id)]; }
  };
  function closestNeighbor(p) {
    if (!p) return;
    const cached = sortedNeighbors.get(p.id);
    return cached ? cached[0] : neighborhood().closest(p, nearObstacle[p.slot]);
  }
  function crowdedNeighbor(p) {
    if (!p) return;
    const radius = Math.min(12, 2 + maxRadius + Math.max(p.halfWidth, p.halfHeight));
    return neighborhood().crowded(p, radius, nearObstacle[p.slot]);
  }
  const schoolSlot = Math.floor(now / 60000);
  function leaderMotion(p) {
    if (geometry.schoolSlot !== schoolSlot) { geometry.schoolSlot = schoolSlot; geometry.leaders = []; }
    if (!geometry.leaders[p.slot]) {
      const r = hash(`school:${p.id}:${schoolSlot}`);
      geometry.leaders[p.slot] = { dx: r % 2 ? 1 : -1, dy: [0, 0, -1, 1][Math.floor(r / 2) % 4], leader: p.id };
    }
    return geometry.leaders[p.slot];
  }
  function assignSchools(onGroup) {
    if (!onGroup) geometry.schoolsAt = now;
    const breeding = hasActiveBreeding(world.data);
    if (!onGroup && !breeding && schools) {
      if (sameSchoolWalls) return schools;
      // Earlier choices still have the same available fish and line of sight.
      let first = firstReopened;
      if (nearObstacle.includes(1)) for (let member = 0; member < schools.length; member++) {
        const leader = schools[member] - 1;
        if (leader >= 0 && leader < first && leader !== member && nearObstacle[leader] &&
            !clearLine(ordered[leader], ordered[member], blockedRows)) first = leader;
      }
      if (first === ordered.length) return schools;
      return chooseSchools(world, ordered, neighborhood(), nearObstacle, false, undefined, { schools, first });
    }
    return chooseSchools(world, ordered, neighborhood(), nearObstacle, breeding, onGroup);
  }
  const schoolOpen = now % 60000 < 18000;
  let school, assignments;
  function schoolMap() {
    if (school) return school;
    school = new Map();
    if (schoolOpen) assignSchools((leader, companions) => {
      const motion = leaderMotion(leader);
      school.set(leader.id, motion);
      for (const member of companions) school.set(member.id, motion);
    });
    return school;
  }
  // Public callers retain a snapshot. The simulation resolves the leader's
  // motion only when a fish actually follows that school.
  if (!sharedLayout) schoolMap();
  function schoolFor(p) {
    if (school) return school.get(p.id);
    if (!schoolOpen) return;
    const leader = (assignments ??= assignSchools())[p.slot];
    if (leader) return leaderMotion(ordered[leader - 1]);
  }
  let familiarFish;
  function knowsFish(id) {
    if (!familiarFish) {
      const bonds = world.data.life.bonds;
      familiarFish = world.readFamiliarFish?.() ?? familiarFishIds(
        world.familiarBondKeys?.() ?? Object.keys(bonds).filter(key => bonds[key]?.seconds >= LIFE.familiar));
    }
    return familiarFish.has(id);
  }
  const memories = new Map();
  for (const [id, home] of Object.entries(world.data.life?.haunts || {})) {
    const p = points.get(id); if (!p) continue;
    const sceneExists = nearScenery && world.data.ops[home.scene]?.kind === 'scene';
    let spot, closestDistance = 7;
    if (sceneExists) for (const q of nearScenery(p, 7)) {
      if (q.id !== home.scene) continue;
      const separation = distance(p, q);
      if (separation <= closestDistance && (!spot || separation < closestDistance || (q.x - spot.x || q.y - spot.y) < 0)) {
        spot = q;
        closestDistance = separation;
      }
    }
    const exists = !!sceneExists && nearScenery(home, 7).some(q => q.id === home.scene && distance(home, q) <= 7);
    memories.set(id, { near: distance(p, home) <= 7, exists, spot });
  }
  function visibleFrom(p, q) {
    return distance(p, q) <= 12 && (!nearObstacle[p.slot] || clearLine(p, q, blockedRows));
  }
  function visiblePair(a, b) {
    const p = points.get(a), q = points.get(b);
    return p && q && (visibleFrom(p, q) || visibleFrom(q, p));
  }
  function orderEncounters(encounters) {
    const ordered = [];
    for (const story of encounters) {
      let first = points.get(story.a), partner = points.get(story.b);
      if (first.order > partner.order) [first, partner] = [partner, first];
      if (!visibleFrom(first, partner)) [first, partner] = [partner, first];
      ordered.push({ story, first: first.order, distance: distance(first, partner), partner: partner.slot });
    }
    return ordered.sort((a, b) => a.first - b.first || a.distance - b.distance || a.partner - b.partner);
  }
  function clearPreparedPairs(pairs) {
    for (let i = 0; i < pairs.length; i += 3) {
      const a = pairs[i], b = pairs[i + 1];
      if (nearObstacle[a.slot] && nearObstacle[b.slot] && !visibleFrom(a, b) && !visibleFrom(b, a)) return false;
    }
    return true;
  }
  function visiblePreparedPairs() {
    const pairs = prepared?.pairs;
    // A blocked pair may make room for a later one beyond the cached limit.
    return pairs && (!nearObstacle.includes(1) || clearPreparedPairs(pairs)) ? pairs : undefined;
  }
  function visitBonds(visit) {
    const pairs = visiblePreparedPairs();
    if (pairs) visitPreparedPairs(pairs, visit);
    else visitNeighborPairs(ordered, neighborhood(), nearObstacle, (a, b) => visit(a.id, b.id, bondKey(geometry, a, b)));
  }
  const preparedBonds = spans => prepared?.tick === now && prepared.bonds?.spans === spans && visiblePreparedPairs() ? prepared.bonds : undefined;
  function packedAvoidance(usesLayoutOrder = false) {
    const event = context.event;
    if (!sharedLayout || event?.kind === 'meeting' || event?.kind === 'parade' || hasActiveBreeding(world.data)) return;
    const packed = neighborhood().packedCrowd();
    if (!packed) return;
    const { result, escapeDirections } = packed;
    // Every member of the native movement order has the same slot here when
    // no body was dropped and no swimmer needs line-of-sight checks.
    if (usesLayoutOrder && ordered.length === layout.ordered.length && !nearObstacle.includes(1)) {
      return (id, fish, rank) => {
        if (fish.id !== id || now - fish.lastFed >= CONFIG.hunger) return;
        return escapeHeadings[escapeDirections[rank]];
      };
    }
    return (id, fish, rank) => {
      if (fish.id !== id || now - fish.lastFed >= CONFIG.hunger) return;
      const ranked = ordered[rank];
      const point = ranked?.id === id ? ranked : points.get(id);
      if (!point) return;
      const heading = escapeHeadings[escapeDirections[point.slot]];
      if (heading !== undefined && (!nearObstacle[point.slot] || clearLine(point, ordered[result[point.slot]], blockedRows))) return heading;
    };
  }
  const context = { points, neighbors, visitBonds, preparedBonds, visiblePair, orderEncounters, orderedPairs: geometry.orderedPairs, crowdedNeighbor, scenes, memories, schoolFor,
    knowsFish: sharedLayout && knowsFish, closestNeighbor: sharedLayout && closestNeighbor, packedAvoidance,
    get school() { return schoolMap(); }, weather: weatherAt(world.data, now), event: activeEvent(world.data, now) };
  return context;
}
export function updateLife(world, now, context) {
  const life = state(world, now), elapsed = now - life.at;
  if (elapsed < 1000 && elapsed >= 0) return;
  return withStoryBatch(world, record => observeLife(world, now, context, life, elapsed, record));
}
function bondObserver(now, previousAt, dt, spans) {
  const encounters = new Map();
  function near(a, b, key, old) {
    if (spans && old) {
      const seconds = old.seconds + (previousAt - old.at) / 1000;
      if (seconds < LIFE.familiar && seconds + 1 >= LIFE.familiar) encounters.set(key, { kind: 'friend', a, b });
      // Legacy counters can have arbitrary precision. Preserve the rounding of
      // one addition per observation until both counters reach an integer.
      if (!Number.isInteger(old.seconds) || !Number.isInteger(old.run)) return advanceBond(old, now);
      return spans.retain(old);
    }
    const previousSeconds = old?.seconds || 0, seconds = Math.min(3600, previousSeconds + dt);
    if (previousSeconds < LIFE.familiar && seconds >= LIFE.familiar) encounters.set(key, { kind: 'friend', a, b });
    if (dt > 0 && old?.seconds >= LIFE.familiar && now - old.lastNear >= LIFE.reunion) encounters.set(key, { kind: 'reunion', a, b });
    return { a, b, seconds, at: now, lastNear: now, run: old && now - old.lastNear <= 2500 ? Math.min(120, old.run + dt) : 0 };
  }
  return { encounters, near };
}

function observeOrderedBonds(visit, previous, now, previousAt, dt, spans) {
  const { encounters, near } = bondObserver(now, previousAt, dt, spans);
  const active = Object.create(null), head = [];
  visit((a, b, key) => {
    active[key] = near(a, b, key, previous[key]);
    head.push(key);
  });
  // Accumulate thousands of arbitrary keys directly in a dictionary, then
  // expose the same ordinary object as the rest of the world data.
  Object.setPrototypeOf(active, Object.prototype);
  const intervals = spans && compareBondIntervals(spans.keys, head, now, active);
  return { active, head, encounters, near, intervals, spans };
}

function observeLife(world, now, context, life, elapsed, record) {
  const dt = elapsed > 0 && elapsed <= 2500 ? Math.min(1, elapsed / 1000) : 0;
  const previousAt = life.at;
  const spans = elapsed === 1000 && context.orderedPairs && world.activeBondSpans?.(previousAt);
  const previous = spans?.table ?? world.readBonds?.() ?? life.bonds;
  const ordered = context.orderedPairs && ((spans && context.preparedBonds?.(spans)) ||
    observeOrderedBonds(context.visitBonds, previous, now, previousAt, dt, spans));
  const { active = {}, head = [], encounters, near, intervals } = ordered || bondObserver(now, previousAt, dt, spans);
  const limit = LIFE.bondLimit;
  let newKeys;
  if (!ordered) {
    newKeys = new Set();
    let cutoff;
    for (const [id, others] of context.neighbors) for (const other of others) {
      const a = id < other.id ? id : other.id, b = id < other.id ? other.id : id;
      const key = a + '|' + b, old = previous[key];
      if (active[key] || !old && cutoff && key.localeCompare(cutoff) > 0) continue;
      active[key] = near(a, b, key, old);
      if (old) continue;
      newKeys.add(key);
      if (newKeys.size === 2 * limit) {
        const keys = [...newKeys].sort((a, b) => a.localeCompare(b));
        for (const key of keys.slice(limit)) delete active[key];
        newKeys = new Set(keys.slice(0, limit));
        cutoff = keys[limit - 1];
      }
    }
  }
  // Active rows are already in their final order when the roster proved its
  // pair-key ranges disjoint. A previous row outside the cap can still cause
  // a reunion or participate in an event before it leaves the retained table.
  const tail = new Map(), inactive = [];
  const full = head.length === limit;
  if (context.orderedPairs) for (const key of intervals ? intervals.removed : Object.keys(previous)) {
    if (!intervals && active[key]) continue;
    const old = previous[key];
    if (full) {
      const seconds = spans ? bondSecondsAt(old, previousAt) : old.seconds;
      // An evicted pair that cannot become familiar has no event or story to record.
      if (old.at < now && seconds + dt < LIFE.familiar) continue;
      if (context.visiblePair(old.a, old.b)) { tail.set(key, near(old.a, old.b, key, old)); continue; }
    }
    if (head.length < limit || old.at >= now) inactive.push([key, spans ? advanceBond(old, previousAt) : old]);
  }
  if (encounters.size && context.orderedPairs) {
    for (const { story: { kind, a, b } } of context.orderEncounters(encounters.values())) record(world, kind, a, now, { other: b });
  } else for (const { kind, a, b } of encounters.values()) record(world, kind, a, now, { other: b });
  for (const [id, spot] of context.scenes) {
    if (distance(context.points.get(id), spot) > 7) continue;
    const old = life.places[id], seconds = Math.min(3600, (old?.scene === spot.id ? old.seconds : 0) + dt);
    life.places[id] = { scene: spot.id, seconds, at: now };
    if ((old?.scene === spot.id ? old.seconds : 0) < LIFE.haunt && seconds >= LIFE.haunt) record(world, 'haunt', id, now, { scene: spot.id });
    life.haunts ||= {};
    if (seconds >= LIFE.haunt && !life.haunts[id]) life.haunts[id] = { scene: spot.id, x: spot.x, y: spot.y, at: now, away: false, visited: false, found: false };
  }
  // A remembered place survives moving/deleting its scenery. Only actual return
  // trips produce stories; sleeping or standing beside a removal does not.
  if (dt > 0) for (const [id, memory] of context.memories || []) {
    const home = life.haunts[id];
    if (!memory.exists && home.displaced === undefined) { home.displaced = now; home.away = !memory.near; home.visited = home.found = false; }
    if (home.displaced === undefined) continue;
    if (!memory.near) home.away = true;
    if (home.away && memory.near && !memory.exists && !home.visited) { record(world, 'revisit', id, now, { scene: home.scene, visit: home.displaced }); home.visited = true; }
    if (memory.exists && memory.spot && !home.found) { record(world, 'rediscover', id, now, { scene: home.scene, visit: home.displaced }); home.found = true; }
    if (memory.spot && !memory.exists && !home.found) { record(world, 'rediscover', id, now, { scene: home.scene, visit: home.displaced }); home.found = true; }
    if (memory.exists) { delete home.displaced; home.away = home.visited = home.found = false; }
    home.at = now; world.dirty = true;
  }
  function* eventBondKeys() {
    const secondsAt = (row, at) => spans ? bondSecondsAt(row, at) : row.seconds;
    for (const key of context.orderedPairs ? head : Object.keys(active)) {
      if (secondsAt(active[key], now) >= LIFE.familiar) yield key;
    }
    for (const key of spans?.keys ?? Object.keys(previous)) {
      if (Object.hasOwn(active, key)) continue;
      const current = tail.get(key);
      if (secondsAt(current ?? previous[key], current ? now : previousAt) >= LIFE.familiar) yield key;
    }
  }
  updateEvents(world, now, context, dt > 0, record, eventBondKeys);
  life.at = now;
  if (context.orderedPairs && !inactive.length) {
    if (world.writeActiveBonds) world.writeActiveBonds(active, head, now, intervals?.patch, ordered?.familiar);
    else life.bonds = active;
  } else {
    if (spans) for (const key of head) active[key] = advanceBond(active[key], now);
    const ranked = context.orderedPairs ? Object.entries(active).concat(inactive) :
      Object.keys(previous).map(key => [key, active[key] || previous[key]]).concat([...newKeys].map(key => [key, active[key]]));
    ranked.sort(([a, x], [b, y]) => y.at - x.at || a.localeCompare(b));
    life.bonds = Object.fromEntries(ranked.slice(0, limit));
  }
  for (const id of Object.keys(life.places)) if (!world.data.fishes[id] || !world.data.scenes[life.places[id].scene]) delete life.places[id];
  life.haunts = trim(Object.fromEntries(Object.entries(life.haunts || {}).filter(([id]) => world.data.fishes[id])), LIFE.bondLimit);
}
const wandering = new WeakMap();
const directions = Array.from({ length: 9 }, (_, i) => Object.freeze({ dx: i % 3 - 1, dy: Math.floor(i / 3) - 1 }));
const escapeHeadings = directions.map(swimHeading);
export function wanderDirection(prefix, phaseText) {
  return directions[hash(phaseText, prefix) % directions.length];
}
export function swimPattern(fish, now) {
  const phase = Math.floor((now - fish.created) / LIFE.wanderPeriod);
  let pattern = wandering.get(fish);
  if (!pattern || pattern.id !== fish.id) {
    pattern = { id: fish.id, prefix: hash(fish.id + ':'), trait: personality(fish.id) };
    wandering.set(fish, pattern);
  }
  if (pattern.phase !== phase) {
    const direction = wanderDirection(pattern.prefix, String(phase));
    pattern.phase = phase;
    pattern.dx = direction.dx;
    pattern.dy = direction.dy;
  }
  return pattern;
}
function writeDirection(direction, dx, dy) {
  if (!direction) return { dx, dy };
  direction.dx = dx;
  direction.dy = dy;
  return direction;
}
export function idleMotion(world, fish, now, context, center, direction) {
  if (now - fish.lastFed >= CONFIG.hunger) {
    const { dx, dy } = swimPattern(fish, now);
    return writeDirection(direction, dx, dy);
  }
  const life = state(world, now);
  const breeding = world.breedingState(fish.id);
  if (!breeding) { const motion = eventMotion(fish.id, now, context); if (motion) return motion; }
  const body = context.points.get(fish.id), point = body || center;
  // Leave water between bodies before following friends or a school. Center
  // distance alone makes larger fish keep trying to swim into each other.
  const crowded = !breeding && context.crowdedNeighbor(body);
  if (crowded) return writeDirection(direction, Math.sign(deltaX(point.x, crowded.x)), Math.sign(point.y - crowded.y));
  const school = body && (context.schoolFor ? context.schoolFor(body) : context.school.get(fish.id)); if (school) return school;
  let neighbors;
  if (followsFamiliar(now) && (!context.knowsFish || context.knowsFish(fish.id))) for (const q of neighbors = context.neighbors.get(fish.id) || []) {
    const pair = fish.id < q.id ? fish.id + '|' + q.id : q.id + '|' + fish.id;
    if (!(life.bonds[pair]?.seconds >= LIFE.familiar)) continue;
    const motion = hash(`companion:${pair}:${Math.floor(now / 12000)}`);
    return writeDirection(direction, motion % 2 ? 1 : -1, [0, 0, -1, 1][Math.floor(motion / 2) % 4]);
  }
  const pattern = swimPattern(fish, now), { trait, phase } = pattern, spot = context.scenes.get(fish.id);
  let { dx, dy } = pattern;
  let closest;
  if ((trait === 'quiet' || trait === 'social') && phase % 3 !== 0) {
    if (neighbors) closest = neighbors[0];
    else if (context.closestNeighbor) closest = context.closestNeighbor(body);
    else closest = context.neighbors.get(fish.id)?.[0];
  }
  if (trait === 'quiet') {
    if (closest) { dx = -Math.sign(deltaX(closest.x, point.x)); dy = -Math.sign(closest.y - point.y); }
    else if (phase % 3 === 0) dx = dy = 0;
  }
  if (trait === 'social' && closest) {
    const q = closest, x = deltaX(q.x, point.x), y = q.y - point.y;
    const gap = Math.max(Math.abs(x) - (point.halfWidth || 0) - (q.halfWidth || 0), Math.abs(y) - (point.halfHeight || 0) - (q.halfHeight || 0));
    if (gap > 4) { dx = Math.sign(x); dy = Math.sign(y); }
  }
  if (trait === 'deep' && phase % 3 !== 0) dy = Math.sign(world.floorAt(point.x) - 10 - point.y);
  if (trait === 'curious' && spot && phase % 3 !== 0) { const near = distance(point, spot) <= 5; dx = near ? [1, 0, -1, 0][phase % 4] : Math.sign(deltaX(spot.x, point.x)); dy = near ? [0, 1, 0, -1][phase % 4] : Math.sign(spot.y - point.y); }
  const place = life.places[fish.id];
  if (place?.seconds >= LIFE.haunt && spot?.id === place.scene && phase % 4 === 1 && distance(point, spot) > 5) { dx = Math.sign(deltaX(spot.x, point.x)); dy = Math.sign(spot.y - point.y); }
  if (place?.seconds >= LIFE.haunt && spot?.id === place.scene && phase % 4 === 0 && distance(point, spot) <= 6) dx = dy = 0;
  const home = life.haunts?.[fish.id];
  if (home?.displaced !== undefined && !home.visited && phase % 8 < 2) { dx = Math.sign(deltaX(home.x, point.x)); dy = Math.sign(home.y - point.y); }
  if (context.weather.type === 'current' && phase % 3 === 0) dx = context.weather.direction;
  if (context.weather.type === 'light' && phase % 3 === 0) dy = Math.sign(lightDepth(context.weather) - point.y);
  return writeDirection(direction, dx, dy);
}
export function* openPlanktonCells(world, weather, fish, occupied) {
  if (weather.type !== 'plankton') return;
  for (let index = 0; index < 10; index++) {
    const initial = planktonCell(weather.seed, weather.slot, index);
    if (!world.data.chars[initial.id] && world.waterAt(initial.x, initial.y) &&
        !fish.has(initial.x, initial.y) && !occupied.has(worldKey(initial.x, initial.y))) yield [index, initial];
  }
}
export function spawnPlankton(world, now) {
  const life = state(world, now), weather = weatherAt(world.data, now);
  if (weather.type !== 'plankton' || (life.bloomThrough[weather.seed] ?? -1) >= weather.slot) return;
  life.bloomThrough[weather.seed] = weather.slot;
  const fish = world.movementGrid(world.fishGroups()), occupied = world.sceneryMap();
  for (const cell of world.charValues('food', 'seaweed')) occupied.set(worldKey(cell.x, cell.y), cell);
  for (const [index, initial] of openPlanktonCells(world, weather, fish, occupied)) {
    world.data.chars[initial.id] = { ...initial, created: initial.born, payer: '', kind: 'food', entity: '', fall: 0, path: [], plankton: { seed: weather.seed, slot: weather.slot, index } }; world.dirty = true;
  }
}
export function validateLife(life, sources, now = Date.now() + 60000) {
  if (life === undefined) return true;
  const map = (m, max) => {
    if (!m || typeof m !== 'object' || Array.isArray(m)) return;
    const keys = Object.keys(m);
    if (keys.length <= max) return keys;
  };
  const time = n => Number.isFinite(n) && n >= 0 && n <= now;
  if (!life || !time(life.at)) return false;
  const bonds = map(life.bonds, LIFE.bondLimit);
  if (!bonds || !map(life.places, 100000) || !map(life.stories, LIFE.storyLimit) || !map(life.bloomThrough, 100000)) return false;
  let legacyOrigins;
  const fish = id => {
    if (legacyOrigins) return legacyOrigins.has(id);
    const op = sources.ops[id];
    if (op?.kind === 'fish' && op.id === id && Object.hasOwn(sources.ops, id)) return true;
    if (typeof id === 'string' && id.startsWith('born:')) {
      const key = id.slice(5), birth = sources.breeding?.[key];
      if (birth?.status === 'born' && birth.baby.id === id && Object.hasOwn(sources.breeding, key)) return true;
    }
    // Older dictionaries can store an origin under a different key. Resolve
    // by its signed record ID once, preserving the original validation rule.
    legacyOrigins = new Set();
    for (const op of Object.values(sources.ops)) if (op.kind === 'fish') legacyOrigins.add(op.id);
    for (const r of Object.values(sources.breeding || {})) if (r.status === 'born') legacyOrigins.add(r.baby.id);
    return legacyOrigins.has(id);
  };
  for (const key of bonds) {
    const r = life.bonds[key];
    if (!r || r.a >= r.b || !fish(r.a) || !fish(r.b) || !time(r.at) || !time(r.lastNear) || r.lastNear > r.at ||
        !Number.isFinite(r.seconds) || r.seconds < 0 || r.seconds > 3600 || !Number.isFinite(r.run) || r.run < 0 || r.run > 120) return false;
    if (typeof r.a === 'string' && typeof r.b === 'string') {
      if (key.length !== r.a.length + r.b.length + 1 || key.charCodeAt(r.a.length) !== 124 ||
          !key.startsWith(r.a) || !key.endsWith(r.b)) return false;
    } else if (key !== pairKey(r.a, r.b)) return false;
  }
  for (const [id, r] of Object.entries(life.places)) if (!r || !fish(id) || sources.ops[r.scene]?.kind !== 'scene' || !time(r.at) || !Number.isFinite(r.seconds) || r.seconds < 0 || r.seconds > 3600) return false;
  if (life.haunts !== undefined && !map(life.haunts, LIFE.bondLimit)) return false;
  for (const [id, r] of Object.entries(life.haunts || {})) if (!r || !fish(id) || sources.ops[r.scene]?.kind !== 'scene' || !Number.isFinite(r.x) || r.x < 0 || r.x >= 1000 || !Number.isFinite(r.y) || r.y < 0 || r.y > 101 || !time(r.at) || (r.displaced !== undefined && (!time(r.displaced) || r.displaced > r.at)) || ['away', 'visited', 'found'].some(k => typeof r[k] !== 'boolean')) return false;
  for (const [id, r] of Object.entries(life.stories)) if (!r || id !== r.id || !KINDS.has(r.kind) || !fish(r.fish) || (r.other && !fish(r.other)) || (r.parents && (!Array.isArray(r.parents) || r.parents.length !== 2 || !r.parents.every(fish))) || (r.scene && sources.ops[r.scene]?.kind !== 'scene') || (['revisit', 'rediscover'].includes(r.kind) && (!r.scene || !time(r.visit) || r.visit > r.at)) || !time(r.at)) return false;
  for (const [seed, slot] of Object.entries(life.bloomThrough)) if (sources.roots[seed] === undefined || !Number.isInteger(slot) || slot < 0 || slot > Math.floor(now / LIFE.weatherPeriod)) return false;
  if (life.events !== undefined && !map(life.events, EVENTS.limit) || life.eventThrough !== undefined && !map(life.eventThrough, 100000)) return false;
  for (const [id, event] of Object.entries(life.events || {})) if (id !== event?.id || !validEvent(event, sources.roots, fish, now, sources.chars)) return false;
  for (const [seed, slot] of Object.entries(life.eventThrough || {})) if (!Object.hasOwn(sources.roots, seed) || !Number.isInteger(slot) || slot < 0 || slot > Math.floor(now / EVENTS.period)) return false;
  for (const story of Object.values(life.stories)) if (story.kind === 'ambient') {
    const schedule = eventSchedule(sources.roots, story.eventSeed, story.eventSlot);
    if (!schedule || story.event !== schedule.id || story.at < schedule.started || story.at >= schedule.started + EVENTS.opening) return false;
  }
  for (const r of Object.values(life.stories)) if (['captured', 'cthulhuDepart', 'atomicSurvivor', 'shipMeal'].includes(r.kind) && !validLegendStory(r, sources.roots)) return false;
  return true;
}
export function mergeBonds(left, right) {
  const ids = Object.keys(right), limit = LIFE.bondLimit;
  const time = id => Math.max(left[id]?.at ?? -Infinity, right[id]?.at ?? -Infinity);
  let priorAt = Infinity, priorId, ordered = ids.length <= limit;
  for (const id of ids) {
    const at = time(id);
    if (at > priorAt || at === priorAt && priorId !== undefined && priorId.localeCompare(id) >= 0) { ordered = false; break; }
    priorAt = at; priorId = id;
  }
  // The joined timestamp is independent of which record wins a tie. A sorted
  // received table already gives the entire top K if no local-only row enters
  // it. A collation tie must preserve the original left-first insertion order.
  if (ordered) for (const id in left) {
    if (right[id]) continue;
    const at = left[id].at;
    if (ids.length < limit || at > priorAt || at === priorAt && id.localeCompare(priorId) <= 0) { ordered = false; break; }
  }
  let kept = ids;
  if (!ordered) {
    kept = Object.keys(left);
    for (const id of ids) if (!left[id]) kept.push(id);
    kept.sort((a, b) => time(b) - time(a) || a.localeCompare(b));
    if (kept.length > limit) kept.length = limit;
  }
  const table = {};
  for (const id of kept) {
    const x = left[id], y = right[id], fresh = !x ? y : !y ? x : x.at === y.at ? choose(x, y) : x.at > y.at ? x : y;
    table[id] = { ...fresh, seconds: Math.max(x?.seconds || 0, y?.seconds || 0) };
  }
  return table;
}
export function mergeLife(left, right, data) {
  const a = left || newLife(data.tick), b = right || newLife(data.tick), result = newLife(Math.max(a.at, b.at));
  result.bonds = mergeBonds(a.bonds, b.bonds);
  for (const id of new Set([...Object.keys(a.places), ...Object.keys(b.places)])) {
    const x = a.places[id], y = b.places[id], fresh = !x ? y : !y ? x : x.at === y.at ? choose(x, y) : x.at > y.at ? x : y;
    result.places[id] = { ...fresh, seconds: x?.scene === y?.scene ? Math.max(x?.seconds || 0, y?.seconds || 0) : fresh.seconds };
  }
  for (const [id, r] of Object.entries(result.places)) if (!data.fishes[id] || !data.scenes[r.scene]) delete result.places[id];
  for (const id of new Set([...Object.keys(a.haunts || {}), ...Object.keys(b.haunts || {})])) {
    const x = a.haunts?.[id], y = b.haunts?.[id];
    if (data.fishes[id]) result.haunts[id] = { ...(!x ? y : !y ? x : x.at === y.at ? choose(x, y) : x.at > y.at ? x : y) };
  }
  result.haunts = trim(result.haunts, LIFE.bondLimit);
  for (const id of new Set([...Object.keys(a.stories), ...Object.keys(b.stories)])) result.stories[id] = choose(a.stories[id], b.stories[id]);
  result.stories = trim(result.stories, LIFE.storyLimit);
  for (const seed of new Set([...Object.keys(a.bloomThrough), ...Object.keys(b.bloomThrough)])) result.bloomThrough[seed] = Math.max(a.bloomThrough[seed] ?? -1, b.bloomThrough[seed] ?? -1);
  for (const id of new Set([...Object.keys(a.events || {}), ...Object.keys(b.events || {})])) result.events[id] = { ...choose(a.events?.[id], b.events?.[id]) };
  result.events = trim(result.events, EVENTS.limit);
  for (const seed of new Set([...Object.keys(a.eventThrough || {}), ...Object.keys(b.eventThrough || {})])) result.eventThrough[seed] = Math.max(a.eventThrough?.[seed] ?? -1, b.eventThrough?.[seed] ?? -1);
  return result;
}
export function fishLifeText(data, id, now = data.tick) {
  const life = data.life, friends = Object.values(life?.bonds || {}).filter(r => (r.a === id || r.b === id) && r.seconds >= LIFE.familiar && data.fishes[r.a === id ? r.b : r.a]);
  const near = friends.find(r => now - r.lastNear <= 2500), place = life?.places[id];
  return { habit: personalityText(id), friend: near && now % 180000 < 45000 ? (near.a === id ? near.b : near.a) : null, company: friends.length ? `已经认识 ${friends.length} 条熟鱼${near ? '，熟鱼就在附近' : ''}` : '正慢慢认识这片海', haunt: place?.seconds >= LIFE.haunt && data.scenes[place.scene] ? '常在那处造景附近停留' : '' };
}
export function storiesFor(data, catalog, actor) {
  return Object.values(data.life?.stories || {}).filter(r => catalog.get(r.fish)?.actor === actor || catalog.get(r.other)?.actor === actor || r.parents?.some(id => catalog.get(id)?.actor === actor)).sort((a, b) => b.at - a.at || a.id.localeCompare(b.id));
}
export function storyText(story, name) {
  const fish = `「${name(story.fish)}」`, other = story.other ? `「${name(story.other)}」` : '';
  if (story.kind === 'depressed') return `${fish}因拥挤而抑郁了，每小时会消散一块鱼元，吃到「乐」字鱼食就能康复`;
  if (story.kind === 'recovered') return `${fish}吃到了「乐」，从抑郁中康复了`;
  if (story.kind === 'depart' && story.cause) return `${fish}${{ depression: '未能及时吃到「乐」，因抑郁离世', predator: '被食肉鱼捕食了', magma: '碰到了炽热的岩浆' }[story.cause] || '的鱼生结束了'}，记忆还在鱼谱里`;
  if (story.kind === 'captured') return `${fish}被克苏鲁的触须缠住`;
  if (story.kind === 'cthulhuDepart') return `${fish}随克苏鲁沉回了深海`;
  if (story.kind === 'atomicSurvivor') return `${fish} · 哥斯拉原子吐息幸存者`;
  if (story.kind === 'shipMeal') return `${fish} · 吞下过幽灵船上生长的船蛆`;
  if (story.kind === 'ambient') { const schedule = eventSchedule({ [story.eventSeed]: 0 }, story.eventSeed, story.eventSlot); return `${fish}${eventNarration(schedule?.kind)}`; }
  return { arrive: `${fish}开始了自己的鱼生`, meal: `${fish}第一次吃到了鱼食`, grass: `${fish}第一次吃到了草`, friend: `${fish}和${other}成了熟鱼`, reunion: `${fish}又遇见了熟鱼${other}${hash(`greeting:${story.id}`) % 3 === 0 ? '，它们用自己的暗号打了招呼' : ''}`, haunt: `${fish}有了常去的造景`, birth: `${fish}出生了，海里多了一位小邻居`, depart: `${fish}的鱼生结束了，记忆还在鱼谱里`, revisit: `${fish}来看看常去的地方，发现风景换了`, rediscover: `${fish}又认出了那处造景：原来你搬到这里了` }[story.kind];
}
export function returnStory(stories, since) {
  const rank = { birth: 8, depressed: 8, recovered: 7, captured: 7, atomicSurvivor: 7, shipMeal: 6, cthulhuDepart: 6, friend: 6, reunion: 5, rediscover: 5, revisit: 4, grass: 4, haunt: 3, ambient: 3, meal: 2, depart: 1, arrive: 0 };
  return stories.filter(r => r.at > since).sort((a, b) => rank[b.kind] - rank[a.kind] || b.at - a.at || a.id.localeCompare(b.id))[0];
}
