import React, { useEffect, useState } from 'react';
import { Routes, Route, Link, useLocation } from 'react-router-dom';
import { fetchServers, fetchAlerts, MCPServer, AlertEntry } from './api';
import ServerBrowser from './ServerBrowser';
import Dashboard from './Dashboard';
import InstallProgress from './InstallProgress';

function App() {
  const [servers, setServers] = useState<MCPServer[]>([]);
  const [alerts, setAlerts] = useState<AlertEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const location = useLocation();

  useEffect(() => {
    loadData();
    const interval = setInterval(loadData, 30000);
    return () => clearInterval(interval);
  }, []);

  async function loadData() {
    try {
      const [s, a] = await Promise.all([fetchServers(), fetchAlerts()]);
      setServers(s);
      setAlerts(a.filter(alert => !alert.resolved));
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load data');
    } finally {
      setLoading(false);
    }
  }

  const unresolvedCount = alerts.length;

  return (
    <div style={styles.container}>
      <nav style={styles.nav}>
        <div style={styles.navBrand}>
          <h1 style={styles.navTitle}>MCP Engine</h1>
          <span style={styles.navVersion}>v0.1.0</span>
        </div>
        <div style={styles.navLinks}>
          <Link to="/" style={{...styles.navLink, ...(location.pathname === '/' ? styles.navLinkActive : {})}}>
            Dashboard
          </Link>
          <Link to="/servers" style={{...styles.navLink, ...(location.pathname.startsWith('/servers') ? styles.navLinkActive : {})}}>
            Servers
          </Link>
          <div style={styles.alertsBadge}>
            <Link to="/" style={styles.navLink}>
              Alerts {unresolvedCount > 0 && <span style={styles.badge}>{unresolvedCount}</span>}
            </Link>
          </div>
        </div>
      </nav>

      <main style={styles.main}>
        {error && (
          <div style={styles.error}>
            {error}
            <button onClick={loadData} style={styles.retryBtn}>Retry</button>
          </div>
        )}

        {loading ? (
          <div style={styles.loading}>Loading MCP Engine...</div>
        ) : (
          <Routes>
            <Route path="/" element={<Dashboard servers={servers} alerts={alerts} onRefresh={loadData} />} />
            <Route path="/servers" element={<ServerBrowser servers={servers} onRefresh={loadData} />} />
            <Route path="/servers/:id/install" element={<InstallProgress />} />
          </Routes>
        )}
      </main>
    </div>
  );
}

const styles: Record<string, React.CSSProperties> = {
  container: {
    minHeight: '100vh',
    display: 'flex',
    flexDirection: 'column',
  },
  nav: {
    background: '#1e293b',
    borderBottom: '1px solid #334155',
    padding: '0 24px',
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'space-between',
    height: '56px',
  },
  navBrand: {
    display: 'flex',
    alignItems: 'center',
    gap: '8px',
  },
  navTitle: {
    fontSize: '18px',
    fontWeight: 700,
    color: '#f1f5f9',
  },
  navVersion: {
    fontSize: '12px',
    color: '#64748b',
    padding: '2px 6px',
    background: '#0f172a',
    borderRadius: '4px',
  },
  navLinks: {
    display: 'flex',
    alignItems: 'center',
    gap: '4px',
  },
  navLink: {
    color: '#94a3b8',
    textDecoration: 'none',
    padding: '8px 16px',
    borderRadius: '6px',
    fontSize: '14px',
    fontWeight: 500,
  },
  navLinkActive: {
    color: '#38bdf8',
    background: '#0f172a',
  },
  alertsBadge: {
    position: 'relative',
  },
  badge: {
    background: '#ef4444',
    color: '#fff',
    fontSize: '11px',
    padding: '1px 6px',
    borderRadius: '8px',
    marginLeft: '4px',
  },
  main: {
    flex: 1,
    padding: '24px',
  },
  error: {
    background: '#7f1d1d',
    color: '#fca5a5',
    padding: '12px 16px',
    borderRadius: '8px',
    marginBottom: '16px',
    display: 'flex',
    justifyContent: 'space-between',
    alignItems: 'center',
  },
  retryBtn: {
    background: '#dc2626',
    color: '#fff',
    border: 'none',
    padding: '6px 12px',
    borderRadius: '4px',
    cursor: 'pointer',
  },
  loading: {
    textAlign: 'center',
    padding: '48px',
    color: '#64748b',
    fontSize: '18px',
  },
};

export default App;
