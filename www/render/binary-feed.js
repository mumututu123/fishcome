import { nearX, wrapX, worldKey } from '../geography.js';
import { predatorCells } from '../ambient-view.js';
import { shanghaiDay } from '../fish-status.js';

const HEADER = 25, RECORD = 16;

function poseHeader(buffer) {
  if (!(buffer instanceof ArrayBuffer) || buffer.byteLength < HEADER) return null;
  const view = new DataView(buffer);
  if (view.getUint32(0) !== 0x46435031 || view.getUint8(4) !== 0) return null;
  const count = view.getUint32(21, true);
  if (buffer.byteLength !== HEADER + count * RECORD) return null;
  const tick = Number(view.getBigUint64(5, true)), topologyRev = Number(view.getBigUint64(13, true));
  if (!Number.isSafeInteger(tick) || !Number.isSafeInteger(topologyRev)) return null;
  return { view, count, tick, topologyRev };
}

// Validate the whole frame before touching the live fish or output collections.
export function decodePoseFrame(buffer, fishOrder, fishesMap, outSwims, outSickIds) {
  const header = poseHeader(buffer);
  if (!header || header.count > fishOrder.length) return null;
  const { view, count, tick, topologyRev } = header;
  const lookup = fishesMap instanceof Map ? id => fishesMap.get(id) : id => fishesMap[id];
  const seen = new Uint8Array(fishOrder.length);
  for (let off = HEADER, end = HEADER + count * RECORD; off < end; off += RECORD) {
    const index = view.getUint32(off, true);
    if (index >= fishOrder.length || seen[index] || !lookup(fishOrder[index]) ||
        !Number.isFinite(view.getFloat32(off + 4, true)) || !Number.isFinite(view.getFloat32(off + 8, true))) return null;
    seen[index] = 1;
  }
  outSwims.clear();
  outSickIds.clear();
  for (let off = HEADER, end = HEADER + count * RECORD; off < end; off += RECORD) {
    const id = fishOrder[view.getUint32(off, true)], fish = lookup(id);
    fish.x = view.getFloat32(off + 4, true);
    fish.y = view.getFloat32(off + 8, true);
    fish.facing = view.getInt8(off + 12);
    const trail = view.getUint8(off + 13);
    if (trail !== 4) outSwims.set(id, trail);
    if (view.getUint16(off + 14, true) & 1) outSickIds.add(id);
  }
  return { tick, topologyRev };
}

const record = rows => Array.isArray(rows) ? Object.fromEntries(rows.map(row => [row.id, row])) : rows ?? {};
const tables = ['scenes', 'ops', 'breeding', 'contacts', 'travel', 'participants', 'chats', 'chatSources', 'origins', 'archivedCatalog'];

export class NativeWorldAdapter {
  constructor(state) { if (state) this.hydrate(state); }

  hydrate(state) {
    const terrainDepths = state.terrainDepths;
    const data = {
      protocol: 1, roots: state.roots ?? {}, terrain: { version: 1, seed: state.terrainSeed, createdAt: state.terrainCreatedAt, depths: terrainDepths },
      tick: state.tick, seaweedHour: state.seaweedHour ?? 0, bubbleMinute: state.bubbleMinute ?? 0, contactAt: state.contactAt ?? 0,
      notices: state.notices ?? [], terrainDepths, monument: state.monument,
      fishes: record(state.fishes), chars: record(state.cells),
      pendingChatGlyphs: state.pendingChatGlyphs ?? 0, bubbles: state.bubbleSources ?? {},
      ecology: state.ecology, population: { ...state.population, illnesses: state.population?.illnesses ?? {}, predators: state.population?.predators ?? {} },
      rocks: record(state.rocks), life: state.life ?? {}, legends: state.legends ?? {},
      archives: state.archives ?? { version: 1, at: 0, chunks: {} },
    };
    for (const field of tables) data[field] = state[field] ?? {};
    this.data = data;
    this.fishOrder = state.fishOrder ?? Object.keys(data.fishes).sort();
    this.serverCounts = state.counts;
    this.serverWallet = state.wallet;
    this.sickFishIds = new Set(state.sickFishIds ?? []);
    this.swims = new Map();
    this.dirty = true;
    this.placement = undefined;
    this.activeBreeding = new Map();
    for (const breeding of Object.values(data.breeding)) if (breeding.status === 'active') {
      this.activeBreeding.set(breeding.male, breeding);
      this.activeBreeding.set(breeding.female, breeding);
    }
    this.groups = new Map();
    for (const cell of Object.values(data.chars)) {
      if (cell.kind !== 'fish') continue;
      let group = this.groups.get(cell.entity);
      if (!group) this.groups.set(cell.entity, group = []);
      group.push(cell);
    }
  }

