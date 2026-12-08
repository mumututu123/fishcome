import test from 'node:test';
import { addFixture } from './capacity-fish.mjs';
import assert from 'node:assert/strict';
import { World, clone } from '../www/engine.js';
import { bubbleGlyph, bubbleState } from '../www/bubbles.js';
import { ancestralGlyph, ancestralText, echoCells, friendSignals, hasFriendSecret, memoryForCell } from '../www/easter-eggs.js';
import { pairKey, storyText } from '../www/life.js';
import { CHAT_FLOOR, chatGlyphs } from '../www/chat.js';

const start = Date.now() - 3600000;
const cells = [{ x: 0, y: 0, ch: 'o', color: '#88aacc' }, { x: 1, y: 0, ch: '木', color: '#88aacc' }];
function make() { return new World(start, crypto.randomUUID(), { populate: false }); }
function create(w, kind, x, y) {
  const id = crypto.randomUUID(); addFixture(w, { id, actor: kind, nick: kind, t: start, kind, x, y, cells, cost: 2 }); return id;
}
test('气泡秘密按出生标识固定，稀有问号更少；不改变上浮与扩张', () => {
  const counts = new Map();
  for (let i = 0; i < 10000; i++) { const b = { id: `bubble:${i}:42`, born: start, x: 999, depth: 96 }, ch = bubbleGlyph(b); counts.set(ch, (counts.get(ch) || 0) + 1); assert.equal(bubbleGlyph(clone(b)), ch); assert.deepEqual(bubbleState(b, start + 26000), bubbleState({ ...b, id: 'other' }, start + 26000)); }
  assert.deepEqual(new Set(counts.keys()), new Set(['泡', '咕', '噜', '？'])); assert(counts.get('泡') > 9000); assert(counts.get('？') < counts.get('咕'));
});
test('熟鱼暗号分四拍、六秒结束；只在重逢且仍相邻时出现，不重放历史', () => {
  const w = make(), a = create(w, 'fish', 20, 20), b = create(w, 'fish', 25, 20); w.data.life.bonds[pairKey(a,b)] = { a, b, seconds: 45, lastNear: start };
  let at = start + 600000, story;
  do { story = { id: 'reunion:' + at, kind: 'reunion', fish: a, other: b, at }; if (!hasFriendSecret(story)) at += 600000; } while (!hasFriendSecret(story));
  w.data.life.stories[story.id] = story;
  for (const [i, ch] of ['好', '久', '不', '见'].entries()) { const now = at + i * 1500; w.data.life.bonds[pairKey(a, b)].lastNear = now; assert.deepEqual(friendSignals(w.data, now).map(s => [s.fish, s.ch]), [[i % 2 ? b : a, ch]]); }
  assert.equal(friendSignals(w.data, at + 6000).length, 0); assert.equal(friendSignals(w.data, at - 1).length, 0);
  w.data.life.bonds[pairKey(a, b)].lastNear = at - 5000; assert.equal(friendSignals(w.data, at).length, 0);
  assert.match(storyText(story, id => id), /暗号/);
});
test('海底考古只读取对应旧聊天，完整表情和组合文字保留，错配被拒绝', () => {
  const w = make(), message = { id: crypto.randomUUID(), kind: 'chat', actor: 'past', body: { nick: '<旧作者>', text: '木👩‍🚀é <script>', t: start - 1000, roots: [crypto.randomUUID()] } };
  w.data.chatSources[message.id] = message;
  for (const glyph of chatGlyphs(message.body.text)) {
    const id = 'memory:' + glyph.index; w.data.chars[id] = { id, kind: 'scene', entity: CHAT_FLOOR, chat: message.id, chatIndex: glyph.index, ch: glyph.ch };
  }
  const memories = Object.values(w.data.chars).filter(c => c.chat);
  for (const c of memories) assert.equal(memoryForCell(w.data, c.id).text, message.body.text);
  assert(memories.some(c => c.ch === '👩‍🚀')); assert(memories.some(c => c.ch === 'é'));
  const c = memories[0]; c.chatIndex = 999; assert.equal(memoryForCell(w.data, c.id), null);
  assert.equal(memoryForCell(w.data, 'missing'), null); assert.equal(w.wallet('past'), 20);
});
test('海底回声匹配真实附近鱼元、支持环形接缝，移开或不同文字不发光', () => {
  const w = make(), fish = create(w, 'fish', 998, 20);
  w.data.scenes[CHAT_FLOOR] = { x: 0, y: 0 };
  w.data.chars.old = { id: 'old', entity: CHAT_FLOOR, kind: 'scene', chat: 'past', x: 1, y: 20, ch: '木' };
  assert(echoCells(w.data).has('old')); w.data.chars.old.ch = '火'; assert(!echoCells(w.data).has('old'));
  w.data.chars.old.ch = '木'; w.data.fishes[fish].x = 40; assert(!echoCells(w.data).has('old'));
});
function ancestry() {
  const data = { breeding: {}, fishes: {}, chars: {} }, path = [];
  let parent = 'founder';
  for (let i = 1; i <= 3; i++) {
    const id = `receipt-${i}`, baby = `born:${id}`, inherited = { id: 'same-cell', parent, before: '木', after: '木' };
    data.breeding[id] = { id, status: 'born', baby: { id: baby, parents: [parent, `partner-${i}`], cells: [inherited] } };
    path.push({ reason: 'birth', birth: id, target: baby, from: parent, before: '木', after: '木' }); parent = baby;
  }
  data.fishes[parent] = { id: parent }; data.chars['same-cell'] = { id: 'same-cell', ch: '木', kind: 'fish', entity: parent, path };
  return { data, id: parent };
}
test('祖传字沿同一鱼元连续三次出生凭据追溯；同字、改眼、重新吃入不冒充继承', () => {
  const { data, id } = ancestry(), glyph = ancestralGlyph(data, id);
  assert.deepEqual(glyph, { cell: 'same-cell', ch: '木', ancestor: 'founder', generations: 4 }); assert.match(ancestralText(glyph, () => '曾祖'), /曾祖.*4 代/);
  const saved = clone(data); assert.deepEqual(ancestralGlyph(saved, id), glyph);
  data.breeding['receipt-2'].baby.cells[0].id = 'other-cell'; assert.equal(ancestralGlyph(data, id), null);
  const changed = clone(saved); changed.breeding['receipt-2'].baby.cells[0].before = 'o'; assert.equal(ancestralGlyph(changed, id), null);
  const eaten = clone(saved); eaten.chars['same-cell'].path.splice(2, 0, { reason: 'eat', target: 'born:receipt-2' }); assert.equal(ancestralGlyph(eaten, id), null);
  const shed = clone(saved); shed.chars['same-cell'].kind = 'food'; assert.equal(ancestralGlyph(shed, id), null);
  assert.equal(ancestralGlyph(saved, 'founder'), null);
});
test('海底回声改坐标查表后零 JSON.stringify 调用，且在五千条鱼规模下准确快速', t => {
  const w = make();
  w.data.scenes[CHAT_FLOOR] = { x: 0, y: 0 };
  // 两个跨海界及同格堆叠的聊天记忆
  w.data.chars.m1 = { id: 'm1', entity: CHAT_FLOOR, kind: 'scene', chat: 'c1', x: 1, y: 85, ch: '海' };
  w.data.chars.m2 = { id: 'm2', entity: CHAT_FLOOR, kind: 'scene', chat: 'c2', x: 1, y: 85, ch: '海' };
  w.data.chars.m3 = { id: 'm3', entity: CHAT_FLOOR, kind: 'scene', chat: 'c3', x: 500, y: 88, ch: '鱼' };
  w.data.chars.m4 = { id: 'm4', entity: CHAT_FLOOR, kind: 'scene', chat: 'c4', x: 500, y: 88, ch: '火' };
  // 5000 条鱼（其中 1 条在海界 999 处带「海」，1 条在 502,86 处带「鱼」）
  for (let i = 0; i < 5000; i++) {
    const fid = `f-${i}`;
    w.data.fishes[fid] = { id: fid, x: i % 990, y: 10 + (i % 50), facing: 1 };
    w.data.chars[`fc-${i}`] = { id: `fc-${i}`, kind: 'fish', entity: fid, x: 0, y: 0, ch: i % 2 ? '木' : '水' };
  }
  w.data.fishes.seam = { id: 'seam', x: 999, y: 85, facing: 1 };
  w.data.chars.seamCell = { id: 'seamCell', kind: 'fish', entity: 'seam', x: 0, y: 0, ch: '海' };
  w.data.fishes.near = { id: 'near', x: 502, y: 86, facing: 1 };
  w.data.chars.nearCell = { id: 'nearCell', kind: 'fish', entity: 'near', x: 0, y: 0, ch: '鱼' };

  let stringifyCalls = 0;
  const origStringify = JSON.stringify;
  t.mock.method(JSON, 'stringify', (...args) => { stringifyCalls++; return origStringify(...args); });

  const startMs = performance.now();
  const echoes = echoCells(w.data);
  const elapsedMs = performance.now() - startMs;

  assert.equal(stringifyCalls, 0, `echoCells 不应调用 JSON.stringify，实际调用 ${stringifyCalls} 次`);
  assert.deepEqual([...echoes].sort(), ['m1', 'm2', 'm3']);
  assert(elapsedMs < 100, `5000 条鱼规模下 echoCells 过慢: ${elapsedMs.toFixed(1)}ms`);
});
