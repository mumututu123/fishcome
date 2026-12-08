import { CHAT_FLOOR, chatGlyphs, validChatMessage } from './chat.js';
import { greetingStoriesFrom, friendSignalsFrom } from './ambient-view.js';
export { hasFriendSecret, echoCells } from './ambient-view.js';

export function greetingStories(life, now) {
  return greetingStoriesFrom(life?.stories, now);
}

export function friendSignals(data, now, stories = greetingStories(data.life, now)) {
  return friendSignalsFrom(data, now, { stories });
}

export function memoryForCell(data, cellId) {
  const cell = data.chars[cellId], message = cell?.chat && data.chatSources?.[cell.chat];
  if (cell?.kind !== 'scene' || cell.entity !== CHAT_FLOOR || !validChatMessage(message) || !chatGlyphs(message.body.text).some(g => g.index === cell.chatIndex && g.ch === cell.ch)) return null;
  return { ch: cell.ch, nick: message.body.nick, at: message.body.t, text: message.body.text };
}

// Follow the same cell through birth receipts, never merely matching equal letters.
export function ancestralGlyph(data, fishId) {
  const birthOf = id => {
    const record = id?.startsWith('born:') ? data.breeding?.[id.slice(5)] : null;
    return record?.status === 'born' && record.baby.id === id ? record : null;
  };
  const birth = birthOf(fishId); if (!birth) return null;
  const live = !!data.fishes[fishId];
  const found = [];
  for (const cell of birth.baby.cells) {
    const currentCell = data.chars[cell.id];
    if (live && (currentCell?.kind !== 'fish' || currentCell.entity !== fishId || currentCell.ch !== cell.after)) continue;
    const history = data.chars[cell.id]?.path;
    // Missing archived paths cannot establish uninterrupted inheritance.
    if (!history) continue;
    let eventIndex = history.findLastIndex(e => e.reason === 'birth' && e.target === fishId), current = fishId, transfers = 0; const seen = new Set();
    if (live && eventIndex !== history.length - 1) continue;
    let r;
    while ((r = birthOf(current)) && !seen.has(current)) {
      seen.add(current);
      const inherited = r.baby.cells.find(c => c.id === cell.id), event = history[eventIndex--];
      if (!inherited || inherited.before !== cell.after || inherited.after !== cell.after || !r.baby.parents.includes(inherited.parent) || event?.reason !== 'birth' || event.birth !== r.id || event.target !== current || event.from !== inherited.parent || event.before !== cell.after || event.after !== cell.after) break;
      transfers++; current = inherited.parent;
    }
    if (transfers >= 3) found.push({ cell: cell.id, ch: cell.after, ancestor: current, generations: transfers + 1 });
  }
  return found.sort((a, b) => b.generations - a.generations || a.cell.localeCompare(b.cell))[0] || null;
}
export function ancestralText(glyph, name) {
  return glyph ? `祖传一个字 · 这个「${glyph.ch}」，从「${name(glyph.ancestor)}」传到了这里，已经走过 ${glyph.generations} 代鱼生。` : '';
}
