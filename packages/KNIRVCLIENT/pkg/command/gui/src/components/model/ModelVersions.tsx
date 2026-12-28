import React from 'react';
import { ModelPageShell } from './ModelPageShell';

// /model/versions: version list, activate, roll back (Phase 4).
const ModelVersions: React.FC = () => (
  <ModelPageShell
    title="Versions"
    description="Model versions for this profile. Activate a version or roll back to an earlier one."
    phase={4}
    endpoint="/api/model/profiles/{id}/versions/{v}/activate"
  />
);

export default ModelVersions;
