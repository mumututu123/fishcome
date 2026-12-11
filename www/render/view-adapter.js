import { nearX, deltaX, terrainOf, worldKey } from '../geography.js';
import { hash } from '../world-hash.js';
import { bubbleState, bubbleGlyph, BUBBLE_COLOR } from '../bubbles.js';
import { WORLD_WIDTH, WORLD_DEPTH, WORLD_STEP, FOOD_LIFE, EYES, MONUMENT, monumentForDepths } from '../world-constants.js';
import { weatherAt, lightDepth, activeLegend, legendGeometry, echoCells, friendSignalsFrom, predatorCells } from '../ambient-view.js';
import { activeEvent, eventPosition } from '../random-events.js';
import { eventGlyphs } from '../random-event-visuals.js';

export { WORLD_WIDTH, WORLD_DEPTH, EYES, MONUMENT, monumentForDepths } from '../world-constants.js';
const EMPTY = Object.freeze([]);
const values = rows => Array.isArray(rows) ? rows : Object.values(rows ?? {});
const setOf = ids => ids instanceof Set ? ids : new Set(ids ?? []);
const combineConsumables = (food, seaweed) => [
  ...(food ?? EMPTY).map(cell => ({ ...cell, kind: 'food' })),
  ...(seaweed ?? EMPTY).map(cell => ({ ...cell, kind: 'seaweed' })),
];

export function createLiveTargetValidator(worldData, getNow = () => Date.now()) {
  return target => {
    switch (target.kind) {
      case 'fish': {
        const c = worldData.chars?.[target.cell];
        return c?.kind === 'fish' && c.entity === target.id && Boolean(worldData.fishes?.[target.id]);
      }
      case 'scene': {
        const c = worldData.chars?.[target.cell];
        return c?.kind === 'scene' && c.entity === target.id && Boolean(worldData.scenes?.[target.id]);
      }
      case 'ecosystem':
        switch (target.id) {
          case 'predator': return Object.keys(worldData.population?.predators ?? {}).length > 0;
          case 'rock': return Object.keys(worldData.rocks ?? {}).length > 0;
          case 'volcano': {
            const e = worldData.population?.eruption;
            return Boolean(e && (getNow() < e.at + 30000 || Object.keys(e.particles ?? {}).length > 0));
          }
          default: return false;
        }
      case 'legend': return activeLegend(worldData, getNow())?.id === target.id;
      case 'event': return activeEvent(worldData, getNow())?.id === target.id;
      default: return false;
    }
  };
}

export function swimPose(out, fish, direction, progress) {
  const dx = direction % 3 - 1, dy = Math.floor(direction / 3) - 1;
  const along = Math.max(0, Math.min(1, progress)) * (Math.abs(dx) + Math.abs(dy));
  out.x = fish.x - dx * (1 - Math.min(1, along));
  out.y = fish.y - dy * (1 - Math.max(0, along - Math.abs(dx)));
  out.facing = fish.facing;
  return out;
}

export function observationCamera(fish, body, camera, rect, width, height, size) {
  const x = (rect.left + rect.right) / 2, y = (rect.top + rect.bottom) / 2;
  return { x: nearX(fish.x + fish.facing * (body.minX + body.maxX) / 2, camera.x) + (width / 2 - x) / size,
    y: fish.y + (body.minY + body.maxY) / 2 + (height / 2 - y) / size };
}

export function cellPosition(fish, cell) {
  return { x: fish.x + fish.facing * cell.x, y: fish.y + cell.y };
}

const DEFAULT_TERRAIN = Object.freeze(Array(WORLD_WIDTH).fill(WORLD_DEPTH));

/**
 * ViewSnapshot: CSS pixel dimensions/camera, physical DPR, world coordinates
 * for static cells, fish-local cells under a (possibly interpolated) pose.
 * Legend/event/predator glyphs and animated bubbles are extracted by the
 * producer; no simulation objects, methods or indexes are required here.
 */
