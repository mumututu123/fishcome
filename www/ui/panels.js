import { bounds, hash } from '../engine.js';
import { displayFishName } from '../fish-profile.js';
import { personalityText } from '../life.js';
import { illnessOf, POPULATION } from '../population.js';
import { orderedChats, chatColor } from '../chat.js';
import { ancestralGlyph, ancestralText } from '../easter-eggs.js';
import { drawPedigree, setupPedigreeViewport } from '../pedigree.js';

const $ = id => document.getElementById(id);
const fishDate = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
export const shortFishId = id => id.startsWith('born:') ? id.slice(-6) : id.slice(0, 6);
export function renderFishGender(element, gender) {
  element.className = `fishGender${gender ? ' ' + gender : ''}`;
  element.textContent = gender === 'male' ? '♂ 公' : gender === 'female' ? '♀ 母' : '性别未记录';
}
export function renderBreeding(element, record, now = Date.now()) {
  element.hidden = !record;
  if (record) { const seconds = Math.max(0, Math.ceil((record.ends - now) / 1000)); element.textContent = `繁殖中 · ${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`; }
}

class Thumbnails {
  constructor() {
    this.canvas = document.createElement('canvas'); this.canvas.width = 88; this.canvas.height = 64;
    this.ctx = this.canvas.getContext('2d'); this.cache = new Map();
  }
  get(fish, cells) {
    const body = bounds(cells), facing = fish.facing === 1 ? 1 : -1;
    const key = `${facing}|${cells.map(c => `${c.x - body.minX},${c.y - body.minY},${c.color},${c.ch}`).sort().join('|')}`;
    if (this.cache.has(key)) {
      const url = this.cache.get(key); this.cache.delete(key); this.cache.set(key, url); return url;
    }
    const ctx = this.ctx, size = Math.min(12, 76 / Math.max(1, body.width), 52 / Math.max(1, body.height));
    ctx.clearRect(0, 0, 88, 64); ctx.font = `${size * .85}px 'Microsoft YaHei',Consolas,monospace`; ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
    for (const cell of cells) { const x = facing === 1 ? cell.x - body.minX : body.maxX - cell.x; ctx.fillStyle = cell.color; ctx.fillText(cell.ch, (88 - body.width * size) / 2 + (x + .5) * size, (64 - body.height * size) / 2 + (cell.y - body.minY + .5) * size, size); }
    const url = this.canvas.toDataURL(); this.cache.set(key, url);
    if (this.cache.size > 256) this.cache.delete(this.cache.keys().next().value);
    return url;
  }
  dispose() { this.cache.clear(); this.canvas.width = this.canvas.height = 0; this.ctx = this.canvas = null; }
}

export class MyFishPanel {
  constructor({ store, onObserve }) {
    this.store = store; this.onObserve = onObserve; this.list = $('myFishList'); this.cards = new Map(); this.thumbnails = new Thumbnails();
    this.stage = document.createElement('div'); this.stage.className = 'fishListStage';
    this.list.append(this.stage);
    this.refresh = () => { if (this.world && !this.list.hidden) this.render(this.world, this.identity); };
    this.list.addEventListener('scroll', this.refresh);
    if (globalThis.ResizeObserver) { this.observer = new ResizeObserver(this.refresh); this.observer.observe(this.list); }
  }

  createCard(id) {
    const card = document.createElement('button'), img = document.createElement('img'), body = document.createElement('span'), title = document.createElement('strong'), gender = document.createElement('span'), health = document.createElement('span'), breeding = document.createElement('span'), info = document.createElement('span'), metrics = document.createElement('span');
    card.type = 'button'; card.className = 'fishCard'; card.dataset.fish = id; img.width = 88; img.height = 64; img.alt = ''; img.setAttribute('aria-hidden', 'true'); body.className = 'fishCardText'; health.className = 'fishHealth'; info.className = 'fishCardInfo'; metrics.className = 'fishCardMetrics';
    breeding.className = 'fishBreeding'; body.append(title, gender, health, breeding, info, metrics); card.append(img, body); card.onclick = () => this.onObserve(id);
    return { card, img, title, gender, health, breeding, info, metrics };
  }

