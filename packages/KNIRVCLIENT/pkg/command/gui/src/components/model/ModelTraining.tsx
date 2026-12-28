import React from 'react';
import { ModelPageShell } from './ModelPageShell';

// /model/training: pipeline and cycle stages, live logs, start/stop (Phase 4).
const ModelTraining: React.FC = () => (
  <ModelPageShell
    title="Training"
    description="Pipeline and cycle stages, live logs, and start or stop for training runs."
    phase={4}
    endpoint="/api/model/profiles/{id}/training-runs"
  >
    <section className="rounded-lg border border-slate-600/50 bg-slate-800/60 p-6">
      <div className="flex items-center justify-between gap-3">
        <h2 className="text-lg font-semibold">Pipeline</h2>
        <div className="flex gap-2">
          <button type="button" disabled className="px-3 py-1.5 rounded-md bg-slate-700 text-slate-400 cursor-not-allowed">Start</button>
          <button type="button" disabled className="px-3 py-1.5 rounded-md bg-slate-700 text-slate-400 cursor-not-allowed">Stop</button>
        </div>
      </div>
      <p className="text-slate-400 mt-3">Not connected. Stages and logs appear when training runs are served.</p>
    </section>
  </ModelPageShell>
);

export default ModelTraining;
