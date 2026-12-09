import { displayFishName, familyTree } from './fish-profile.js';
const NS = 'http://www.w3.org/2000/svg';
const viewports = new WeakMap();
export function setupPedigreeViewport(container, onZoom) {
  const state = { scale: 1, selected: null, canvas: null, stage: null, onZoom };
  viewports.set(container, state);
  const listeners = [];
  const listen = (type, callback, options) => { container.addEventListener(type, callback, options); listeners.push(() => container.removeEventListener(type, callback, options)); };
  const refresh = () => state.refresh?.();
  const observer = globalThis.ResizeObserver ? new ResizeObserver(refresh) : null;
  observer?.observe(container);
  listen('scroll', refresh);
  listen('keydown', event => state.keydown?.(event));
  listen('focusin', event => state.focusin?.(event));
  function zoom(scale, point) {
    if (!state.canvas) return;
    const next = Math.min(2, Math.max(.25, scale)), previous = state.scale;
    const x = point?.x ?? container.clientWidth / 2, y = point?.y ?? container.clientHeight / 2;
    const oldOffset = state.stage.offsetLeft;
    const worldX = (container.scrollLeft + x - oldOffset) / previous, worldY = (container.scrollTop + y) / previous;
    state.scale = next; updatePedigreeScale(state);
    container.scrollLeft = worldX * next + state.stage.offsetLeft - x;
    container.scrollTop = worldY * next - y;
    refresh();
  }
  listen('wheel', event => {
    if (!state.canvas) return;
    event.preventDefault();
    const rect = container.getBoundingClientRect(), delta = event.deltaY * (event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? container.clientHeight : 1);
    zoom(state.scale * Math.exp(-Math.max(-200, Math.min(200, delta)) * .002), { x: event.clientX - rect.left - container.clientLeft, y: event.clientY - rect.top - container.clientTop });
  }, { passive: false });
  let drag = null, suppressClick = false;
  listen('pointerdown', event => {
    const rect = container.getBoundingClientRect();
    if (event.button !== 0 || !state.canvas || event.clientX - rect.left >= container.clientWidth + container.clientLeft || event.clientY - rect.top >= container.clientHeight + container.clientTop) return;
    suppressClick = false;
    drag = { id: event.pointerId, x: event.clientX, y: event.clientY, left: container.scrollLeft, top: container.scrollTop, moved: false };
  });
  listen('pointermove', event => {
    if (!drag || drag.id !== event.pointerId) return;
    if (!drag.moved && Math.hypot(event.clientX - drag.x, event.clientY - drag.y) < 5) return;
    if (!drag.moved) { drag.moved = true; container.setPointerCapture(event.pointerId); container.classList.add('panning'); }
    container.scrollLeft = drag.left - (event.clientX - drag.x); container.scrollTop = drag.top - (event.clientY - drag.y);
  });
  listen('pointerleave', () => { if (drag && !drag.moved) drag = null; });
  const endDrag = event => {
    if (!drag || drag.id !== event.pointerId) return;
    suppressClick = drag.moved; drag = null; container.classList.remove('panning');
    if (container.hasPointerCapture(event.pointerId)) container.releasePointerCapture(event.pointerId);
  };
  listen('pointerup', endDrag); listen('pointercancel', endDrag); listen('lostpointercapture', endDrag);
  listen('click', event => { if (suppressClick) { event.preventDefault(); event.stopPropagation(); suppressClick = false; } }, true);
  return { zoomIn: () => zoom(state.scale * 1.2), zoomOut: () => zoom(state.scale / 1.2), reset: () => zoom(1), refresh,
    dispose() { observer?.disconnect(); for (const stop of listeners) stop(); if (drag) endDrag({ pointerId: drag.id }); state.refresh = state.keydown = state.focusin = state.canvas = state.stage = null; viewports.delete(container); } };
}
function updatePedigreeScale(state) {
  state.canvas.style.transform = `scale(${state.scale})`;
  state.stage.style.width = `${state.width * state.scale}px`; state.stage.style.height = `${state.height * state.scale}px`;
  state.onZoom?.(state.scale);
}
export function drawPedigree(container, catalog, selected, identity, onObserve) {
  const previousFocus = container.contains(document.activeElement) ? document.activeElement?.dataset?.lineageFish : undefined;
  const tree = familyTree(catalog, selected); container.replaceChildren();
  const state = viewports.get(container);
  if (state) { state.refresh = state.keydown = state.focusin = state.canvas = state.stage = null; if (state.selected !== selected) state.scale = 1; state.selected = selected; state.onZoom?.(state.scale); }
  if (!tree.nodes.length) { const empty = document.createElement('p'); empty.className = 'quiet'; empty.textContent = tree.error || '还没有属于你的鱼，造鱼后就能查看鱼谱。'; container.append(empty); return tree; }
  const canvas = document.createElement('div'); canvas.className = 'pedigreeCanvas'; canvas.style.width = `${tree.width}px`; canvas.style.height = `${tree.height}px`; canvas.setAttribute('role', 'group'); canvas.setAttribute('aria-label', '鱼的家谱，父母在上，后代在下');
  const svg = document.createElementNS(NS, 'svg'); svg.setAttribute('width', tree.width); svg.setAttribute('height', tree.height); svg.setAttribute('aria-hidden', 'true');
  const nodes = new Map(tree.nodes.map(node => [node.id, node]));
  const paths = [];
  function line(x1, y1, x2, y2) {
    paths.push({ left: Math.min(x1, x2), right: Math.max(x1, x2), top: Math.min(y1, y2), bottom: Math.max(y1, y2), create: () => {
      const path = document.createElementNS(NS, 'path'); path.setAttribute('d', `M ${x1} ${y1} L ${x2} ${y2}`); return path;
    } });
  }
  for (const family of tree.families) {
    const parents = family.parents.map(id => nodes.get(id)), children = family.children.map(id => nodes.get(id)), px = parents.map(node => node.x + 84), cx = children.map(node => node.x + 84);
    const joinY = Math.max(...parents.map(node => node.y + 108)) + 22, branchY = Math.min(...children.map(node => node.y)) - 18, mid = px.reduce((a, b) => a + b, 0) / px.length;
    for (const parent of parents) line(parent.x + 84, parent.y + 108, parent.x + 84, joinY);
    line(Math.min(...px), joinY, Math.max(...px), joinY); line(mid, joinY, mid, branchY);
    line(Math.min(mid, ...cx), branchY, Math.max(mid, ...cx), branchY);
    for (const child of children) line(child.x + 84, branchY, child.x + 84, child.y);
  }
  canvas.append(svg);
  const labels = Array.from({ length: tree.generations }, (_, generation) => ({ left: 0, right: tree.width, top: generation * 156 + 8, bottom: generation * 156 + 28, create: () => {
    const label = document.createElement('span'); label.className = 'pedigreeGeneration'; label.style.top = `${generation * 156 + 8}px`; label.textContent = `第 ${generation + 1} 代`; return label;
  } }));
  const culled = tree.nodes.length > 100;
  function createButton(node) {
    const button = document.createElement('button'), title = document.createElement('strong'), sex = document.createElement('span'), owner = document.createElement('span'), status = document.createElement('span');
    const name = node.missing ? '血缘记录缺失' : displayFishName(node, identity), mine = node.actor === identity.actor;
    button.type = 'button'; button.className = `pedigreeFish${mine ? ' mine' : ''}${node.alive ? '' : ' departed'}${node.id === selected ? ' selected' : ''}`; button.dataset.lineageFish = node.id; button.style.left = `${node.x}px`; button.style.top = `${node.y}px`; button.disabled = !node.alive && !culled;
    if (!node.alive && culled) button.setAttribute('aria-disabled', 'true');
    title.textContent = name; sex.className = `fishGender ${node.gender || ''}`; sex.textContent = node.gender === 'male' ? '♂ 公' : node.gender === 'female' ? '♀ 母' : '性别未记录';
    owner.className = 'pedigreeOwner'; owner.textContent = mine ? `${identity.nick} · 我的鱼` : node.nick || '作者记录缺失'; status.className = 'pedigreeStatus'; const shortId = node.id.startsWith('born:') ? node.id.slice(-6) : node.id.slice(0, 6); status.textContent = node.missing ? '记录缺失' : `${node.alive ? '存活' : '已消失'} · ${shortId}`;
    button.setAttribute('aria-label', `${name}，${sex.textContent}，${owner.textContent}，${status.textContent}`); if (node.id === selected) button.setAttribute('aria-current', 'true');
    button.append(title, sex, owner, status); button.onclick = () => { if (node.alive) onObserve(node.id); }; return button;
  }
  const buttons = tree.nodes.map(node => ({ left: node.x, right: node.x + 168, top: node.y, bottom: node.y + 108, create: () => createButton(node) }));
  const indices = new Map(tree.nodes.map((node, i) => [node.id, i])), selectedIndex = indices.get(selected);
  const stage = document.createElement('div'); stage.className = 'pedigreeStage'; stage.append(canvas); container.append(stage);
  if (state) { Object.assign(state, { canvas, stage, width: tree.width, height: tree.height }); updatePedigreeScale(state); }
  else { stage.style.width = `${tree.width}px`; stage.style.height = `${tree.height}px`; }

  // Keep logical order even when cards mount on opposite sides of the viewport.
  // Inserting only new nodes never disconnects a surviving focused button.
  function mount(items, target, rect, keep = new Set()) {
    let next = null;
    for (let i = items.length - 1; i >= 0; i--) {
      const item = items[i];
      const visible = !rect || keep.has(i) || (item.node && item.node === document.activeElement) ||
        (item.right >= rect.left && item.left <= rect.right && item.bottom >= rect.top && item.top <= rect.bottom);
      if (visible && !item.node) { item.node = item.create(); target.insertBefore(item.node, next); }
      else if (!visible && item.node) { item.node.remove(); item.node = null; }
      if (item.node) next = item.node;
    }
  }
  const focusedIndex = () => indices.get(document.activeElement?.dataset?.lineageFish);
  function refresh(targetIndex) {
    const scale = state?.scale ?? 1, margin = 196;
    const left = (container.scrollLeft - stage.offsetLeft) / scale, top = container.scrollTop / scale;
    const rect = culled ? { left: left - margin, top: top - margin, right: left + (container.clientWidth || 800) / scale + margin, bottom: top + (container.clientHeight || 480) / scale + margin } : null;
    const keep = new Set();
    for (const index of [selectedIndex, focusedIndex(), targetIndex]) if (index !== undefined) for (const neighbor of [index - 1, index, index + 1]) keep.add(neighbor);
    mount(paths, svg, rect); mount(labels, canvas, rect); mount(buttons, canvas, rect, keep);
  }
  function reveal(index) {
    const item = buttons[index], scale = state?.scale ?? 1;
    const left = item.left * scale + stage.offsetLeft, right = item.right * scale + stage.offsetLeft;
    const top = item.top * scale, bottom = item.bottom * scale;
    const width = container.clientWidth, height = container.clientHeight;
    if (left < container.scrollLeft || right - left > width) container.scrollLeft = left;
    else if (right > container.scrollLeft + width) container.scrollLeft = right - width;
    if (top < container.scrollTop || bottom - top > height) container.scrollTop = top;
    else if (bottom > container.scrollTop + height) container.scrollTop = bottom - height;
  }
  function focus(index) {
    reveal(index); refresh(index);
    buttons[index].node.focus({ preventScroll: true });
    refresh();
  }
  function vertical(index, direction, page = false) {
    const item = buttons[index], step = page ? container.clientHeight / (state?.scale ?? 1) : 156;
    const target = item.top + direction * step;
    let best = index, distance = Infinity, horizontal = Infinity;
    for (const [i, other] of buttons.entries()) {
      if ((other.top - item.top) * direction <= 0) continue;
      const dy = Math.abs(other.top - target), dx = Math.abs(other.left - item.left);
      if (dy < distance || dy === distance && dx < horizontal) { best = i; distance = dy; horizontal = dx; }
    }
    return best;
  }
  function keydown(event) {
    const current = indices.get(event.target?.dataset?.lineageFish);
    if (current === undefined && event.target !== container) return;
    const index = current ?? selectedIndex ?? 0, last = buttons.length - 1, key = event.key;
    let next;
    if (key === 'Tab') {
      if (event.shiftKey && (current === undefined || index === 0) || !event.shiftKey && current === last) return;
      next = current === undefined ? 0 : index + (event.shiftKey ? -1 : 1);
    } else if (key === 'Home') next = 0;
    else if (key === 'End') next = last;
    else if (key === 'ArrowLeft' || key === 'ArrowRight') {
      const direction = key === 'ArrowLeft' ? -1 : 1, item = buttons[index];
      let distance = Infinity;
      for (const [i, other] of buttons.entries()) if (other.top === item.top && (other.left - item.left) * direction > 0) {
        const dx = Math.abs(other.left - item.left); if (dx < distance) { next = i; distance = dx; }
      }
      next ??= Math.min(last, Math.max(0, index + direction));
    } else if (key === 'ArrowUp' || key === 'ArrowDown' || key === 'PageUp' || key === 'PageDown') {
      const direction = key.endsWith('Up') ? -1 : 1, page = key.startsWith('Page');
      next = vertical(index, direction, page);
      if (page && next === index) next = Math.min(last, Math.max(0, index + direction * Math.max(1, Math.floor(container.clientWidth / (196 * (state?.scale ?? 1))))));
    } else return;
    event.preventDefault(); focus(next);
  }
  if (state && culled) {
    state.refresh = refresh; state.keydown = keydown;
    state.focusin = event => { const index = indices.get(event.target?.dataset?.lineageFish); if (index !== undefined) { reveal(index); refresh(); } };
  }
  refresh();
  if (previousFocus !== undefined && indices.has(previousFocus)) {
    const index = indices.get(previousFocus); refresh(index); buttons[index].node?.focus({ preventScroll: true });
  }
  return tree;
}
