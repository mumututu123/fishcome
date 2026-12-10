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
// both endpoints, overshoot, motion on the wrong axis and invisible targets.
function paintedSwim(frames, steps, lowCadence) {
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

module.exports = { controlSwim, paintedSwim };
