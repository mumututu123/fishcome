import test from 'node:test';
import assert from 'node:assert/strict';
import { schoolMembership } from '../www/fish-school.js';
import { fishNeighbors } from '../www/life-neighbors.js';

test('按领队编号记录的队形与全海依次组队一致，保留单向可见、繁殖占用和后来招募', () => {
  for (const count of [48, 640]) {
    const points = Array.from({ length: count }, (_, slot) => ({ id: String(slot), slot }));
    const next = [];
    const eligible = p => p.slot % 11 !== 2;
    for (const p of points) {
      next[p.slot] = [31, -6, 7, -1, 3, -15].map(offset => points[(count + p.slot + offset) % count]);
    }
    const full = new Map();
    for (const p of points) {
      if (!eligible(p) || full.has(p.id)) continue;
      const companions = next[p.slot].filter(q => eligible(q) && !full.has(q.id)).slice(0, 4);
      if (companions.length < 2) continue;
      for (const q of [p, ...companions]) full.set(q.id, p.id);
    }
    const leaders = schoolMembership(points, Uint8Array.from(points, eligible), (p, free, out) => {
      out.length = 0;
      for (const q of next[p.slot]) {
        if (free[q.slot]) out.push(q);
        if (out.length === 4) break;
      }
    });
    for (const p of [...points].reverse()) assert.equal(points[leaders[p.slot] - 1]?.id, full.get(p.id));
  }
});

test('组队可复用同一个结果缓冲，最多选出四条可见且空闲的鱼', () => {
  for (const fraction of [0, 0.125]) {
    const ordered = [0, 999, 1, 998, 2, 3, 4, 5, 6].map((x, slot) => ({ slot, x: x + fraction, y: 20 }));
    const geometry = { ordered, ranks: new Map(ordered.map(p => [p, p.slot])) };
    const neighbors = fishNeighbors(geometry, (_, q) => q.slot !== 1);
    const free = new Uint8Array(ordered.length).fill(1), result = [];
    free[3] = 0;
    assert.equal(neighbors.sorted(ordered[0], true, free, result), result);
    assert.deepEqual(result.map(p => p.slot), [2, 4, 5, 6]);
    free.fill(0);
    assert.equal(neighbors.sorted(ordered[0], true, free, result), result);
    assert.deepEqual(result, []);
    assert.equal(neighbors.sorted(ordered[0], true).length, 7);
  }
});

test('半格队形选出四条近鱼后跳过无法入选的远桶', () => {
  let farReads = 0;
  const ordered = [2.5, 1.5, 3.5, 2, 3, 11].map((x, slot) => ({
    slot, y: 22.5,
    get x() { if (slot === 5) farReads++; return x; }
  }));
  const geometry = { ordered, ranks: new Map(ordered.map(p => [p, p.slot])) };
  const neighbors = fishNeighbors(geometry);
  neighbors.sorted(ordered[0], false);
  farReads = 0;
  const result = neighbors.sorted(ordered[0], false, new Uint8Array(ordered.length).fill(1));
  assert.deepEqual(result.map(p => p.slot), [3, 4, 1, 2]);
  assert.equal(farReads, 0, '远桶里的鱼无法挤掉已经入选的四条近鱼');
});

test('跨接缝、等距和单向遮挡时，分圈选鱼与完整排序相同', () => {
  const ordered = Array.from({ length: 113 }, (_, slot) => ({ slot,
    x: (1000 + slot * 17 % 81 / 2 - 20) % 1000,
    y: slot * 19 % 81 / 2
  }));
  const geometry = { ordered, ranks: new Map(ordered.map(p => [p, p.slot])) };
  const neighbors = fishNeighbors(geometry, (p, q) => (p.slot + q.slot * 2) % 5 !== 0);
  for (const remaining of [3, 9, 17]) {
    const free = Uint8Array.from(ordered, q => q.slot % remaining === 0);
    for (const p of ordered) {
      const expected = neighbors.sorted(p, true).filter(q => free[q.slot]).slice(0, 4);
      assert.deepEqual(neighbors.sorted(p, true, free), expected, p.slot);
    }
  }
});

test('已建立密集避让索引时，组队复用同一份坐标且保持跨接缝的顺序', () => {
  let reads = 0;
  const ordered = Array.from({ length: 173 }, (_, slot) => ({ slot,
    get x() { reads++; return (1000 + slot * 17 % 109 / 2 - 22) % 1000; },
    y: slot * 31 % 45 / 2, halfWidth: 1, halfHeight: 1
  }));
  const geometry = { ordered, ranks: new Map(ordered.map(p => [p, p.slot])), denseCrowd: true };
  const neighbors = fishNeighbors(geometry, (p, q) => (p.slot + q.slot * 2) % 5 !== 0);
  const free = neighbors.schoolAvailability();
  const expected = ordered.map(p => neighbors.sorted(p, false));
  const result = [];
  reads = 0;
  for (let i = 0; i < ordered.length; i++) {
    for (const q of ordered) free[q.slot] = (q.slot + i) % 4 !== 0;
    const p = ordered[i];
    assert.equal(neighbors.sorted(p, false, free, result), result);
    assert.deepEqual(result, expected[i].filter(q => free[q.slot]).slice(0, 4));
  }
  assert.equal(reads, 0, '组队无需重新读取鱼体的坐标');
  const p = ordered[4];
  assert.deepEqual(neighbors.sorted(p, true, free), neighbors.sorted(p, true).filter(q => free[q.slot]).slice(0, 4));
});

