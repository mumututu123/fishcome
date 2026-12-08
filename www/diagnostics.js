const MAX_LOGS = 200;

export class DiagnosticLog {
  constructor(limit = MAX_LOGS) {
    this.limit = limit;
    this.entries = [];
  }
  record(level, source, message, detail = null) {
    const entry = {
      at: Date.now(),
      level,
      source,
      message: String(message || ''),
      ...(detail ? { detail } : {})
    };
    this.entries.push(entry);
    if (this.entries.length > this.limit) this.entries.splice(0, this.entries.length - this.limit);
    return entry;
  }
  clear() {
    this.entries.length = 0;
  }
  list() {
    return this.entries.slice();
  }
  format() {
    if (!this.entries.length) return '暂无诊断日志。';
    return this.entries.map(entry => {
      const time = new Date(entry.at).toISOString().replace('T', ' ').slice(0, 19);
      const head = `[${time}] [${entry.level.toUpperCase()}] [${entry.source}] ${entry.message}`;
      return entry.detail ? `${head}\n  ${JSON.stringify(entry.detail)}` : head;
    }).join('\n');
  }
}

const originReasons = new Set(['invalid_object', 'id_mismatch', 'missing_origin_op', 'missing_breeding',
  'actor_mismatch', 'created_mismatch', 'birth_mismatch', 'travel_since', 'birth_path_time']);

export function diagnosticSummary(scan, entries) {
  const counts = { info: 0, warn: 0, error: 0 }, events = [];
  const sources = new Set(['start', 'backup', 'import', 'network', 'archive', 'hello', 'merge', 'world-full',
    'world-delta', 'diag-scan', 'diag-repair', 'diagnostics', 'checkpoint']);
  for (const { at, source, level, detail } of entries) {
    if (!Object.hasOwn(counts, level)) continue;
    counts[level]++;
    const event = { at: Number.isFinite(at) ? at : null, source: sources.has(source) ? source : 'other', level };
    if (Array.isArray(detail?.reasons)) event.reasons = detail.reasons.filter(reason => originReasons.has(reason));
    events.push(event);
  }
  const report = scan?.report;
  const reasons = {};
  for (const issue of report?.issues || []) {
    for (const reason of issue.reasons) if (originReasons.has(reason)) reasons[reason] = (reasons[reason] || 0) + 1;
  }
  return { format: 'tide-diagnostics-1', at: Date.now(), logs: counts, events,
    scan: report ? { state: 'complete', target: scan.targetKind === 'memory' ? 'memory' : 'checkpoint',
      totalFishes: report.totalFishes, safeRepairable: report.safeRepairable, orphanCount: report.orphanCount, reasons,
      verified: !scan.verifyError } : { state: ['empty', 'archive_missing', 'failed'].includes(scan?.state) ? scan.state : 'unscanned' } };
}
