import { hash } from './world-hash.js';
import { wrapX, deltaX, worldKey, makeTerrain } from './geography.js';
import { modelCells, legendaryModel, atomicPhase } from './legendary-models.js';
import { CHAT_FLOOR } from './chat.js';

export const predatorCells = p => [[0, 0, '鲨'], [1, 0, '食'], [2, 0, '肉'], [3, 0, '鱼'], [1, -1, '鳍'], [1, 1, '鳍']]
  .map(([x, y, ch]) => ({ x: wrapX(p.x - p.facing * x), y: p.y + y, ch, color: '#d9ab86' }));

export const WEATHER_PERIOD = 180000, WEATHER_DURATION = 55000;
export const FRIEND_FAMILIAR = 45;
export const pairKey = (a, b) => [a, b].sort().join('|');
export const lightDepth = weather => 18 + hash(`light:${weather.seed}:${weather.slot}`) % 22;
export function weatherAt(data, now = data.tick) {
  const seed = data.terrain?.seed || Object.keys(data.roots ?? {}).sort()[0], slot = Math.floor(now / WEATHER_PERIOD), started = slot * WEATHER_PERIOD;
  const type = ['calm', 'current', 'light', 'plankton'][hash(`weather:${seed}:${slot}`) % 4], active = now >= started && now < started + WEATHER_DURATION && type !== 'calm' && !(type === 'plankton' && started < data.roots?.[seed]);
  return { seed, slot, started, type: active ? type : 'calm', active, direction: hash(`current:${seed}:${slot}`) % 2 ? 1 : -1, label: active ? { current: '一阵轻轻的水流', light: '光带正在海里漫游', plankton: '浮游食物路过这片海' }[type] : '海里风平浪静' };
}

export const LEGENDS = Object.freeze({ period: 600000, cooldown: 7200000, opening: 2000, warning: 20000, limit: 64 });
const terrains = new Map();
const labels = { cthulhu: '克苏鲁', godzilla: '哥斯拉', ship: '幽灵船' };
export const legendTitle = kind => labels[kind] || '';
function terrain(roots, seed) { const id = `${seed}:${roots[seed]}`; if (!terrains.has(id)) { terrains.set(id, makeTerrain(seed, roots[seed])); if (terrains.size > 64) terrains.delete(terrains.keys().next().value); } return terrains.get(id); }
export function legendSchedule(roots, seed, slot) {
  if (!Object.hasOwn(roots, seed) || !Number.isInteger(slot) || slot < 0 || !Number.isFinite(roots[seed]) || slot * LEGENDS.period < roots[seed]) return null;
  const id = `legend:${seed}:${slot}`, roll = hash(`awakening:${id}`) % 10000;
  const kind = roll < 20 ? 'cthulhu' : roll < 40 ? 'godzilla' : roll < 140 ? 'ship' : null; if (!kind) return null;
  const depths = terrain(roots, seed).depths, deepest = Math.max(...depths), candidates = depths.map((d, x) => d === deepest ? x : -1).filter(x => x >= 0);
  const x = kind === 'ship' ? hash(`route:${id}`) % 1000 : candidates[hash(`rift:${id}`) % candidates.length];
  const started = slot * LEGENDS.period, duration = kind === 'ship' ? 3600000 : 600000;
  return { id, seed, slot, kind, x, floor: depths[x], started, duration, ends: started + duration, direction: (hash(`wind:${id}`) >>> 24) % 2 ? 1 : -1 };
}
export function activeLegend(data, now = data.tick) {
  const candidates = [];
  for (const e of Object.values(data.legends?.events || {})) { if (now < e.at || now >= e.slot * LEGENDS.period + 3600000) continue; const s = legendSchedule(data.roots, e.seed, e.slot); if (s && now < s.ends) candidates.push({ ...e, ...s }); }
  return candidates.sort((a, b) => a.started - b.started || a.id.localeCompare(b.id))[0] || null;
}
export function legendPosition(roots, event, now) {
  const s = legendSchedule(roots, event.seed, event.slot), age = (now - s.started) / 1000;
  const x = wrapX(s.x + (s.kind === 'ship' ? age * .2 * s.direction : s.kind === 'godzilla' ? Math.sin(Math.max(0, age - 20) / 60) * 20 : 0));
  if (s.kind === 'ship') return { x, y: 0 };
  const floor = terrain(roots, s.seed).depths[Math.floor(x)], progress = Math.max(0, Math.min(1, (age - 10) / 10));
  const height = modelCells(s.kind).reduce((h, c) => Math.max(h, -c.y), 0), sinking = Math.max(0, Math.min(1, (age - 570) / 30)) * (height + 2);
  return { x, y: (100 + height) * (1 - progress) + (floor - 1) * progress + sinking };
}
function direction(s, age) { const attack = Math.max(0, atomicPhase(age).attack), value = hash(`breath:${s.id}:${attack}`); return { direction: (value >>> 24) % 2 ? 1 : -1, upward: (value >>> 16) % 2 === 0 }; }
export function legendGeometry(data, event, now, scenery = null) {
  const s = legendSchedule(data.roots, event.seed, event.slot); if (!s || now < event.at || now >= s.ends) return [];
  const age = (now - s.started) / 1000, p = legendPosition(data.roots, event, now), bindings = {};
  const depths = data.terrain?.depths || terrain(data.roots, s.seed).depths;
  if (s.kind !== 'ship' && age >= 20) { const height = modelCells(s.kind).reduce((h, c) => Math.max(h, -c.y), 0); p.y = depths[Math.floor(p.x)] - 1 + Math.max(0, Math.min(1, (age - 570) / 30)) * (height + 2); }
  for (const [arm, capture] of Object.entries(event.arms || {})) bindings[arm] = { x: deltaX(capture.x, p.x), y: capture.y - p.y };
  const options = s.kind === 'godzilla' ? direction(s, age) : { direction: s.direction };
  const cells = legendaryModel(s.kind, age, { ...options, bindings, missing: (event.drops || []).map(d => d.index) });
  const result = [], stopped = new Set(); let beamStopped = false;
  for (const cell of cells) {
    const at = { ...cell, x: wrapX(Math.round(p.x + cell.x)), y: Math.round(p.y + cell.y) };
    if (scenery && ['arm', 'beam'].includes(cell.role)) {
      const blocked = at.y < 0 || at.y >= depths[Math.floor(at.x)] || scenery.has(worldKey(at.x, at.y));
      if (cell.role === 'arm') { if (blocked) stopped.add(cell.arm); if (stopped.has(cell.arm)) continue; }
      else { if (blocked) beamStopped = true; if (beamStopped) continue; }
    }
    result.push(at);
  }
  return result;
}

