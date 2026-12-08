import { sceneryCount } from '../engine.js';
import { fishStatus } from '../fish-status.js';
import { fishCatalog } from '../fish-profile.js';

const emptyCells = Object.freeze([]);

export class SeaViewStore {
  #catalogVersion = 0;
  #membershipVersion = 0;
  get catalogVersion() { if (this.world) this.ensure(this.world); return this.#catalogVersion; }
  get membershipVersion() { if (this.world) this.ensure(this.world); return this.#membershipVersion; }

  constructor() {
    this.wallets = new Map();
    this.memberships = new Map();
  }

  bindWorld(world, actor) {
    if (this.world === world && this.data === world.data && this.actor === actor) { this.ensure(world); return; }
    this.resetWorld(world, actor);
  }

  resetWorld(world, actor = this.actor) {
    this.world = world; this.data = world.data; this.actor = actor;
    this.reset();
  }

  ensure(world) {
    if (this.world !== world || this.data !== world.data) { this.bindWorld(world, this.actor); return; }
    if (this.archive !== world.archives || this.archiveRevision !== world.archives?.revision) this.applyChanges(world, { archives: true });
  }

  reset() {
    this.archive = this.world?.archives; this.archiveRevision = this.archive?.revision;
    this.bornBreeding = new Set();
    for (const [id, record] of Object.entries(this.world?.data.breeding || {})) if (record.status === 'born') this.bornBreeding.add(id);
    this.knownFish = this.catalog = this.groups = this.sceneGroups = this.cellIndex = this.counts = this.sceneCount = undefined; this.meals = this.cellMeals = undefined;
    this.wallets.clear(); this.memberships.clear(); this.ownedCounts = undefined;
    this.#catalogVersion++; this.#membershipVersion++;
  }

  applyChanges(world, { fishes, chars, ops, breeding, scenes, archives, participants }) {
    const archiveChanged = archives || this.archive !== world.archives || this.archiveRevision !== world.archives?.revision;
    if (archiveChanged) { this.archive = world.archives; this.archiveRevision = this.archive?.revision; }
    const membershipChanged = fishes && (fishes.addedCount || fishes.removedCount || fishes.remove?.length ||
      (fishes.addedCount === undefined && fishes.set?.some(([id]) => !this.knownFish?.has(id))));
    const liveOp = id => !!world.data.fishes[id];
    const originsChanged = ops && (ops.remove?.some(liveOp) || ops.set?.some(([id]) => liveOp(id)));
    // Only completed birth certificates affect these views. Changes arrive after
    // the rows were applied, so retain their previous born status by ID.
    let birthChanged = false;
    for (const id of breeding?.remove || []) if (this.bornBreeding.delete(id)) birthChanged = true;
    for (const [id, record] of breeding?.set || []) {
      const wasBorn = this.bornBreeding.delete(id);
      if (record?.status === 'born') { this.bornBreeding.add(id); birthChanged = true; }
      else if (wasBorn) birthChanged = true;
    }
    if (membershipChanged || ops || birthChanged || archiveChanged || participants) {
      this.catalog = this.ownedCounts = undefined; this.#catalogVersion++;
    }
    if (membershipChanged || originsChanged || birthChanged || archiveChanged) {
      this.memberships.clear(); this.#membershipVersion++;
    }
    if (membershipChanged) {
      this.counts = undefined;
      if (this.knownFish) {
        for (const id of fishes.remove || []) this.knownFish.delete(id);
        if (fishes.addedCount || fishes.addedCount === undefined) for (const [id] of fishes.set || []) this.knownFish.add(id);
      }
    }
    if (scenes || archiveChanged || ops?.set?.some(([id, op]) => op.kind === 'scene' || world.data.scenes[id]) || ops?.remove?.some(id => world.data.scenes[id])) this.counts = this.sceneCount = undefined;
    if (ops || birthChanged || archiveChanged) this.wallets.clear();
    if (chars && this.cellIndex) this.updateCells(chars);
  }

  getCatalog(world) {
    this.ensure(world);
    this.knownFish ??= new Set(Object.keys(world.data.fishes));
    const data = world.data;
    return this.catalog ??= fishCatalog(data.origins
      ? { ...data, archivedCatalog: { ...data.archivedCatalog, ...data.origins } }
      : data);
  }

  getMyFishes(world, actor) {
    this.ensure(world);
    if (!this.memberships.has(actor)) {
      // Cache membership/order, not stale poses.
      const ids = world.myFishes(actor).map(fish => fish.id);
      const fishes = new Array(ids.length);
      for (const [i, id] of ids.entries()) Object.defineProperty(fishes, i, { enumerable: true, get: () => world.data.fishes[id] });
      this.memberships.set(actor, fishes);
      this.knownFish ??= new Set(Object.keys(world.data.fishes));
    }
    return this.memberships.get(actor);
  }

  getOwnedCount(world, actor) {
    const catalog = this.getCatalog(world);
    if (!this.ownedCounts) {
      this.ownedCounts = new Map();
      for (const entry of catalog.values()) this.ownedCounts.set(entry.actor, (this.ownedCounts.get(entry.actor) || 0) + 1);
    }
    return this.ownedCounts.get(actor) || 0;
  }

  indexCells(world) {
    this.ensure(world);
    if (this.cellIndex) return;
    this.groups = new Map(); this.sceneGroups = new Map(); this.cellIndex = new Map(); this.meals = new Map(); this.cellMeals = new Map();
    for (const cell of Object.values(world.data.chars)) { this.addCell(cell); this.addMeals(cell); }
  }

  addCell(cell, changed = false) {
    const groups = cell.kind === 'fish' ? this.groups : cell.kind === 'scene' ? this.sceneGroups : null;
    if (!groups) return;
    this.cellIndex.set(cell.id, cell);
    const body = groups.get(cell.entity);
    if (body && !changed) body.push(cell); else groups.set(cell.entity, [...(body || []), cell]);
  }

  updateCells(change) {
    // Only changed fish/scene bodies are touched; food and grass never rescan the sea.
    const remove = id => {
      const old = this.cellIndex.get(id); if (!old) return;
      const groups = old.kind === 'fish' ? this.groups : this.sceneGroups;
      const body = groups.get(old.entity).filter(cell => cell.id !== id);
      if (body.length) groups.set(old.entity, body); else groups.delete(old.entity);
      this.cellIndex.delete(id);
    };
    for (const id of change.remove || []) { remove(id); this.removeMeals(id); }
    for (const [id, cell] of change.set || []) { remove(id); this.addCell(cell, true); this.removeMeals(id); this.addMeals(cell); }
  }

  addMeals(cell) {
    const events = [];
    for (const [index, event] of (cell.path || []).entries()) {
      if (event.reason !== 'eat' || !event.target || !Number.isFinite(event.t)) continue;
      const key = event.id || `${cell.id}:${index}`;
      let fish = this.meals.get(event.target);
      if (!fish) this.meals.set(event.target, fish = { events: new Map(), times: null });
      const prior = fish.events.get(key);
      if (prior) prior.count++; else fish.events.set(key, { t: event.t, count: 1 });
      fish.times = null; events.push([event.target, key]);
    }
    if (events.length) this.cellMeals.set(cell.id, events);
  }
  removeMeals(id) {
    for (const [target, key] of this.cellMeals.get(id) || []) {
      const fish = this.meals.get(target), item = fish.events.get(key);
      if (!--item.count) fish.events.delete(key);
      fish.times = null;
      if (!fish.events.size) this.meals.delete(target);
    }
    this.cellMeals.delete(id);
  }
  getFishStatus(world, id, now = Date.now()) {
    this.indexCells(world);
    const fish = world.data.fishes[id]; if (!fish) return null;
    const meals = this.meals.get(id);
    if (meals) meals.times ??= [...meals.events.values()].map(event => event.t).sort((a, b) => a - b);
    return fishStatus(fish, world.data.travel[id], meals?.times, now);
  }

  getFishGroups(world) { this.indexCells(world); return this.groups; }
  getFishCells(world, id) { return this.getFishGroups(world).get(id) || emptyCells; }
  getSceneCells(world, id) { this.indexCells(world); return this.sceneGroups.get(id) || emptyCells; }

  getSwimVelocities(world, id) {
    return world.swimVelocities(id, fishId => this.getFishCells(world, fishId));
  }

  getCounts(world) {
    this.ensure(world);
    if (!this.counts) {
      this.knownFish ??= new Set(Object.keys(world.data.fishes));
      this.sceneCount ??= sceneryCount(world.data);
      this.counts = { fish: this.knownFish.size, scene: this.sceneCount };
    }
    return this.counts;
  }

  getWallet(world, actor) {
    this.ensure(world);
    if (!this.wallets.has(actor)) this.wallets.set(actor, world.wallet(actor, { fresh: true }));
    return this.wallets.get(actor);
  }

  dispose() {
    this.world = this.data = this.knownFish = this.catalog = this.groups = this.sceneGroups = this.cellIndex = this.counts = this.ownedCounts = this.sceneCount = undefined;
    this.wallets.clear(); this.memberships.clear(); this.meals = this.cellMeals = undefined;
    this.bornBreeding?.clear();
    this.archive = this.archiveRevision = undefined;
  }
}