  applyPose(buffer) {
    const prevTick = this.data.tick ?? 0;
    const result = decodePoseFrame(buffer, this.fishOrder, this.data.fishes, this.swims, this.sickFishIds);
    if (!result) return null;
    if (result.tick > prevTick && this.swims.size) {
      const day = shanghaiDay(result.tick);
      for (const [id, trail] of this.swims) {
        const dx = trail % 3 - 1, dy = Math.floor(trail / 3) - 1;
        const step = dx && dy ? Math.SQRT2 : 1;
        let travel = this.data.travel[id];
        if (!travel) {
          const fish = this.data.fishes[id];
          travel = this.data.travel[id] = { since: fish?.created ?? result.tick, days: {} };
        }
        travel.days ||= {};
        travel.days[day] = (travel.days[day] || 0) + step;
      }
    }
    this.data.tick = result.tick;
    this.placement = undefined;
    return result;
  }

  get id() { return this.roots.sort()[0]; }
  get roots() { return Object.keys(this.data.roots); }
  get monument() { return this.data.monument; }
  floorAt(x) { return this.data.terrainDepths[Math.floor(wrapX(x))]; }
  waterAt(x, y) { return Number.isFinite(x) && Number.isFinite(y) && y >= 0 && y < this.floorAt(x); }
  counts() { return { ...this.serverCounts }; }
  wallet() { return this.serverWallet; }
  fishOrigin(id) {
    const origin = this.data.origins[id];
    if (origin) return origin;
    const op = this.data.ops[id];
    if (op?.kind === 'fish') return { id, actor: op.actor, nick: op.nick, name: op.name, gender: op.gender, created: op.t, size: op.cells?.length };
    const birth = typeof id === 'string' && id.startsWith('born:') ? this.data.breeding[id.slice(5)] : undefined;
    if (birth?.status === 'born' && birth.baby?.id === id) return birth.baby;
    return this.data.archivedCatalog[id];
  }
  myFishes(actor) {
    return Object.values(this.data.fishes).filter(fish => (this.fishOrigin(fish.id)?.actor ?? fish.actor) === actor)
      .sort((a, b) => a.created - b.created || a.id.localeCompare(b.id));
  }
  breedingState(id) { return this.activeBreeding.get(id); }

  swimVelocities(id, getCells = fishId => this.groups.get(fishId) ?? []) {
    const breeding = this.breedingState(id);
    let n = 0, minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
    const include = (x, y) => {
      n++; minX = Math.min(minX, x); maxX = Math.max(maxX, x);
      minY = Math.min(minY, y); maxY = Math.max(maxY, y);
    };
    if (breeding && this.data.fishes[breeding.male] && this.data.fishes[breeding.female]) {
      const ref = this.data.fishes[breeding.male].x;
      for (const parent of [breeding.male, breeding.female]) {
        const fish = this.data.fishes[parent];
        for (const cell of getCells(parent)) include(nearX(fish.x + fish.facing * cell.x, ref), fish.y + cell.y);
      }
    } else for (const cell of getCells(id)) include(cell.x, cell.y);
    return n ? { x: 2 * (maxX - minX + 1) / n, y: 2 * (maxY - minY + 1) / n } : { x: 0, y: 0 };
  }

  sceneryMap() {
    const scenery = new Map();
    for (const cell of Object.values(this.data.chars)) {
      if (cell.kind !== 'scene') continue;
      const scene = this.data.scenes[cell.entity];
      if (scene) scenery.set(worldKey(scene.x + cell.x, scene.y + cell.y), scene.id ?? cell.entity);
    }
    for (const rock of Object.values(this.data.rocks)) scenery.set(worldKey(rock.x, rock.y), rock.id);
    for (const predator of Object.values(this.data.population.predators)) {
      for (const cell of predatorCells(predator)) scenery.set(worldKey(cell.x, cell.y), predator.id);
    }
    return scenery;
  }

