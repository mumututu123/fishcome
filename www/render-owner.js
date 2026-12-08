import { CONFIG, World } from './engine.js';
import { Renderer, observationCamera } from './renderer.js';
import { applyResult } from './simulation-client.js';
import { expandSimulationPatch } from './simulation-delta.js';
import { RenderInbox } from './render-inbox.js';
import { SeaFrames } from './frame-rate.js';

let world, painter, generation, dimensions, roster = [];
const frames = new SeaFrames(paint, {
  readTick: () => world?.data.tick, step: CONFIG.step, canDraw: canPaint,
  stepIn: () => world?.data.tick + CONFIG.step - Date.now()
});
const paintedKeys = ['paintedCells', 'paintedFish', 'paintedFishOwners', 'paintedCoordinates'];
const preparedFrames = Array.from({ length: 4 }, () => ({}));
let slot = 0;

const inbox = new RenderInbox(({ changes, swims, roster: nextRoster, startedAt }, prepared) => {
  if (changes) {
    if (nextRoster) roster = nextRoster;
    const patch = applyResult(world, { patch: changes, foodRevision: 0 }, roster, prepared);
    painter.worldChanged(world, patch, undefined, startedAt - performance.timeOrigin);
  }
  if (swims) painter.presentSwims(world, swims, startedAt - performance.timeOrigin);
  // Coalesce the inbox's accepted updates, then submit the new canvas content
  // without waiting for the next animation callback.
  if (frames.committed()) queueMicrotask(frames.presentCommitted);
}, changes => expandSimulationPatch(world.data, changes, roster, true));

function canPaint() {
  // Keep the current image until the replacement viewport can draw all of its visible fish.
  return !!world && (painter.imageGeneration === undefined || painter.imageGeneration === generation || !painter.viewport?.remaining);
}

function paint(now, snap) {
  if (dimensions) {
    painter.resize(dimensions);
    dimensions = undefined;
  }
  if (snap) painter.presentSwims(world);
  const follow = painter.follow;
  if (follow) {
    const fish = painter.fishPose(world, follow.id, now);
    if (fish) painter.camera = observationCamera(fish, follow.body, painter.camera, follow.rect,
      painter.width, painter.height, painter.cell * painter.scale);
  }
  const frame = preparedFrames[slot++ % preparedFrames.length];
  for (const key of paintedKeys) painter[key] = frame[key];
  painter.draw(world, now);
  for (const key of paintedKeys) frame[key] = painter[key];
  frame.world = world;
  frame.generation = generation;
  frame.at = performance.timeOrigin + performance.now();
  frame.paintedLeft = painter.paintedLeft;
  frame.paintedTop = painter.paintedTop;
  frame.paintedSize = painter.paintedSize;
  if (painter.viewport && !painter.viewport.remaining && painter.imageGeneration !== generation) {
    painter.imageGeneration = generation;
    postMessage({ ready: generation });
  }
  if (painter.viewport?.remaining) frames.refresh(false);
}

function prepareViewport(index) {
  if (painter.viewport !== index) return;
  index.advance();
  if (index.remaining) requestAnimationFrame(() => prepareViewport(index));
  else if (frames.committed()) frames.presentCommitted();
  else frames.refresh(false);
}

function updateView({ dimensions: received, ...view }) {
  dimensions = painter.width !== received.width || painter.height !== received.height || painter.dpr !== received.dpr ? received : undefined;
  Object.assign(painter, view);
  frames.setRate(view.frameRate);
  frames.refresh();
}

onmessage = ({ data }) => {
  if (data.offer) {
    if (data.offer.generation === generation) frames.waitForCommit(data.offer.id);
    inbox.offer(data.offer);
    return;
  }
  if (data.cancel !== undefined) {
    inbox.cancel(data.cancel);
    frames.clearCommit(data.cancel);
    return;
  }
  if (data.canvas) painter = new Renderer(data.canvas, data.view.dimensions);
  if (data.view) updateView(data.view);
  if (data.base) {
    generation = data.generation;
    frames.rebase(data.base.tick);
    inbox.reset(generation);
    world = new World(data.base.tick, 'draw-owner', { populate: false });
    world.data = { ...world.data, ...data.base };
    roster = [];
    const index = painter.cellIndex(world);
    if (painter.imageGeneration !== undefined && index.remaining) prepareViewport(index);
    frames.refresh(false);
  }
  if (data.active !== undefined) frames.setActive(data.active);
  if (data.tab) frames.setTab(data.tab.hidden, data.tab.resume);
  if (data.changes || data.swims || data.permit !== undefined) inbox.update(data);
  if (data.hit) {
    const [request, x, y, at] = data.hit;
    let frame;
    for (const candidate of preparedFrames) {
      if (candidate.generation === data.generation && candidate.at <= at && (!frame || candidate.at > frame.at)) frame = candidate;
    }
    postMessage({ request, hit: frame ? painter.hit(x, y, frame) : null });
  }
};
