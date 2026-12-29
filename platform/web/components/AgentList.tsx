'use client';
import Link from 'next/link';
import { Fragment, useRef, useState } from 'react';
import { api, type Agent, type DeskAgent } from '@/lib/api';
import { Ago, RunPill } from '@/components/ui';

type Row = Pick<DeskAgent, 'id' | 'granularity' | 'runtime' | 'enabled'> & Partial<DeskAgent> & Partial<Pick<Agent, 'name' | 'model' | 'allowedTools' | 'instrument'>>;

// Changes an agent. After a refusal, refused(id) shows the message of the api until the next change of that agent.
export function useAgentChange(onChange: () => void) {
  const [errors, setErrors] = useState<Record<string, string>>({});
  // the page can select another timeframe or filter before the api answers, so the newest onChange reads it again
  const onChangeRef = useRef(onChange);
  onChangeRef.current = onChange;
  const change = async (id: string, patch: { enabled?: boolean; strategy?: string }) => {
    setErrors((e) => ({ ...e, [id]: '' }));
    try { await api(`/agents/${id}`, { method: 'PATCH', body: JSON.stringify(patch) }); }
    catch (e) { return setErrors((all) => ({ ...all, [id]: e instanceof Error ? e.message : String(e) })); }
    onChangeRef.current();
  };
  // stands below the row, whose divider then goes away, so the message does not read as part of the next agent
  const refused = (id: string) => errors[id] && <div className="msg err" role="alert" style={{ overflowWrap: 'anywhere', marginBottom: 8 }}>{errors[id]}</div>;
  return { change, refused };
}

// One line per agent. Everything else sits behind the row until asked for.
export function AgentList({ agents, onChange, showInstrument }: { agents: Row[]; onChange: () => void; showInstrument?: boolean }) {
  const { change, refused } = useAgentChange(onChange);
  return (
    <>
      {agents.map((a) => (<Fragment key={a.id}>
        <details className="agent-row" style={refused(a.id) ? { borderBottom: 0 } : undefined}>
          <summary>
            <span className="agent-title">
              <strong>{a.name}</strong>
              <span className="muted small">{showInstrument && a.instrument ? `${a.instrument} ` : ''}{a.granularity} · {a.strategy || 'no strategy'}</span>
            </span>
            <label className="switch" onClick={(e) => e.stopPropagation()}>
              <input type="checkbox" checked={a.enabled} aria-label={`${a.name} ${a.granularity} agent on`} onChange={(e) => void change(a.id, { enabled: e.target.checked })} />
              {a.enabled ? 'On' : 'Off'}
            </label>
          </summary>
          <div className="agent-more small">
            <div>Runtime: {a.runtime}{a.legacy ? ' · from the previous bot map' : ''}{a.model ? ` · ${a.model}` : ''}</div>
            <div>
              {a.lastRunId ? <><Link href={`/runs/${a.lastRunId}`}>Last run #{a.lastRunId}</Link> {a.lastStatus && <RunPill run={{ status: a.lastStatus, proposal: a.lastProposal, validation: a.lastValidation }} />} <span className="muted"><Ago iso={a.lastAt} /></span></> : <span className="muted">No runs yet</span>}
            </div>
            {a.allowedTools && <div className="tools">{a.allowedTools.map((t) => <span className="tool" key={t}>{t}</span>)}</div>}
          </div>
        </details>
        {refused(a.id)}
      </Fragment>))}
    </>
  );
}
