import React from 'react';
import { ModelPageShell } from './ModelPageShell';

// /model/decisions: approval list and decision log, same API as Controller (Phase 5).
const ModelDecisions: React.FC = () => (
  <ModelPageShell
    title="Decisions"
    description="Pending approvals and the log of decisions already made. Same API the Controller uses."
    phase={5}
    endpoint="/api/approvals and /api/decisions"
  />
);

export default ModelDecisions;
