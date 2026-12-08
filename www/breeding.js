export function fishOrigin(data, id) {
  const op = data.ops[id]; if (op?.kind === 'fish') return { actor: op.actor, nick: op.nick, gender: op.gender, created: op.t, name: op.name, size: op.cells?.length };
  const record = typeof id === 'string' && id.startsWith('born:') ? data.breeding?.[id.slice(5)] : null;
  return record?.status === 'born' && record.baby?.id === id ? record.baby : data.archivedCatalog?.[id];
}

export function activeBreeding(data, id) {
  return Object.values(data.breeding || {}).find(record => record.status === 'active' && (record.male === id || record.female === id));
}