export function normalizeViewSnapshot(snapshot = {}) {
  return {
    ...snapshot,
    mode: snapshot.mode === '3d' ? '3d' : '2d', reducedMotion: Boolean(snapshot.reducedMotion),
    worldWidth: snapshot.worldWidth ?? WORLD_WIDTH, worldDepth: snapshot.worldDepth ?? WORLD_DEPTH,
    stepMs: snapshot.stepMs ?? WORLD_STEP, foodLifeMs: snapshot.foodLifeMs ?? FOOD_LIFE,
    tick: snapshot.tick ?? 0, now: snapshot.now ?? snapshot.tick ?? 0,
    camera: snapshot.camera ?? { x: 380, y: 23 }, scale: snapshot.scale ?? 1, cell: snapshot.cell ?? 18,
    width: snapshot.width ?? 0, height: snapshot.height ?? 0, dpr: snapshot.dpr ?? 1,
    terrainDepths: snapshot.terrainDepths ?? DEFAULT_TERRAIN,
    monument: snapshot.monument === undefined ? MONUMENT : snapshot.monument,
    selected: snapshot.selected ?? null, selectedCell: snapshot.selectedCell ?? null,
    observedFish: snapshot.observedFish ?? null, preview: snapshot.preview ?? null,
    weather: snapshot.weather ?? null, legend: snapshot.legend ?? null, event: snapshot.event ?? null,
    eruption: snapshot.eruption ?? null, predators: snapshot.predators ?? EMPTY,
    rocks: snapshot.rocks ?? EMPTY, bubbles: snapshot.bubbles ?? EMPTY,
    sceneCells: snapshot.sceneCells ?? EMPTY, fishes: snapshot.fishes ?? EMPTY,
    foodCells: snapshot.foodCells ?? EMPTY, seaweedCells: snapshot.seaweedCells ?? EMPTY,
    consumables: snapshot.consumables ?? combineConsumables(snapshot.foodCells, snapshot.seaweedCells),
    echoIds: setOf(snapshot.echoIds), sickFishIds: setOf(snapshot.sickFishIds),
    friendSignals: snapshot.friendSignals ?? EMPTY,
  };
}

function weedAppearance(cell, ecology, now, stepMs) {
  const ordinary = cell.created + 72 * 3600000 + hash(`weed-life:${cell.id}`) % (48 * 3600000 + 1);
  const activated = cell.ecoGraceAt ?? (ecology?.legacy && cell.created < ecology.activated ? ecology.activated : undefined);
  const grace = Number.isFinite(activated) ? activated + 24 * 3600000 + hash(`weed-grace:${cell.id}`) % (24 * 3600000 + 1) : 0;
  const alpha = Number.isFinite(ordinary) ? Math.max(.25, Math.min(1, .25 + (Math.max(ordinary, grace) - now) / (12 * 3600000) * .75)) : 1;
  const progress = Math.max(0, Math.min(1, (now - (cell.swayAt || 0)) / stepMs));
  return { ...cell, x: Number.isFinite(cell.swayFromX) ? cell.swayFromX + deltaX(cell.x, cell.swayFromX) * progress : cell.x, alpha };
}

function extractPredators(population) {
  return values(population?.predators).flatMap(p => predatorCells(p).map(c => ({ ...c, glow: c.ch === '鲨' })));
}