  render(world, identity) {
    if (this.world !== world || this.identity?.actor !== identity.actor) { this.stage.replaceChildren(); this.cards.clear(); this.window = null; this.list.scrollTop = 0; }
    this.world = world; this.identity = identity;
    const fishes = this.store.getMyFishes(world, identity.actor), catalog = this.store.getCatalog(world), now = Date.now();
    const virtual = fishes.length > 30;
    // Large lists use a fixed row pitch; small lists retain their original natural sizing.
    const stride = this.list.clientWidth && this.list.clientWidth < 400 ? 190 : 146;
    const window = this.window, focused = document.activeElement;
    // The store's fish array contains live row getters; snapshot IDs when the
    // membership changes so deleted rows cannot erase the previous anchor.
    const fishIds = window?.fishes === fishes ? window.ids : fishes.map(fish => fish.id);
    let anchor;
    const scrollTop = this.list.scrollTop;
    if (window?.ids.length && fishIds.length && (window.virtual !== virtual || window.stride !== stride || scrollTop > 0 && window.fishes !== fishes)) {
      const oldIndex = window.virtual ? Math.min(window.ids.length - 1, Math.max(0, Math.floor((scrollTop + 10) / window.stride))) :
        window.rows.findIndex(row => row.height > 0 && row.top + row.height > scrollTop);
      if (oldIndex >= 0) {
        const oldTop = window.virtual ? oldIndex * window.stride : window.rows[oldIndex].top;
        const index = fishIds.indexOf(window.ids[oldIndex]);
        anchor = { index: index < 0 ? Math.min(oldIndex, fishIds.length - 1) : index, offset: oldTop - scrollTop };
      }
    }
    // If the new card is shorter, keep at least its last pixel visible.
    const anchoredTop = (top, height) => Math.max(0, top - Math.max(anchor.offset, 1 - height));
    this.list.classList.toggle('virtualFishList', virtual);
    this.stage.style.height = virtual ? `${Math.max(0, fishes.length * stride - 10)}px` : '';
    if (virtual && anchor) this.list.scrollTop = anchoredTop(anchor.index * stride, stride - 10);
    const viewport = this.list.clientHeight || 600, overscan = 4;
    const start = virtual ? Math.max(0, Math.min(fishes.length - 1, Math.floor(this.list.scrollTop / stride)) - overscan) : 0;
    const end = virtual ? Math.min(fishes.length, start + Math.ceil(viewport / stride) + overscan * 2 + 1) : fishes.length;
    const visible = fishes.slice(start, end).map((fish, i) => ({ fish, index: start + i }));
    const focusedEntry = this.cards.get(focused?.dataset?.fish);
    if (virtual && focusedEntry?.card === focused) {
      const index = window?.fishes === fishes ? focusedEntry.index : fishes.findIndex(fish => fish.id === focused.dataset.fish);
      if (index >= 0 && index < start) visible.unshift({ fish: fishes[index], index });
      else if (index >= end) visible.push({ fish: fishes[index], index });
    }
    const ids = new Set(visible.map(({ fish }) => fish.id));
    for (const [id, entry] of this.cards) if (!ids.has(id)) { entry.card.remove(); this.cards.delete(id); }
    for (const { fish, index } of visible) {
      let entry = this.cards.get(fish.id);
      if (!entry) { entry = this.createCard(fish.id); this.cards.set(fish.id, entry); }
      entry.index = index;
      const cells = this.store.getFishCells(world, fish.id), status = this.store.getFishStatus(world, fish.id, now), illness = illnessOf(world.data, fish.id);
      entry.title.textContent = displayFishName(catalog.get(fish.id), identity); renderFishGender(entry.gender, catalog.get(fish.id)?.gender);
      entry.health.textContent = illness ? `抑郁 · 约${Math.max(0, ((illness.nextLossAt ?? illness.at + POPULATION.dissolveEvery) - now) / 60000).toFixed(0)}分钟后消散1字 · 需「乐」` : status.hungry ? '饥饿' : '未饥饿'; entry.health.classList.toggle('hungry', !!illness || status.hungry);
      renderBreeding(entry.breeding, world.breedingState(fish.id), now);
      entry.info.textContent = `${identity.nick} · ${shortFishId(fish.id)} · ${cells.length} 鱼元 · ${fish.birth ? '自然出生于' : '创建于'} ${fishDate.format(fish.created)}`;
      entry.metrics.textContent = `${personalityText(fish.id)} · 今日运动 ${status.trackedSince === undefined ? '待同步' : status.movement.toFixed(1) + ' 格'} · 近24小时进食 ${status.meals24} 颗`;
      if (entry.cells !== cells || entry.facing !== fish.facing) {
        const url = this.thumbnails.get(fish, cells); if (entry.url !== url) entry.img.src = entry.url = url;
        entry.cells = cells; entry.facing = fish.facing;
      }
      entry.card.style.top = virtual ? `${index * stride}px` : '';
      entry.card.style.height = virtual ? `${stride - 10}px` : '';
    }
    for (const [i, { fish }] of visible.entries()) {
      const card = this.cards.get(fish.id).card, before = this.stage.children[i];
      if (before !== card) this.stage.insertBefore(card, before || null);
    }
    if (focusedEntry?.card === focused && ids.has(focused.dataset.fish) && document.activeElement !== focused) focused.focus({ preventScroll: true });
    if (!virtual && anchor) {
      const card = this.stage.children[anchor.index];
      this.list.scrollTop = anchoredTop(card.offsetTop, card.offsetHeight);
    }
    // Natural card heights can reflow before ResizeObserver runs; remember the
    // previous small-list geometry rather than reading it after the resize.
    this.window = { fishes, ids: fishIds, virtual, stride, rows: virtual ? undefined : [...this.stage.children].map(card => ({ top: card.offsetTop, height: card.offsetHeight })) };
  }