  canOccupy(fish, cells) {
    // Build once per pose/state, only while a placement is being previewed.
    if (!this.placement) {
      const blocked = new Set(this.sceneryMap().keys()), occupants = new Map();
      for (const cell of Object.values(this.data.chars)) {
        if (cell.kind === 'food' || cell.kind === 'seaweed') blocked.add(worldKey(cell.x, cell.y));
        if (cell.kind === 'fish') {
          const owner = this.data.fishes[cell.entity];
          if (!owner) continue;
          const key = worldKey(owner.x + owner.facing * cell.x, owner.y + cell.y);
          if (!occupants.has(key)) occupants.set(key, new Set());
          occupants.get(key).add(cell.entity);
        }
      }
      this.placement = { blocked, occupants };
    }
    const { blocked, occupants } = this.placement, seen = new Set();
    for (const cell of cells) {
      const x = fish.x + fish.facing * cell.x, y = fish.y + cell.y, key = worldKey(x, y);
      if (!this.waterAt(x, y) || blocked.has(key) || seen.has(key)) return false;
      for (const occupant of occupants.get(key) ?? []) if (occupant !== fish.id) return false;
      seen.add(key);
    }
    return true;
  }

  serialize() { return structuredClone(this.data); }
}

export class BinaryFeed {
  constructor({ token, profileId = 'default', url, WebSocket: Socket = globalThis.WebSocket, fetch: request = globalThis.fetch.bind(globalThis),
    refreshMeta, onReconnect, onState, onPose, onError } = {}) {
    this.token = token;
    this.profileId = profileId || 'default';
    const wsPath = this.profileId === 'default' ? '/ws' : '/ws?profile=' + encodeURIComponent(this.profileId);
    this.url = url ?? (globalThis.location.protocol === 'https:' ? 'wss://' : 'ws://') + globalThis.location.host + wsPath;
    this.Socket = Socket;
    this.fetch = request;
    Object.assign(this, { refreshMeta, onReconnect, onState, onPose, onError });
    this.world = new NativeWorldAdapter();
    this.identity = {};
    this.peers = {};
    this.histories = {};
    this.pending = new Map();
    this.nextID = 0;
    this.retryDelay = 300;
    this.closed = false;
    this.connectedOnce = false;
    this.reconnecting = false;
    this.refreshing = null;
  }

  withProfile(path) {
    if (!this.profileId || this.profileId === 'default') return path;
    return path + (path.includes('?') ? '&' : '?') + 'profile=' + encodeURIComponent(this.profileId);
  }

  async refreshToken() {
    if (!this.refreshMeta) return this.token;
    if (!this.refreshing) {
      this.refreshing = Promise.resolve().then(() => this.refreshMeta()).then(next => {
        if (next?.token) this.token = next.token;
        return this.token;
      }).finally(() => { this.refreshing = null; });
    }
    return this.refreshing;
  }

  start() {
    if (!this.ready) {
      this.ready = new Promise((resolve, reject) => { this.resolveReady = resolve; this.rejectReady = reject; });
      this.connect();
    }
    return this.ready;
  }

  connect() {
    if (this.closed) return;
    let socket;
    try { socket = new this.Socket(this.url); }
    catch (error) { this.onError?.(error); this.reconnect(); return; }
    this.socket = socket;
    socket.binaryType = 'arraybuffer';
    let hello = false, hasState = false, queue;
    socket.addEventListener('open', () => {
      if (this.socket !== socket || this.closed) return;
      this.ping = setInterval(() => {
        if (socket.readyState === 1) socket.send(JSON.stringify({ kind: 'ping' }));
      }, 15000);
    });
    const receive = data => {
      if (this.closed || this.socket !== socket) return;
      if (typeof data !== 'string') {
        const header = poseHeader(data);
        if (!hasState || !header || header.topologyRev !== this.topologyRev) return;
        const decoded = this.world.applyPose(data);
        if (decoded) this.onPose?.({ ...decoded, swims: this.world.swims, sickFishIds: this.world.sickFishIds, receivedAt: performance.now() });
        return;
      }
      const msg = JSON.parse(data);
      switch (msg.kind) {
        case 'hello':
          hello = true;
          this.identity = { ...this.identity, actor: msg.actor, nick: msg.nick };
          this.nodeId = msg.nodeId; this.leaderId = msg.leaderId;
          this.topologyRev = msg.topologyRev;
          socket.send(JSON.stringify({ kind: 'subscribe' }));
          break;
        case 'state': {
          if (!hello) break;
          const state = msg.state;
          this.world.hydrate(state);
          hasState = true;
          this.topologyRev = state.topologyRev;
          this.identity = { actor: state.actor, nick: state.nick, remainder: state.remainder };
          this.peers = state.peers ?? {};
          this.nodeId = this.peers.nodeId ?? this.nodeId;
          this.leaderId = this.peers.leaderId ?? this.leaderId;
          this.histories = state.histories ?? {};
          this.onlineSeconds = state.onlineSeconds;
          this.lastOnlineAt = state.lastOnlineAt;
          this.retryDelay = 300;
          const reconnected = this.connectedOnce && this.reconnecting;
          this.connectedOnce = true;
          this.reconnecting = false;
          this.onState?.(this.world);
          this.resolveReady?.(this.world);
          if (reconnected) {
            Promise.resolve(this.refreshToken()).catch(() => {}).finally(() => {
              if (!this.closed) this.onReconnect?.();
            });
          }
          break;
        }
        case 'pong':
          this.onlineSeconds = msg.onlineSeconds; this.lastOnlineAt = msg.lastOnlineAt;
          break;
        case 'reply': {
          const waiter = this.pending.get(msg.id);
          if (!waiter) break;
          this.pending.delete(msg.id);
          if (msg.ok) waiter.resolve(msg.result);
          else waiter.reject(new Error(msg.error || 'World command failed'));
          break;
        }
      }
    };
    const safeReceive = data => { try { receive(data); } catch (error) { this.onError?.(error); } };
    socket.addEventListener('message', event => {
      // Blob conversion is asynchronous; keep following messages in wire order.
      if (queue || event.data instanceof Blob) {
        const next = (queue ?? Promise.resolve()).then(async () => safeReceive(event.data instanceof Blob ? await event.data.arrayBuffer() : event.data));
        queue = next;
        next.catch(error => this.onError?.(error)).finally(() => { if (queue === next) queue = undefined; });
      } else safeReceive(event.data);
    });
    socket.addEventListener('close', () => {
      if (this.socket !== socket) return;
      this.socket = undefined;
      clearInterval(this.ping);
      if (this.connectedOnce) this.reconnecting = true;
      this.rejectPending(new Error('World connection closed'));
      this.reconnect();
    });
    socket.addEventListener('error', () => { if (this.socket === socket) socket.close(); });
  }