function staticView(worldData, characters) {
  const sceneCells = [], fishRuns = [], foodCells = [], seaweedCells = [], consumables = [];
  const sceneryKeys = new Set();
  const fishGlyphPalette = [], styles = new Map();
  let lastRun;
  // Preserve character-table paint order, including disjoint runs for a fish.
  for (const cell of characters) {
    if (cell.kind === 'fish') {
      const id = cell.entity, fish = worldData.fishes?.[id];
      if (!fish) continue;
      if (lastRun?.id !== id) {
        lastRun = { id, x: fish.x, y: fish.y, facing: fish.facing, cx: fish.cx ?? 0, cy: fish.cy ?? 0, cells: [], glyphIndices: [],
          bounds: { minX: cell.x, maxX: cell.x, minY: cell.y, maxY: cell.y } };
        fishRuns.push(lastRun);
      }
      lastRun.cells.push(cell);
      // Intern appearance once per revision, rather than hashing the same
      // color/character pair for every visible fish cell on every frame.
      let index = -1;
      if (cell.ch && cell.ch !== ' ') {
        const color = cell.color ?? '#ffffff';
        let byChar = styles.get(color);
        if (!byChar) styles.set(color, byChar = new Map());
        index = byChar.get(cell.ch);
        if (index === undefined) {
          index = fishGlyphPalette.length;
          fishGlyphPalette.push({ ch: cell.ch, color, glow: EYES.has(cell.ch) });
          byChar.set(cell.ch, index);
        }
      }
      lastRun.glyphIndices.push(index);
      const b = lastRun.bounds;
      b.minX = Math.min(b.minX, cell.x); b.maxX = Math.max(b.maxX, cell.x);
      b.minY = Math.min(b.minY, cell.y); b.maxY = Math.max(b.maxY, cell.y);
    } else if (cell.kind === 'scene') {
      const scene = worldData.scenes?.[cell.entity];
      if (scene) {
        const placed = { ...cell, x: scene.x + cell.x, y: scene.y + cell.y };
        sceneCells.push(placed);
        sceneryKeys.add(worldKey(placed.x, placed.y));
      }
    } else if (cell.kind === 'food') {
      foodCells.push(cell); consumables.push(cell);
    } else if (cell.kind === 'seaweed') {
      seaweedCells.push(cell); consumables.push(cell);
    }
  }
  const rocks = values(worldData.rocks);
  for (const rock of rocks) sceneryKeys.add(worldKey(rock.x, rock.y));
  return { fishRuns, sceneCells, foodCells, seaweedCells, consumables, rocks, sceneryKeys,
    fishGlyphPalette, echoIds: echoCells(worldData, characters) };
}

function interpolateRuns(runs, swims, progress) {
  if (!swims || progress >= 1) return runs;
  if (Array.isArray(swims)) {
    const byFish = new Map();
    swims.forEach((ids, direction) => { if (ids) for (const id of ids) byFish.set(id, direction); });
    swims = byFish;
  }
  return runs.map(run => {
    const direction = swims instanceof Map ? swims.get(run.id) : swims[run.id];
    return direction === undefined ? run : swimPose({ ...run }, run, direction, progress);
  });
}

function sceneryForLegend(baseKeys, predators) {
  const keys = new Set();
  for (const c of predators) keys.add(worldKey(c.x, c.y));
  return { has: key => baseKeys.has(key) || keys.has(key) };
}

