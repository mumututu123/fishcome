import test from 'node:test';
import assert from 'node:assert/strict';
import { DiagnosticLog, diagnosticSummary } from '../www/diagnostics.js';

test('诊断日志保留上限并支持格式化输出', () => {
  const log = new DiagnosticLog(3);
  log.record('info', 'start', 'a');
  log.record('warn', 'network', 'b', { peer: 'p1' });
  log.record('error', 'replica', 'c');
  log.record('error', 'import', 'd');
  assert.equal(log.list().length, 3);
  assert.equal(log.list()[0].message, 'b');
  assert.match(log.format(), /\[WARN\] \[network\] b/);
  assert.match(log.format(), /"peer":"p1"/);
});
test('共享诊断摘要只含统计，不携带聊天、邀请码、身份或任意错误原文', () => {
  const privateText = 'PRIVATE-CONTENT';
  const report = { totalFishes: 4, safeRepairable: 1, orphanCount: 0, issues: [{ id: privateText, summary: privateText, reasons: ['actor_mismatch', privateText] }] };
  const summary = diagnosticSummary({ report, targetKind: 'checkpoint', verifyError: privateText, loaded: { checkpoint: privateText }, identity: { secret: privateText } },
    [{ level: 'error', source: privateText, message: privateText, detail: { actor: privateText, reasons: ['created_mismatch', privateText] } }]);
  assert.equal(JSON.stringify(summary).includes(privateText), false);
  assert.deepEqual(summary.scan.reasons, { actor_mismatch: 1 });
  assert.equal(summary.logs.error, 1);
  assert.deepEqual(summary.events[0].reasons, ['created_mismatch']);
  assert.equal(summary.scan.target, 'checkpoint');
  assert.equal(summary.scan.verified, false);
  assert.equal(diagnosticSummary({ state: 'empty' }, []).scan.state, 'empty');
  assert.deepEqual(diagnosticSummary({ state: 'archive_missing', verifyError: privateText }, []).scan, { state: 'archive_missing' });
});