  reconnect() {
    if (this.closed) return;
    this.retryTimer = setTimeout(() => {
      if (this.closed) return;
      Promise.resolve(this.refreshToken()).catch(() => {}).finally(() => {
        if (!this.closed) this.connect();
      });
    }, this.retryDelay);
    this.retryDelay = Math.min(5000, this.retryDelay * 2);
  }

  rejectPending(error) {
    for (const waiter of this.pending.values()) waiter.reject(error);
    this.pending.clear();
  }

  close() {
    this.closed = true;
    clearInterval(this.ping); clearTimeout(this.retryTimer);
    this.socket?.close(); this.socket = undefined;
    const error = new Error('World connection closed');
    this.rejectPending(error);
    this.rejectReady?.(error);
  }

  sendCommand(command, body = {}) {
    if (this.socket?.readyState !== 1) return this.worldPost(command, body);
    const id = String(++this.nextID);
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      try { this.socket.send(JSON.stringify({ kind: 'command', id, command, body })); }
      catch (error) { this.pending.delete(id); reject(error); }
    });
  }

  async request(path, { body, raw = false, text = false, bodyToken = false, retried = false } = {}) {
    const send = () => {
      const headers = { 'X-Fishcome-Token': this.token };
      const init = { method: body === undefined ? 'GET' : 'POST', headers };
      if (body !== undefined) {
        headers['Content-Type'] = 'application/json';
        init.body = raw ? body : JSON.stringify(bodyToken ? { ...body, token: this.token } : body);
      }
      return this.fetch(path, init);
    };
    let response = await send();
    if (response.status === 403 && !retried && this.refreshMeta) {
      const prev = this.token;
      await this.refreshToken().catch(() => {});
      if (this.token && this.token !== prev) {
        return this.request(path, { body, raw, text, bodyToken, retried: true });
      }
    }
    if (text && response.ok) return response.text();
    const value = await response.json();
    if (!response.ok || value?.ok === false) throw new Error(value?.error || 'World request failed (' + response.status + ')');
    return value;
  }

  async worldPost(command, body) { return (await this.request(this.withProfile('/local/world/' + command), { body })).result; }
  preview(body) { return this.worldPost('preview', body); }
  async getArchive(id) { return (await this.request(this.withProfile('/local/world/archive?id=' + encodeURIComponent(id)))).encoded; }
  getPeers() { return this.request(this.withProfile('/local/world/peers')); }
  getDiagnostics() { return this.request(this.withProfile('/local/world/diagnostics')); }
  repairDiagnostics() { return this.worldPost('diagnostics/repair', {}); }
  exportBackup() { return this.request(this.withProfile('/local/world/backup'), { text: true }); }
  async importBackup(rawText) { return (await this.request(this.withProfile('/local/world/backup/import'), { body: rawText, raw: true })).result; }
  local(action, body = {}) { return this.request('/local/' + action, { body: { ...body, node: this.nodeId }, bodyToken: true }); }
}