export const hasFriendSecret = story => story.kind === 'reunion' && hash(`greeting:${story.id}`) % 3 === 0;
export function greetingStoriesFrom(stories, now) {
  const selected = [];
  const visit = story => { if (now - story.at < 6000 && hasFriendSecret(story)) selected.push(story); };
  if (typeof stories === 'function') stories(visit);
  else for (const story of Object.values(stories ?? {})) visit(story);
  return selected;
}

export function friendSignalsFrom(data, now, { stories = greetingStoriesFrom(data.life?.stories, now), bondFor = key => data.life?.bonds?.[key] } = {}) {
  const signals = [], used = new Set();
  const recent = stories.filter(story => now >= story.at && now - story.at < 6000);
  for (const story of recent.sort((a, b) => b.at - a.at || a.id.localeCompare(b.id))) {
    const age = now - story.at, bond = bondFor(pairKey(story.fish, story.other));
    if (!bond || bond.seconds < FRIEND_FAMILIAR || now - bond.lastNear > 2500 || used.has(story.fish) || used.has(story.other)) continue;
    const a = data.fishes?.[story.fish], b = data.fishes?.[story.other]; if (!a || !b) continue;
    used.add(a.id); used.add(b.id);
    const beat = Math.floor(age / 1500), letters = ['好', '久', '不', '见'];
    signals.push({ fish: beat % 2 ? b.id : a.id, ch: letters[beat], alpha: Math.min(1, (1500 - age % 1500) / 350) });
  }
  return signals;
}

// Index matching body glyphs once per simulation update, including the wrap seam.
export function echoCells(data, characters = Object.values(data.chars ?? {})) {
  const byChar = new Map();
  let minY = Infinity, maxY = -Infinity;
  for (const cell of characters) {
    if (cell.kind !== 'scene' || cell.entity !== CHAT_FLOOR || !cell.chat) continue;
    const scene = data.scenes?.[cell.entity];
    if (!scene) continue;
    const sy = scene.y + cell.y;
    if (Number.isFinite(sy)) {
      if (sy < minY) minY = sy;
      if (sy > maxY) maxY = sy;
    }
    const key = worldKey(scene.x + cell.x, sy);
    let positions = byChar.get(cell.ch);
    if (!positions) byChar.set(cell.ch, positions = new Map());
    const ids = positions.get(key);
    if (ids) ids.push(cell.id);
    else positions.set(key, [cell.id]);
  }
  if (!byChar.size) return new Set();
  const result = new Set();
  for (const cell of characters) {
    if (cell.kind !== 'fish') continue;
    const positions = byChar.get(cell.ch);
    if (!positions) continue;
    const f = data.fishes?.[cell.entity];
    if (!f) continue;
    const y = f.y + cell.y;
    if (Number.isFinite(y) && (y + 2 < minY || y - 2 > maxY)) continue;
    const x = wrapX(f.x + f.facing * cell.x);
    for (let dx = -2; dx <= 2; dx++) {
      for (let dy = -2; dy <= 2; dy++) {
        const ids = positions.get(worldKey(x + dx, y + dy));
        if (!ids) continue;
        for (const id of ids) result.add(id);
      }
    }
  }
  return result;
}