  dispose() { this.observer?.disconnect(); this.list.removeEventListener('scroll', this.refresh); this.cards.clear(); this.list.replaceChildren(); this.stage.replaceChildren(); this.thumbnails.dispose(); this.world = this.identity = this.window = null; }
}

export function chatLine(message, authorNick) {
  const p = document.createElement('p'); p.className = 'message'; const n = document.createElement('span'); n.className = 'name'; n.textContent = authorNick(message.actor, message.body.nick); n.style.color = chatColor(hash(message.actor)); p.append(n, document.createTextNode(message.body.text)); return p;
}

export class ChatPanel {
  constructor({ authorNick }) { this.authorNick = authorNick; this.log = $('chatMessages'); this.entries = []; }
  invalidate(actor) { if (actor === undefined || this.entries.some(entry => entry.actor === actor)) this.dirty = true; }
  createEntry(message) { return { id: message.id, actor: message.actor, nick: message.body.nick, node: chatLine(message, this.authorNick) }; }
  render(world, olderChats, limit, count, earlier = false) {
    const changedWorld = this.world !== world;
    // Merges can update participant names without changing the message count.
    if (!changedWorld && !this.dirty && this.entries.some(entry => entry.node.firstElementChild.textContent !== this.authorNick(entry.actor, entry.nick))) this.invalidate();
    if (!this.dirty && !changedWorld && !earlier && this.count === count && this.limit === limit) return;
    const log = this.log, oldHeight = log.scrollHeight, oldTop = log.scrollTop, atBottom = oldHeight - oldTop - log.clientHeight < 24;
    const anchor = !atBottom && !earlier ? this.entries.find(entry => entry.node.offsetTop + entry.node.offsetHeight > oldTop) : undefined;
    const anchorOffset = anchor ? anchor.node.offsetTop - oldTop : 0;
    const messages = orderedChats({ ...olderChats, ...world.data.chats }).slice(-limit);
    $('loadEarlierChat').hidden = count <= limit;
    if (this.dirty || changedWorld || earlier) {
      this.entries = messages.map(message => this.createEntry(message));
      log.replaceChildren(...this.entries.map(entry => entry.node));
    } else {
      const existing = new Map(this.entries.map(entry => [entry.id, entry])), wanted = new Set(messages.map(message => message.id));
      for (const entry of this.entries) if (!wanted.has(entry.id)) entry.node.remove();
      this.entries = messages.map((message, index) => {
        const entry = existing.get(message.id) || this.createEntry(message), before = log.children[index];
        if (!before) log.append(entry.node);
        else if (before !== entry.node) log.insertBefore(entry.node, before);
        return entry;
      });
    }
    this.world = world; this.limit = limit; this.count = count; this.dirty = false;
    const retained = anchor && this.entries.find(entry => entry.id === anchor.id);
    log.scrollTop = earlier ? oldTop + log.scrollHeight - oldHeight : atBottom ? log.scrollHeight : retained ? retained.node.offsetTop - anchorOffset : oldTop;
  }
  dispose() { this.entries = []; this.world = null; this.log.replaceChildren(); }
}

