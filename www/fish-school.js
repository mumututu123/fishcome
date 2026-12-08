// Greedily assign each free fish and its nearest available companions in
// order. Store leader slots so a single query need not calculate every motion.
export function schoolMembership(ordered, available, nearby, onGroup, resume) {
  const leaders = new Int32Array(ordered.length), companions = [];
  const first = resume?.first ?? 0;
  if (first) {
    const { schools } = resume;
    for (let member = 0; member < schools.length; member++) {
      const leader = schools[member];
      // A later leader's recruit may be earlier in the fish order.
      if (!leader || leader > first) continue;
      leaders[member] = leader;
      available[member] = 0;
    }
  }
  for (let i = first; i < ordered.length; i++) {
    const leader = ordered[i];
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
