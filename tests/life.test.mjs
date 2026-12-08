import test from 'node:test';
import assert from 'node:assert/strict';
import { World, clone } from '../www/engine.js';
import { addFixture } from './capacity-fish.mjs';
import { personality, personalityText, weatherAt, fishLifeText, storiesFor, storyText, returnStory, WEATHER_PERIOD, WEATHER_DURATION } from '../www/life.js';
import { fishCatalog } from '../www/fish-profile.js';
const t = Date.now() - 1000;
const world = () => new World(t, 'life-fixture');
function fish(w, actor = 'alice') {
  const id = crypto.randomUUID();
  addFixture(w, { id, actor, kind: 'fish', t, x: 20, y: 20, cells: [] });
  return id;
}
function weatherTime(w, type) {
  let at = Math.ceil(t / WEATHER_PERIOD) * WEATHER_PERIOD;
  while (weatherAt(w.data, at).type !== type) at += WEATHER_PERIOD;
  return at;
}
test('每条鱼的小性格稳定，创建、自然出生标识和旧鱼都有自然描述', () => {
  const w = world(), id = fish(w), saved = w.serialize();
  assert.equal(personality(id), personality(saved.fishes[id].id)); assert(personalityText(id));
  assert.equal(new Set(Array.from({ length: 100 }, (_, i) => personality(`born:${i}`))).size, 4);
  assert.equal(fishLifeText(w.data, id).habit, fishLifeText(saved, id).habit);
});
test('水流、光带和浮游天气在同一世界同一时刻一致，55秒后恢复平静', () => {
  const w = world(); for (const type of ['current', 'light', 'plankton']) { const at = weatherTime(w, type); assert.deepEqual(weatherAt(w.data, at), weatherAt(clone(w.data), at)); assert.equal(weatherAt(w.data, at + WEATHER_DURATION).type, 'calm'); }
});
test('persisted stories are filtered for their participants and a suitable return story is selected', () => {
  const w = world(), a = fish(w), b = fish(w, 'bob');
  w.data.life.stories = {
    meal: { id: 'meal', kind: 'meal', fish: a, at: t + 1000 },
    birth: { id: 'birth', kind: 'birth', fish: b, at: t + 2000 }
  };
  const stories = storiesFor(w.data, fishCatalog(w.data), 'alice');
  assert.equal(stories.length, 1);
  assert(!stories.some(r => r.fish === b));
  assert.equal(returnStory(stories, t).kind, 'meal');
  assert.equal(returnStory(stories, t + 2000), undefined);
  assert.equal(storyText(stories[0], () => '<脚本>'), '「<脚本>」第一次吃到了鱼食');
  w.data.life.stories.friend = { id: 'friend', kind: 'friend', fish: a, other: b, at: t + 3000 };
  for (const actor of ['alice', 'bob']) assert.equal(storiesFor(w.data, fishCatalog(w.data), actor).filter(r => r.kind === 'friend').length, 1);
});
