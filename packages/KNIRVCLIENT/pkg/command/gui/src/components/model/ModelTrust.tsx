import React, { useState } from 'react';
import { ModelPageShell } from './ModelPageShell';

// /model/trust: the trust dial (Phase 5). Ported from the KNIRV.COM
// PrivateModel.tsx TrustDial control. The website demo's sample decisions
// are NOT ported: they were marketing data. The dial stays local until
// PUT /api/model/profiles/{id}/autonomy exists.
const LEVELS = [
  { name: 'Watch', body: 'The model observes how you work. It touches nothing.' },
  { name: 'Suggest', body: 'It drafts what you would likely do. You do the doing.' },
  { name: 'Act with approval', body: 'Agents do the work and stop before every action for your OK.' },
  { name: 'Trusted', body: 'It decides routine work itself. Risky calls still come to you.' },
];

const ModelTrust: React.FC = () => {
  const [level, setLevel] = useState(2);
  return (
    <ModelPageShell
      title="Trust"
      description="How much the model may decide on its own. Changing the dial does not save yet."
      phase={5}
      endpoint="/api/model/profiles/{id}/autonomy"
    >
      <section className="rounded-lg border border-slate-600/50 bg-slate-800/60 p-6">
        <label htmlFor="trust-level" className="text-xs uppercase tracking-[0.2em] text-slate-400 font-semibold">
          Drag to set trust
        </label>
        <input
          id="trust-level"
          type="range"
          min={0}
          max={LEVELS.length - 1}
          value={level}
          onChange={(e) => setLevel(Number(e.target.value))}
          aria-valuetext={LEVELS[level].name}
          className="w-full accent-cyan-400 cursor-pointer mt-4"
        />
        <div className="grid grid-cols-4 gap-2 mt-2 mb-6">
          {LEVELS.map((l, i) => (
            <button
              key={l.name}
              type="button"
              onClick={() => setLevel(i)}
              aria-pressed={i === level}
              className={'text-xs sm:text-sm font-semibold text-center ' + (i === level ? 'text-blue-300' : 'text-slate-400')}
            >
              {l.name}
            </button>
          ))}
        </div>
        <p className="text-slate-200" aria-live="polite">{LEVELS[level].body}</p>
        <p className="text-slate-500 text-sm mt-4">Not connected. Decisions for this level appear once the autonomy endpoint is served.</p>
      </section>
    </ModelPageShell>
  );
};

export default ModelTrust;
