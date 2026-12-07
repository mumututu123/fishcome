import { World, CONFIG, clone } from './engine.js';
import { terrainOf } from './geography.js';
import { MINUTE, mergeBubbles } from './bubbles.js';
import { newEcology } from './ecology.js';

// Older checkpoints have only at (save time), or tick (last simulation time).
export function restoreCheckpoint(checkpoint, now = Date.now(), { takeOwnership = false } = {}) {
  if (!checkpoint?.world) return { world: new World(now), expired: false };
  const lastOnlineAt = [checkpoint.lastOnlineAt, checkpoint.at, checkpoint.world.tick].find(Number.isFinite);
  const expiresAt = Number.isFinite(lastOnlineAt) ? lastOnlineAt + CONFIG.offlineLife : undefined;
  const expired = !Number.isFinite(expiresAt) || now >= expiresAt;
  const world = new World(now, undefined, { populate: expired });
  if (!expired) {
    const saved = checkpoint.world;
    const data = takeOwnership ? saved : clone(saved);
    world.data = { ...world.data, ...data, ecology: saved.ecology || newEcology(now, true), terrain: clone(terrainOf(saved)) };
    if (!saved.ecology) for (const cell of Object.values(world.data.chars)) {
      if (cell.kind === 'seaweed' && cell.created < now && cell.ecoGraceAt === undefined) cell.ecoGraceAt = now;
    }
    world.data.bubbles = mergeBubbles({}, saved.bubbles, now, world.data.chars);
    world.data.bubbleMinute = saved.bubbleMinute ?? Math.floor(now / MINUTE);
    world.data.tick = now;
    world.initializeTracking(now);
    world.resolveLegends(now);
    world.resolvePopulation(now);
  } else {
    world.data.chatSources = clone(checkpoint.world.chats || {});
    world.reconcileChatFloor(now);
  }
  return { world, expired, expiresAt };
}