function buildSnapshot(worldData, viewState, extras, statics) {
  const state = { ...viewState };
  for (const key in extras) if (key !== 'revision' && extras[key] !== undefined) state[key] = extras[key];
  const field = (name, compute) => state[name] !== undefined ? state[name] : compute();
  const tick = field('tick', () => worldData.tick ?? 0), now = field('now', () => tick);
  const stepMs = field('stepMs', () => WORLD_STEP);
  const terrainDepths = field('terrainDepths', () => worldData.terrainDepths ?? terrainOf(worldData).depths);
  const monument = field('monument', () => worldData.monument ?? monumentForDepths(terrainDepths));
  const population = worldData.population;
  const livePredators = extractPredators(population);
  const predators = extras.predators ?? extras.predatorCells ?? viewState.predators ?? livePredators;
  const fishes = field('fishes', () => interpolateRuns(statics.fishRuns, state.swims, state.swimProgress ?? 1));
  const sceneCells = field('sceneCells', () => statics.sceneCells);
  const foodCells = field('foodCells', () => statics.foodCells);
  const seaweedCells = field('seaweedCells', () => statics.seaweedCells.map(cell => weedAppearance(cell, worldData.ecology, now, stepMs)));
  const consumables = field('consumables', () => {
    if (foodCells !== statics.foodCells || state.seaweedCells !== undefined) return combineConsumables(foodCells, seaweedCells);
    if (!seaweedCells.length) return statics.consumables;
    let weed = 0;
    return statics.consumables.map(cell => cell.kind === 'seaweed' ? seaweedCells[weed++] : cell);
  });
  const weather = field('weather', () => weatherAt(worldData, now));
  let legend = field('legend', () => {
    const live = activeLegend(worldData, now);
    return live && { ...live, cells: legendGeometry(worldData, live, now, sceneryForLegend(statics.sceneryKeys, livePredators)) };
  });
  if (state.legend !== null && extras.legendCells) legend = { ...legend, cells: extras.legendCells };
  let event = field('event', () => {
    const live = activeEvent(worldData, now);
    if (!live) return null;
    // A meeting or parade only needs its participating fish, not the whole character table.
    const participants = new Set(live.fishes);
    const bodies = participants.size ? statics.fishRuns.flatMap(run => participants.has(run.id) ? run.cells : EMPTY) : EMPTY;
    return { ...live, glyphs: eventGlyphs(worldData, live, now, bodies), position: eventPosition(live, now) };
  });
  if (state.event !== null && extras.eventGlyphs) event = { ...event, glyphs: extras.eventGlyphs };
  const bubbles = field('bubbles', () => values(worldData.bubbles).flatMap(bubble => {
    const appearance = bubbleState(bubble, now);
    return appearance ? [{ ...appearance, ch: bubbleGlyph(bubble), color: BUBBLE_COLOR }] : [];
  }));
  // Producer-only controls are not part of the output snapshot.
  const { cache, characters, swims, swimProgress, legendCells, eventGlyphs: glyphs, predatorCells, illnessIds, getNow, validateTarget, ...fields } = state;
  return normalizeViewSnapshot({
    ...fields, tick, now, stepMs, terrainDepths, monument, sceneCells, fishes,
    terrainSeed: state.terrainSeed ?? worldData.terrain?.seed, terrainCreatedAt: state.terrainCreatedAt ?? worldData.terrain?.createdAt,
    foodCells, seaweedCells, consumables,
    weather: weather?.type === 'light' && weather.depth === undefined
      ? { ...weather, depth: lightDepth(weather) } : weather,
    legend, event, eruption: field('eruption', () => population?.eruption),
    predators, rocks: field('rocks', () => statics.rocks), bubbles,
    echoIds: field('echoIds', () => statics.echoIds),
    sickFishIds: extras.sickFishIds ?? extras.illnessIds ?? viewState.sickFishIds ?? Object.keys(population?.illnesses ?? {}).filter(id => !population.illnesses[id].curedAt),
    friendSignals: field('friendSignals', () => friendSignalsFrom(worldData, now)),
    fishGlyphPalette: extras.fishes != null || viewState.fishes != null ? undefined : statics.fishGlyphPalette,
  });
}

const poseVersions = new WeakMap();
export function fishPoseVersion(runs, palette) {
  const version = poseVersions.get(runs);
  return version?.palette === palette ? version : undefined;
}

/** Reuse static world structures only with an explicit revision; callers must bump it on every world change. */
export class ViewSnapshotCache {
  invalidate() { this.world = this.revision = this.characters = this.statics = undefined; }

  refreshPoses(worldData) {
    if (this.world !== worldData || !this.statics) return;
    poseVersions.set(this.statics.fishRuns, { palette: this.statics.fishGlyphPalette });
    for (const run of this.statics.fishRuns) {
      const fish = worldData.fishes[run.id];
      if (!fish) continue;
      run.x = fish.x; run.y = fish.y; run.facing = fish.facing;
    }
    this.statics.echoIds = echoCells(worldData, values(this.characters));
  }

  extract(worldData, viewState = {}, extras = {}) {
    const revision = extras.revision !== undefined ? extras.revision : viewState.revision;
    const characters = extras.characters ?? viewState.characters ?? worldData.chars;
    if (revision == null || !this.statics || this.world !== worldData || this.revision !== revision || this.characters !== characters) {
      this.statics = staticView(worldData, values(characters));
      if (revision != null) poseVersions.set(this.statics.fishRuns, { palette: this.statics.fishGlyphPalette });
      this.world = worldData; this.revision = revision; this.characters = characters;
    }
    return buildSnapshot(worldData, viewState, extras, this.statics);
  }
}

export function extractViewSnapshot(worldData, viewState = {}, extras = {}) {
  if (extras.cache) return extras.cache.extract(worldData, viewState, extras);
  return buildSnapshot(worldData, viewState, extras, staticView(worldData, values(extras.characters ?? viewState.characters ?? worldData.chars)));
}

export const adaptWorldToViewSnapshot = extractViewSnapshot;
