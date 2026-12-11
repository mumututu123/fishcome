// Feed a known one-cell horizontal step through the real socket decoder while
// measuring interpolation. Keep the launcher's ticks, topology and other fish.
async function controlSwim(page, fishId) {
  const motion = { active: false, steps: new Map() };
  await page.routeWebSocket(url => url.pathname === '/ws', socket => {
    const server = socket.connectToServer();
    let index = -1;
    server.onMessage(message => {
      if (typeof message === 'string') {
        const packet = JSON.parse(message);
        if (packet.kind === 'state') index = packet.state.fishOrder.indexOf(fishId);
      } else if (motion.active && message.toString('ascii', 0, 4) === 'FCP1') {
        for (let off = 25; off < message.length; off += 16) {
          if (message.readUInt32LE(off) !== index) continue;
          const tick = Number(message.readBigUInt64LE(5));
          if (!motion.steps.size) {
            motion.left = message.readFloatLE(off + 4);
            motion.y = message.readFloatLE(off + 8);
          }
          if (!motion.steps.has(tick)) motion.steps.set(tick, motion.steps.size % 2 === 0 ? 1 : -1);
          const dx = motion.steps.get(tick);
          message.writeFloatLE(motion.left + (dx > 0 ? 1 : 0), off + 4);
          message.writeFloatLE(motion.y, off + 8);
          message.writeUInt8(4 + dx, off + 13);
          break;
        }
      }
      socket.send(message);
    });
  });
  return motion;
}

// Offsets are measured in cells relative to the confirmed endpoint. Reject
// both endpoints, overshoot and motion on the wrong axis in the hit geometry.
function hasInterpolatedHit(frames, steps, lowCadence) {
  const previous = new Map();
  for (const { offset, tick } of frames) {
    const dx = steps.get(tick);
    if (!offset || !dx || Math.abs(offset.y) >= .001) continue;
    const remaining = -dx * offset.x;
    if (!(remaining > .001 && remaining < .999)) continue;
    // A slow software renderer may only present one frame in a 500 ms step.
    if (lowCadence || previous.get(tick) - remaining > .001) return true;
    previous.set(tick, remaining);
  }
  return false;
}

// Sample the output surface separately from the timed live-socket presentations.
async function checkSwimPixels({ backend, mode }) {
  const [{ SeaRenderHost }, { World, CONFIG }] = await Promise.all([import('/render/index.js'), import('/engine.js')]);
  const world = new World(Date.now(), 'swim-pixel-check');
  const fish = { id: 'target', x: 380, y: 23, facing: 1, cx: 0, cy: 0 };
  world.data.fishes.target = fish;
  for (const [x, color] of ['#ff00ff', '#00ff00'].entries()) {
    const id = 'cell' + x;
    world.data.chars[id] = { id, kind: 'fish', entity: fish.id, x, y: 0, ch: '█', color };
  }
  const canvas = document.body.appendChild(document.createElement('canvas'));
  const host = new SeaRenderHost(canvas, { forceCpu: backend === 'cpu' });
  try {
    await host.setMode(mode);
    host.camera = { x: fish.x, y: fish.y };
    host.frameRate = 30;
    const start = 1000;
    host.presentSwims(world, new Map([[fish.id, 5]]), start);
    const sample = document.createElement('canvas');
    sample.width = host.cell * 4;
    sample.height = host.cell * 3;
    const ctx = sample.getContext('2d', { willReadFrequently: true });
    const centers = [];
    for (const fraction of [.25, .75, 1]) {
      host.draw(world, start + CONFIG.step * fraction);
      if (host.backend !== backend || !!host.scene3d !== (mode === '3d')) throw Error(backend + ' ' + mode + ' renderer unavailable');
      const surface = host.webglCanvas ?? canvas;
      const scale = surface.width / host.width;
      ctx.drawImage(surface, (host.width / 2 - 2 * host.cell) * scale, (host.height / 2 - host.cell) * scale,
        sample.width * scale, sample.height * scale, 0, 0, sample.width, sample.height);
      const pixels = ctx.getImageData(0, 0, sample.width, sample.height).data;
      let x = 0, y = 0, count = 0;
      for (let i = 0; i < pixels.length; i += 4) {
        if (pixels[i] <= pixels[i + 1] + 50 || pixels[i + 2] <= pixels[i + 1] + 50) continue;
        x += (i / 4) % sample.width;
        y += Math.floor(i / 4 / sample.width);
        count++;
      }
      if (!count) throw Error(backend + ' ' + mode + ' missing target pixels at ' + fraction);
      centers.push({ x: x / count, y: y / count, fraction });
    }
    const end = centers.at(-1);
    for (const point of centers.slice(0, -1)) {
      const expected = host.cell * (1 - point.fraction);
      if (Math.abs(end.x - point.x - expected) > 1.25 || Math.abs(end.y - point.y) > 1.25) {
        throw Error(backend + ' ' + mode + ' incorrect target pixel positions ' + JSON.stringify(centers));
      }
    }
  } finally {
    host.dispose();
    canvas.remove();
  }
}

module.exports = { controlSwim, hasInterpolatedHit, checkSwimPixels };
