import { worldKey as key } from './geography.js';
import { predatorCells } from './ambient-view.js';
export { predatorCells };

export const POPULATION = Object.freeze({ threshold: 300, sickRatio: .2, check: 3600000,
  dissolveEvery: 3600000, remedy: '乐', immunity: 24 * 3600000, juvenile: 2 * 3600000,
  predatorThreshold: 200, predators: 4, preySize: 8, sight: 24, biteCooldown: 1800000,
  huntCooldown: 600000, volcanoPeriod: 1800000, volcanoChance: .25, volcanoCooldown: 6 * 3600000,
  warning: 30000, emission: 2000, magmaLimit: 32, cooling: 600000, rockLimit: 2000 });
export const newPopulation = at => ({ at, illnessSlot: Math.floor(at / POPULATION.check),
  illnesses: {}, predators: {}, huntAt: 0, volcanoSlot: Math.floor(at / POPULATION.volcanoPeriod), eruption: null });
export function illnessOf(data, id) { const r = data.population?.illnesses[id]; return r && !r.curedAt ? r : null; }
export function populationScenery(data, map, { predators = true } = {}) {
  const add = (id, x, y, ch, created) => map.set(key(x, y), { scene: { id, x: 0, y: 0, fixed: true, natural: true }, cell: { id, x, y, ch, created } });
  for (const r of Object.values(data.rocks || {})) add(r.id, r.x, r.y, '岩', r.at);
  if (predators) for (const p of Object.values(data.population?.predators || {})) for (const [i, c] of predatorCells(p).entries()) add(`npc:${p.id}:${i}`, c.x, c.y, c.ch, p.created);
  return map;
}