export class PedigreePanel {
  constructor({ store, onObserve }) {
    this.store = store; this.onObserve = onObserve; this.root = $('pedigreeRoot'); this.tree = $('pedigreeTree'); this.selected = null;
    this.viewport = setupPedigreeViewport(this.tree, scale => {
      $('pedigreeZoomLevel').textContent = `${Math.round(scale * 100)}%`;
      $('pedigreeZoomOut').disabled = scale <= .25; $('pedigreeZoomIn').disabled = scale >= 2;
    });
    this.root.onchange = () => { this.select(this.root.value); this.render(this.world, this.identity); };
    this.zoomButtons = [$('pedigreeZoomIn'), $('pedigreeZoomOut'), $('pedigreeZoomReset')];
    this.zoomButtons[0].onclick = this.viewport.zoomIn; this.zoomButtons[1].onclick = this.viewport.zoomOut; this.zoomButtons[2].onclick = this.viewport.reset;
  }
  select(id) { this.selected = id; }
  render(world, identity) {
    if (!world || !identity) return;
    this.world = world; this.identity = identity;
    const catalog = this.store.getCatalog(world), version = this.store.catalogVersion;
    if (this.version !== version || this.nick !== identity.nick) {
      this.owned = [...catalog.values()].filter(entry => entry.actor === identity.actor).sort((a, b) => a.created - b.created || a.id.localeCompare(b.id));
    }
    if (!catalog.has(this.selected)) this.selected = (this.owned.find(entry => entry.alive) || this.owned[0])?.id;
    const heirloom = ancestralGlyph(world.data, this.selected), note = ancestralText(heirloom, id => displayFishName(catalog.get(id), identity));
    if (this.heirloom !== note) { $('pedigreeHeirloom').textContent = note; $('pedigreeHeirloom').hidden = !heirloom; this.heirloom = note; }
    if (this.version === version && this.drawn === this.selected && this.nick === identity.nick) return;
    this.version = version; this.drawn = this.selected; this.nick = identity.nick;
    const choices = this.owned.some(entry => entry.id === this.selected) || !catalog.has(this.selected) ? this.owned : [catalog.get(this.selected), ...this.owned];
    this.root.replaceChildren(...choices.map(entry => { const option = document.createElement('option'); option.value = entry.id; option.textContent = `${displayFishName(entry, identity)} · ${shortFishId(entry.id)}${entry.actor === identity.actor ? '' : ` · ${entry.nick || '自然鱼'}`}${entry.alive ? '' : '（已消失）'}`; return option; }));
    this.root.disabled = !choices.length; if (this.selected) this.root.value = this.selected;
    const scroll = { left: this.tree.scrollLeft, top: this.tree.scrollTop };
    const tree = drawPedigree(this.tree, catalog, this.selected, identity, this.onObserve);
    this.tree.style.height = `${Math.min(480, tree.height)}px`;
    $('pedigreeCount').textContent = tree.nodes.length ? `${tree.nodes.length} 条鱼 · ${tree.generations} 代` : '暂无鱼谱'; this.tree.scrollLeft = scroll.left; this.tree.scrollTop = scroll.top;
    this.viewport.refresh?.();
  }
  dispose() { this.viewport.dispose?.(); this.root.onchange = null; for (const button of this.zoomButtons) button.onclick = null; this.tree.replaceChildren(); this.root.replaceChildren(); this.world = this.identity = this.owned = null; }
}
