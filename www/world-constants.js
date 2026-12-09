import { WORLD_WIDTH, MAX_FLOOR, wrapX } from './geography.js';

export { WORLD_WIDTH };
export const WORLD_DEPTH = MAX_FLOOR + 1;
export const WORLD_STEP = 500;
export const FOOD_LIFE = 300000;
export const EYES = new Set(['0', 'O', 'o', '。', '.', '口']);
export const MONUMENT = Object.freeze({ x: 610, y: WORLD_DEPTH - 5, rows: Object.freeze(['  ____  ', ' /记忆\\ ', ' | 口 | ', ' |____| ', '________']) });
export const MONUMENT_WIDTH = 8;
export function monumentForDepths(depths) {
  let floor = Infinity;
  for (let x = MONUMENT.x; x < MONUMENT.x + MONUMENT_WIDTH; x++) floor = Math.min(floor, depths[wrapX(x)]);
  return { ...MONUMENT, y: floor - MONUMENT.rows.length };
}
