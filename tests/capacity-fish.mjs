// Loaded only by the isolated browser benchmark. The app keeps its normal
// renderer, controls, coordinator, storage and worker after this world is installed.
const defaultBody = [{ x: 0, y: 0, ch: 'o', color: '#8be7df' }, { x: 1, y: 0, ch: '鱼', color: '#8be7df' }];
export const capacityWorldId = '00000000-0000-4000-8000-000000000001';

export function makeFishWorld(World, count, width, {
  now = Date.now(), body = defaultBody, spacingX = 6, spacingY = 4, rows = 16, mixedGenders = false
} = {}) {
  const world = new World(now, capacityWorldId, { populate: false });
  const columns = Math.floor(width / spacingX);
  if (columns * rows < count) throw new Error('测试海域不足');
  let bodyBottom = 0;
  for (let i = 0; i < count; i++) {
    const cells = typeof body === 'function' ? body(i) : body;
    bodyBottom = Math.max(bodyBottom, ...cells.map(cell => cell.y));
    const id = '00000000-0000-4000-a000-' + i.toString(16).padStart(12, '0');
    const x = (i % columns) * spacingX, y = 3 + Math.floor(i / columns) * spacingY;
    const actor = 'owner-' + Math.floor(i / 8), t = now - 1000;
    const gender = mixedGenders && i % 2 ? 'female' : 'male';
    world.data.fishes[id] = { id, actor, nick: '压测', gender, x, y, facing: 1, created: t, lastFed: t, hungerAt: t + 86400000, cx: 0, cy: 0, posAt: t };
    world.data.travel[id] = { since: t, days: {} };
    world.data.ops[id] = { id, kind: 'fish', actor, nick: '压测', gender, x, y, t, cost: cells.length, roots: [world.id], cells };
    for (let j = 0; j < cells.length; j++) {
      const key = id + ':' + j;
      world.data.chars[key] = { ...cells[j], id: key, payer: actor, kind: 'fish', entity: id, path: [], created: t };
    }
  }
  const shallowest = world.data.terrain.depths.reduce((min, depth) => Math.min(min, depth), Infinity);
  if (3 + Math.floor((count - 1) / columns) * spacingY + bodyBottom >= shallowest) throw new Error('鱼体越过水面或海底');
  return world;
}

// Install a native-shaped record for view tests. No rule validation or stepping.
export function addFixture(world, op) {
  const { id, actor, nick, name, gender, t, kind, x, y, cells } = op;
  world.data.ops[id] = structuredClone(op);
  if (kind === 'fish') {
    world.data.fishes[id] = { id, actor, nick, name, gender, x, y, facing: 1, created: t, lastFed: t, hungerAt: t + 86400000, cx: 0, cy: 0, posAt: t };
    world.data.travel[id] = { since: t, days: {} };
  } else if (kind === 'scene') {
    world.data.scenes[id] = { id, actor, nick, x, y, posAt: t, poseId: id };
  } else if (kind === 'food') {
    world.data.chars[id] = { id, payer: actor, ch: op.ch, color: op.color, kind, entity: '', x, y, born: t, fall: 0, path: [], created: t };
  }
  for (const [i, cell] of (cells || []).entries()) {
    const key = id + ':' + i;
    world.data.chars[key] = { ...cell, id: key, payer: actor, kind, entity: id, path: [], created: t };
  }
  return id;
}
