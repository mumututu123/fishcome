import { hash } from './world-hash.js';
import { eventSchedule, eventNarration } from './random-events.js';
import { FRIEND_FAMILIAR } from './ambient-view.js';
export { WEATHER_PERIOD, WEATHER_DURATION, weatherAt, lightDepth, pairKey } from './ambient-view.js';

const LIFE = { familiar: FRIEND_FAMILIAR, haunt: 45 };
const TYPES = ['quiet', 'social', 'deep', 'curious'];
const HABITS = { quiet: '喜欢独自慢慢游', social: '喜欢往热闹的地方凑', deep: '喜欢在海底附近闲逛', curious: '喜欢绕着造景探索' };
export const personality = id => TYPES[hash(`habit:${id}`) % TYPES.length];
export const personalityText = id => HABITS[personality(id)];
export function newLife(now) { return { at: now, bonds: {}, places: {}, haunts: {}, stories: {}, bloomThrough: {}, events: {}, eventThrough: {} }; }
export function fishLifeText(data, id, now = data.tick) {
  const life = data.life, friends = Object.values(life?.bonds || {}).filter(r => (r.a === id || r.b === id) && r.seconds >= LIFE.familiar && data.fishes[r.a === id ? r.b : r.a]);
  const near = friends.find(r => now - r.lastNear <= 2500), place = life?.places[id];
  return { habit: personalityText(id), friend: near && now % 180000 < 45000 ? (near.a === id ? near.b : near.a) : null, company: friends.length ? `已经认识 ${friends.length} 条熟鱼${near ? '，熟鱼就在附近' : ''}` : '正慢慢认识这片海', haunt: place?.seconds >= LIFE.haunt && data.scenes[place.scene] ? '常在那处造景附近停留' : '' };
}
export function storiesFor(data, catalog, actor) {
  return Object.values(data.life?.stories || {}).filter(r => catalog.get(r.fish)?.actor === actor || catalog.get(r.other)?.actor === actor || r.parents?.some(id => catalog.get(id)?.actor === actor)).sort((a, b) => b.at - a.at || a.id.localeCompare(b.id));
}
export function storyText(story, name) {
  const fish = `「${name(story.fish)}」`, other = story.other ? `「${name(story.other)}」` : '';
  if (story.kind === 'depressed') return `${fish}因拥挤而抑郁了，每小时会消散一块鱼元，吃到「乐」字鱼食就能康复`;
  if (story.kind === 'recovered') return `${fish}吃到了「乐」，从抑郁中康复了`;
  if (story.kind === 'depart' && story.cause) return `${fish}${{ depression: '未能及时吃到「乐」，因抑郁离世', predator: '被食肉鱼捕食了', magma: '碰到了炽热的岩浆' }[story.cause] || '的鱼生结束了'}，记忆还在鱼谱里`;
  if (story.kind === 'captured') return `${fish}被克苏鲁的触须缠住`;
  if (story.kind === 'cthulhuDepart') return `${fish}随克苏鲁沉回了深海`;
  if (story.kind === 'atomicSurvivor') return `${fish} · 哥斯拉原子吐息幸存者`;
  if (story.kind === 'shipMeal') return `${fish} · 吞下过幽灵船上生长的船蛆`;
  if (story.kind === 'ambient') { const schedule = eventSchedule({ [story.eventSeed]: 0 }, story.eventSeed, story.eventSlot); return `${fish}${eventNarration(schedule?.kind)}`; }
  return { arrive: `${fish}开始了自己的鱼生`, meal: `${fish}第一次吃到了鱼食`, grass: `${fish}第一次吃到了草`, friend: `${fish}和${other}成了熟鱼`, reunion: `${fish}又遇见了熟鱼${other}${hash(`greeting:${story.id}`) % 3 === 0 ? '，它们用自己的暗号打了招呼' : ''}`, haunt: `${fish}有了常去的造景`, birth: `${fish}出生了，海里多了一位小邻居`, depart: `${fish}的鱼生结束了，记忆还在鱼谱里`, revisit: `${fish}来看看常去的地方，发现风景换了`, rediscover: `${fish}又认出了那处造景：原来你搬到这里了` }[story.kind];
}
export function returnStory(stories, since) {
  const rank = { birth: 8, depressed: 8, recovered: 7, captured: 7, atomicSurvivor: 7, shipMeal: 6, cthulhuDepart: 6, friend: 6, reunion: 5, rediscover: 5, revisit: 4, grass: 4, haunt: 3, ambient: 3, meal: 2, depart: 1, arrive: 0 };
  return stories.filter(r => r.at > since).sort((a, b) => rank[b.kind] - rank[a.kind] || b.at - a.at || a.id.localeCompare(b.id))[0];
}
