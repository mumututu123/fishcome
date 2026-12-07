import { hasFriendSecret } from './easter-eggs.js';
import { pairKey } from './life.js';
import { lifeBond, visitLifeStories } from './simulation-delta.js';

const tables = ['fishes', 'chars', 'scenes', 'rocks', 'bubbles'];
const fields = [...tables, 'tick', 'roots', 'terrain', 'life', 'legends', 'population', 'ecology'];
const glyphFields = ['id', 'kind', 'entity', 'x', 'y', 'ch', 'color', 'chat', 'born', 'created', 'swayAt', 'swayFromX', 'ecoGraceAt'];
const lifeFields = ['events'];

function pick(source, keys) {
  const selected = {};
  for (const key of keys) if (Object.hasOwn(source, key)) selected[key] = source[key];
  return selected;
}

function renderValues(source, keys) {
  const values = pick(source, keys);
  if (values.life) values.life = { ...pick(values.life, lifeFields), ...renderGreetings(values.life) };
  return values;
}

function renderGreetings(life, readBond) {
  const stories = [], bonds = {};
  visitLifeStories(life, story => {
    if (!hasFriendSecret(story)) return;
    const { id, kind, fish, other, at } = story;
    stories.push([id, { id, kind, fish, other, at }]);
    const key = pairKey(fish, other), bond = readBond ? readBond(key) : lifeBond(life, key);
    if (bond) bonds[key] = { seconds: bond.seconds, lastNear: bond.lastNear };
  });
  return { stories: Object.fromEntries(stories), bonds };
}

export function renderBase(data) {
  const result = renderValues(data, fields);
  result.chars = {};
  for (const id in data.chars) result.chars[id] = pick(data.chars[id], glyphFields);
  return result;
}

export function renderEdits(patch, life, readBond) {
  const raw = patch.workerChanges ?? patch;
  const changes = { values: renderValues(raw.values, fields), tables: pick(raw.tables, tables) };
  for (const key of ['population', 'swims']) if (Object.hasOwn(raw, key)) changes[key] = raw[key];
  // The canvas reads ambient events and the records needed for reunion signals.
  if (raw.life) {
    const [set, remove = []] = raw.life.properties;
    const updates = pick(set, lifeFields), removed = remove.filter(field => lifeFields.includes(field));
    if (raw.life.bonds || raw.life.stories || ['bonds', 'stories'].some(field => Object.hasOwn(set, field) || remove.includes(field))) {
      Object.assign(updates, renderGreetings(life, readBond));
    }
    if (Object.keys(updates).length || removed.length) changes.life = { properties: [updates, removed] };
  }
  return changes;
}

export function renderMerge(data, change) {
  const values = renderValues(data, fields.filter(key => !tables.includes(key)));
  values.rocks = data.rocks;
  values.bubbles = data.bubbles;
  const edits = { values, tables: {} };
  for (const field of ['fishes', 'chars', 'scenes']) {
    const set = [], remove = [];
    for (const id of change[field]) {
      const value = data[field][id];
      if (value) set.push([id, field === 'chars' ? pick(value, glyphFields) : value]);
      else remove.push(id);
    }
    if (set.length || remove.length) edits.tables[field] = { set, remove };
  }
  return edits;
}
