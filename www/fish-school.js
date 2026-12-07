// Greedily assign each free fish and its nearest available companions in
// order. Store leader slots so a single query need not calculate every motion.
export function schoolMembership(ordered, available, nearby, onGroup) {
  const leaders = new Int32Array(ordered.length), companions = [];
  for (const leader of ordered) {
    const slot = leader.slot;
    if (!available[slot]) continue;
    nearby(leader, available, companions);
    if (companions.length < 2) continue;
    leaders[slot] = slot + 1;
    available[slot] = 0;
    for (const member of companions) {
      leaders[member.slot] = slot + 1;
      available[member.slot] = 0;
    }
    onGroup?.(leader, companions);
  }
  return leaders;
}
