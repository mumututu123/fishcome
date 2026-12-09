import { hash } from './world-hash.js';
import { wrapX, deltaX } from './geography.js';
import { activeLegend } from './ambient-view.js';

export const EVENTS = Object.freeze({ period: 360000, opening: 2000, limit: 32, chance: 45 });
export const EVENT_KINDS = Object.freeze(['whale', 'hiccup', 'bottle', 'meeting', 'blossom', 'meteor', 'radio', 'parade']);
const DURATIONS = { whale: 32000, hiccup: 22000, bottle: 60000, meeting: 18000, blossom: 32000, meteor: 16000, radio: 30000, parade: 18000 };
const TITLES = { whale: '深海巨影', hiccup: '海洋打了个嗝', bottle: '漂流瓶路过', meeting: '鱼群临时开会', blossom: '海底开花', meteor: '流星掉进海里', radio: '海洋电台', parade: '倒着游的游行' };
const distance = (a, b) => Math.max(Math.abs(deltaX(a.x, b.x)), Math.abs(a.y - b.y));
const seedOf = data => data.terrain?.seed || Object.keys(data.roots ?? {}).sort()[0];
export const eventTitle = kind => TITLES[kind] || '';
export function eventSchedule(roots, seed, slot) {
  const started = slot * EVENTS.period, id = `ambient:${seed}:${slot}`;
  if (!Number.isInteger(slot) || slot < 0 || !Object.hasOwn(roots, seed) || !Number.isFinite(roots[seed]) || started < roots[seed] || hash(`occasion:${id}`) % 100 >= EVENTS.chance) return null;
  const kind = EVENT_KINDS[(hash(`kind:${id}`) >>> 8) % EVENT_KINDS.length];
  return { id, seed, slot, started, kind, duration: DURATIONS[kind], rare: (hash(`rare:${id}`) >>> 16) % 16 === 0, direction: (hash(`direction:${id}`) >>> 24) % 2 ? 1 : -1 };
}
export function activeEvent(data, now = data.tick) {
  const seed = seedOf(data), slot = Math.floor(now / EVENTS.period);
  const event = data.life?.events?.[`ambient:${seed}:${slot}`];
  if (!event || now < event.at) return null;
  const schedule = eventSchedule(data.roots, seed, slot);
  return schedule && now < schedule.started + schedule.duration ? { ...event, ...schedule } : null;
}
export function eventPosition(event, now) {
  const seconds = Math.max(0, (now - event.started) / 1000);
  return { x: wrapX(event.x + (event.kind === 'bottle' ? seconds * .35 * event.direction : event.kind === 'whale' ? (seconds - 16) * event.direction : event.kind === 'meteor' ? seconds * 1.8 * event.direction : 0)), y: event.y + (event.kind === 'bottle' ? Math.sin(seconds / 3) * .3 : event.kind === 'meteor' ? seconds * 4.7 : 0) };
}
export function eventLetter(event) {
  if (event.rare) return { text: '？', author: '全文完' };
  const letters = [
    '如果你看到这封信，说明我已经漂得很远了。',
    '海很大，不过今天能遇见你，已经很够了。',
    '我本来想写一个长故事，后来决定先游一会儿。',
    '如果找不到方向，先吐一个泡泡。它知道哪里是上面。',
    '这里没有急事。可以把这句话再读一遍。',
    '有一条鱼让我转告你：今天的水温刚刚好。'
  ];
  return { text: letters[hash(`letter:${event.id}`) % letters.length], author: '某条不愿透露名字的鱼' };
}
export function radioLines(event) {
  const forecasts = ['今日适合缓慢前进。', '今日宜发呆，局部有咕噜。', '前方水域平静，祝你游得自在。'];
  return ['沙……沙……这里是海底。', forecasts[hash(`forecast:${event.id}`) % forecasts.length], '向正在发呆的鱼问好。', event.rare ? '主播去吃草了。' : '本次播音到这里，咕噜。'];
}
export function radioTranscript(event, now) { return radioLines(event).slice(0, Math.max(0, Math.min(4, Math.floor((now - event.started) / 7000) + 1))); }
export function eventNarration(kind) {
  return { whale: '看见深处一道巨大的影子，安静地游了过去', hiccup: '听见海打了个嗝：今天的海，好像吃得很饱', bottle: '看见一封信随着水流，去往下一片水域', meeting: '参加了一次临时会议，讨论了一会儿，似乎没有结论', blossom: '看见海草开了花，像亮起一盏小灯', meteor: '看见一颗星星，游得比自己还快', radio: '听见海底电台断断续续地向发呆的鱼问好', parade: '和熟鱼一起转了个头：刚才的方向不算' }[kind] || '';
}
