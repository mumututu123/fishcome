import { LEGENDS, legendSchedule } from './ambient-view.js';
export { LEGENDS, legendTitle, legendSchedule, activeLegend, legendPosition, legendGeometry } from './ambient-view.js';

export const newLegends = at => ({ at, through: {}, events: {}, burns: {}, deaths: {} });
function* currentCaptures(data, now) {
  for (const e of Object.values(data.legends?.events || {}).sort((a, b) => a.at - b.at || a.seed.localeCompare(b.seed))) {
    if (now >= e.slot * LEGENDS.period + 600000 || !Object.keys(e.arms).length) continue;
    const s = legendSchedule(data.roots, e.seed, e.slot); if (s?.kind !== 'cthulhu' || now >= s.ends) continue;
    for (const [arm, capture] of Object.entries(e.arms)) if (capture.at <= now) yield { ...capture, arm: +arm, event: e, schedule: s };
  }
}
export function capturedFish(data, fish, now = data.tick) {
  for (const capture of currentCaptures(data, now)) if (capture.fish === fish) return capture;
  return null;
}
export function capturedFishIds(data, now = data.tick) {
  const fish = new Set();
  for (const capture of currentCaptures(data, now)) fish.add(capture.fish);
  return fish;
}