test('造景未挡住靠前的组队候选时从密集索引直接取鱼，只在遮挡时找替补', () => {
  let reads = 0, blocked;
  const ordered = Array.from({ length: 137 }, (_, slot) => ({ slot,
    get x() { reads++; return (1000 + (slot % 17) / 2 - 4) % 1000; },
    y: 20 + Math.floor(slot / 17) / 2, halfWidth: 1, halfHeight: 1
  }));
  const geometry = { ordered, ranks: new Map(ordered.map(p => [p, p.slot])), denseCrowd: true };
  const neighbors = fishNeighbors(geometry, (_, q) => q !== blocked);
  const available = neighbors.schoolAvailability().fill(1);
  const leader = ordered[35];
  available[18] = 0;
  const expected = neighbors.sorted(leader, false).filter(q => available[q.slot]);
  reads = 0;
  assert.deepEqual(neighbors.sorted(leader, true, available), expected.slice(0, 4));
  assert.equal(reads, 0, '最佳候选均可见时，不必扫描邻桶');
  blocked = expected[1];
  assert.deepEqual(neighbors.sorted(leader, true, available), expected.filter(q => q !== blocked).slice(0, 4));
});

test('开阔水域的伙伴观察复用密集坐标并从鱼序中截取规定数量', () => {
  let reads = 0;
  const ordered = Array.from({ length: 173 }, (_, slot) => ({ slot,
    get x() { reads++; return (1000 + slot * 17 % 109 / 2 - 22) % 1000; },
    y: slot * 31 % 45 / 2, halfWidth: 1, halfHeight: 1
  }));
  const geometry = { ordered, ranks: new Map(ordered.map(p => [p, p.slot])), denseCrowd: true, ordinalIds: true };
  const visible = (p, q) => (p.slot * 2 + q.slot) % 3 === 0;
  const neighbors = fishNeighbors(geometry, visible), obstacles = new Uint8Array(ordered.length);
  const expected = ordered.map(p => neighbors.sorted(p, false).filter(q => q.slot > p.slot).sort((a, b) => a.slot - b.slot));
  neighbors.packedCrowd();
  reads = 0;
  for (const p of ordered) {
    const visited = [];
    assert.equal(neighbors.visitPairPartners(p, 6, obstacles, (_, q) => visited.push(q)), Math.min(6, expected[p.slot].length));
    assert.deepEqual(visited, expected[p.slot].slice(0, 6));
  }
  assert.equal(reads, 0, '同一套鱼位应服务伙伴观察和避让');

  obstacles.fill(1);
  const origin = ordered[5], accepted = [];
  neighbors.visitPairPartners(origin, 6, obstacles, (_, q) => accepted.push(q));
  assert.deepEqual(accepted, expected[origin.slot].filter(q => visible(origin, q) || visible(q, origin)).slice(0, 6));
});

test('密集避让一次读取每条鱼的横坐标，旧坐标和遮挡仍按原距离与顺序选择', () => {
  const generation = slot => ({ slot, x: (1000 + slot * 17 % 109 / 2 - 22) % 1000,
    y: slot * 31 % 45 / 2, halfWidth: (slot * 3 % 27) / 2, halfHeight: (slot * 7 % 11) / 2 });
  for (const fraction of [0, 0.125]) {
    let reads = 0;
    const points = Array.from({ length: 173 }, (_, slot) => {
      const p = generation(slot);
      return { ...p, get x() { reads++; return p.x + fraction; } };
    });
    const visible = (p, q) => (p.slot + q.slot * 2) % 3 === 0;
    const geometry = { ordered: points, ranks: new Map(points.map(p => [p, p.slot])), denseCrowd: true };
    const neighbors = fishNeighbors(geometry, visible);
    const radius = p => Math.min(12, 2 + 13 + Math.max(p.halfWidth, p.halfHeight));
    function reference(p, blocked) {
      let best, gap = 2;
      const x = p.x;
      for (const q of points) {
        if (p === q) continue;
        let dx = Math.abs(q.x - x);
        dx = Math.min(dx, 1000 - dx);
        const dy = Math.abs(q.y - p.y);
        if (dx > 12 || dy > 12) continue;
        const next = Math.max(dx - p.halfWidth - q.halfWidth, dy - p.halfHeight - q.halfHeight);
        if (next > gap || next === gap && best || blocked && !visible(p, q)) continue;
        best = q;
        gap = next;
      }
      return best;
    }
    const unblocked = points.map(p => reference(p, false));
    const blocked = points.map(p => reference(p, true));
    reads = 0;
    assert.deepEqual(points.map(p => neighbors.crowded(p, radius(p), false)), unblocked);
    if (!fraction) assert.equal(reads, points.length);
    assert.deepEqual(points.map(p => neighbors.crowded(p, radius(p), true)), blocked);
  }
});

test('稠密鱼群只为仍可领队的鱼查找同游候选', () => {
  const points = Array.from({ length: 500 }, (_, slot) => ({ id: String(slot), slot }));
  const queries = [];
  const leaders = schoolMembership(points, new Uint8Array(points.length).fill(1), (leader, free, out) => {
    queries.push(leader.slot);
    out.length = 0;
    for (const point of points) {
      if (point !== leader && free[point.slot]) out.push(point);
      if (out.length === 4) break;
    }
  });
  assert.deepEqual([...leaders], points.map(({ slot }) => slot - slot % 5 + 1));
  assert.deepEqual(queries, points.filter(({ slot }) => slot % 5 === 0).map(({ slot }) => slot));
});
