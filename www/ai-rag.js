// Lightweight pure-JS BM25 retriever (char 1-gram + 2-gram) for arbitrary local corpora.

export function normalizeText(text) {
  return String(text || '')
    .normalize('NFKC')
    .toLowerCase()
    .replace(/[^0-9a-z\u4e00-\u9fff]+/g, '');
}

export function charNgrams(text) {
  const ns = normalizeText(text);
  if (!ns) return [];
  const grams = [];
  for (let i = 0; i < ns.length; i++) {
    grams.push(ns[i]);
    if (i + 1 < ns.length) grams.push(ns.slice(i, i + 2));
  }
  return grams;
}

export function bigramSet(text) {
  const ns = normalizeText(text);
  const out = new Set();
  if (!ns) return out;
  if (ns.length < 2) {
    out.add(ns);
    return out;
  }
  for (let i = 0; i < ns.length - 1; i++) out.add(ns.slice(i, i + 2));
  return out;
}

export function diceSimilarity(a, b) {
  if (!a.size || !b.size) return 0;
  let common = 0;
  const [small, large] = a.size <= b.size ? [a, b] : [b, a];
  for (const x of small) {
    if (large.has(x)) common++;
  }
  return (2 * common) / (a.size + b.size);
}

function normalizeEntry(entry) {
  if (Array.isArray(entry)) {
    return { q: String(entry[0] || ''), a: String(entry[1] || '') };
  }
  if (entry && typeof entry === 'object') return entry;
  return { q: String(entry || ''), a: '' };
}

export class MemeBankRetriever {
  constructor(items = [], { textOf = item => item?.q ?? '' } = {}) {
    const raw = Array.isArray(items) ? items : [];
    this.items = raw.map(normalizeEntry);
    this.n = this.items.length;
    this.tfs = new Array(this.n);
    this.docLens = new Int32Array(this.n);
    this.qBigrams = new Array(this.n);
    const df = new Map();
    let totalLen = 0;

    for (let i = 0; i < this.n; i++) {
      const text = String(textOf(this.items[i]) || '');
      const grams = charNgrams(text);
      const tf = new Map();
      for (const g of grams) tf.set(g, (tf.get(g) || 0) + 1);
      for (const g of tf.keys()) df.set(g, (df.get(g) || 0) + 1);
      this.tfs[i] = tf;
      this.docLens[i] = grams.length;
      this.qBigrams[i] = bigramSet(text);
      totalLen += grams.length;
    }

    this.avgdl = totalLen / Math.max(this.n, 1);
    this.idf = new Map();
    for (const [term, freq] of df.entries()) {
      this.idf.set(term, Math.log((this.n - freq + 0.5) / (freq + 0.5) + 1));
    }
  }

  search(query, { k = 3, maxDice = 0.72, k1 = 1.5, b = 0.75 } = {}) {
    if (!this.n || k <= 0) return [];
    // Deduplicate query terms so repeated characters don't inflate BM25 scores.
    const qTerms = [...new Set(charNgrams(query))];
    if (!qTerms.length) return [];
    const qBg = bigramSet(query);
    const scored = [];

    for (let i = 0; i < this.n; i++) {
      const tf = this.tfs[i];
      const dl = this.docLens[i];
      let score = 0;
      for (const term of qTerms) {
        const f = tf.get(term);
        if (!f) continue;
        const idf = this.idf.get(term) || 0;
        score += idf * ((f * (k1 + 1)) / (f + k1 * (1 - b + b * (dl / Math.max(this.avgdl, 1)))));
      }
      if (score <= 0) continue;
      if (diceSimilarity(qBg, this.qBigrams[i]) >= maxDice) continue;
      scored.push({ score, item: this.items[i] });
    }

    scored.sort((a, b) => b.score - a.score);
    return scored.slice(0, k).map(entry => entry.item);
  }
}

export function formatRagBlock(
  examples,
  {
    header = '参考风格（不要照抄原句）：',
    maxItems = 3,
    formatItem = ex => `问：${String(ex.q || '').slice(0, 36)}\n答：${String(ex.a || '').slice(0, 48)}`,
  } = {}
) {
  if (!examples || !examples.length) return '';
  const lines = examples.slice(0, maxItems).map(formatItem).filter(Boolean);
  return lines.length ? `${header}\n${lines.join('\n')}` : '';
}
