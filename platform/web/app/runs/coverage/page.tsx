'use client';
import Link from 'next/link';
import { useState, type FormEvent } from 'react';
import { z } from 'zod';
import { Card, Stat } from '@/components/ui';
import { api, type ApiError } from '@/lib/api';
import styles from './coverage.module.css';

const count = z.int().nonnegative();
const reportSchema = z.object({
  expected: count, successful: count, failed: count, missing: count, unknown: count, late: count,
  rows: z.array(z.object({
    asOf: z.iso.datetime(), deadline: z.iso.datetime(), outcome: z.enum(['successful', 'failed', 'missing', 'unknown']),
    late: z.boolean(), expiredRuns: count, journalAt: z.iso.datetime().optional(), delay: z.string().optional(),
  })),
});

function timestamp(utc: string) {
  return utc.slice(0, -1).replace('T', ' ');
}

export default function Coverage() {
  const [report, setReport] = useState<z.infer<typeof reportSchema>>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  function clear() {
    setReport(undefined);
    setError('');
  }

  async function load(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const params = new URLSearchParams();
    for (const [key, value] of new FormData(event.currentTarget)) {
      let text = String(value);
      if (key === 'first' || key === 'through') text += text.length === 16 ? ':00Z' : 'Z';
      params.set(key, text);
    }
    clear();
    setBusy(true);
    try {
      setReport(await api('/decision-coverage?' + params, undefined, reportSchema));
    } catch (e) {
      setError((e as ApiError).status === 400
        ? 'Check the instrument, granularity and schedule limits. The first cycle must be at or before the cutoff.'
        : 'Coverage unavailable. Check the decision records and service connection, then try again.');
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="wrap">
      <div className="top"><div className="left">
        <Link href="/runs">← Runs</Link><h1>Decision backlog</h1>
        <span className="chip mode">Shadow · read only</span>
      </div></div>
      <Card title="Cycle schedule">
        <p className="small muted">Enter one continuous schedule in UTC, up to 31 days and 2,000 cycles. Only cycles that have started count.</p>
        <form onSubmit={load} onChange={clear}>
          <fieldset className={styles.fields} disabled={busy}>
            <label>Instrument<input required name="instrument" placeholder="WTICO/USD" maxLength={20} /></label>
            <label>Granularity<input required name="granularity" placeholder="M5" maxLength={3} /></label>
            <label>First cycle (UTC)<input required name="first" type="datetime-local" step="1" /></label>
            <label>Through (UTC)<input required name="through" type="datetime-local" step="1" /></label>
            <label>Cadence (seconds)<input required name="cadence" type="number" min="1" /></label>
            <label>Deadline after close (seconds)<input required name="afterClose" type="number" min="0" /></label>
            <button type="submit">{busy ? 'Loading…' : 'Show coverage'}</button>
          </fieldset>
        </form>
        {error && <p className="msg err" role="alert">{error}</p>}
      </Card>
      {report && (report.expected === 0 ? <p role="status" className="empty">No cycles due in this window.</p> : <>
        <div className={styles.stats}>
          <Stat label="Expected" value={report.expected} />
          <Stat label="Successful" value={report.successful} tone="good" />
          <Stat label="Failed" value={report.failed} tone="bad" />
          <Stat label="Missing" value={report.missing} tone="warn" />
          <Stat label="Unknown" value={report.unknown} />
          <Stat label="Late" value={report.late} tone="warn" />
        </div>
        <Card title="Decisions by bar · UTC">
          <p className="small muted">Late decisions crossed their deadline. Missing decisions may still be within it. Expired runs count agents that timed out in the queue.</p>
          <div className="scroll">
            <table className={styles.rows}>
              <thead><tr><th>Bar open</th><th>Outcome</th><th>Deadline</th><th>Journal time</th><th>Delay</th><th>Expired runs</th></tr></thead>
              <tbody>{report.rows.map(row => (
                <tr key={row.asOf}>
                  <td data-label="Bar open">{timestamp(row.asOf)}</td>
                  <td data-label="Outcome"><span className={`pill ${styles[row.outcome]}`}>{row.outcome}</span></td>
                  <td data-label="Deadline">{timestamp(row.deadline)}</td>
                  <td data-label="Journal time">{row.journalAt ? timestamp(row.journalAt) : '—'}</td>
                  <td data-label="Delay">{row.late ? <span className="pill c-differ">Late +{row.delay}</span> : row.delay ?? '—'}</td>
                  <td data-label="Expired runs">{row.expiredRuns}</td>
                </tr>
              ))}</tbody>
            </table>
          </div>
        </Card>
      </>)}
    </main>
  );
}
