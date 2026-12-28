import React from 'react';

// Shared frame for the "Your Model" Studio pages (plan S-3 section 6.3).
// Until the /api/model/* surface (plan section 7) is served, pages show an
// explicit "not connected" state. Nothing simulated is rendered here.
interface ModelPageShellProps {
  title: string;
  description: string;
  phase: number;
  endpoint: string;
  children?: React.ReactNode;
}

export const ModelPageShell: React.FC<ModelPageShellProps> = ({ title, description, phase, endpoint, children }) => (
  <div className="p-6 lg:p-8 text-white">
    <header className="mb-6">
      <p className="text-xs uppercase tracking-[0.2em] text-slate-400 font-semibold">Your Model · Phase {phase}</p>
      <h1 className="text-2xl font-bold mt-1">{title}</h1>
      <p className="text-slate-300 mt-2 max-w-3xl">{description}</p>
    </header>
    {children ?? (
      <section
        role="status"
        aria-live="polite"
        className="rounded-lg border border-slate-600/50 bg-slate-800/60 p-6"
      >
        <h2 className="text-lg font-semibold">Not connected</h2>
        <p className="text-slate-400 mt-2">
          This view reads <code className="text-slate-200">{endpoint}</code>. It shows nothing until that endpoint is served.
        </p>
      </section>
    )}
  </div>
);

export default ModelPageShell;
