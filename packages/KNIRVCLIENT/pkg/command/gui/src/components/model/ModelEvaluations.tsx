import React from 'react';
import { ModelPageShell } from './ModelPageShell';

// /model/evaluations: gate results, candidate vs active, false-allow rate (Phase 4).
const ModelEvaluations: React.FC = () => (
  <ModelPageShell
    title="Evaluations"
    description="Gate results for each candidate, compared with the active version, including false-allow rate."
    phase={4}
    endpoint="/api/model/profiles/{id}/training-runs (gate results)"
  />
);

export default ModelEvaluations;
