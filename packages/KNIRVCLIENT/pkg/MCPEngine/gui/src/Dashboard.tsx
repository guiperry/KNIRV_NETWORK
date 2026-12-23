import React, { useEffect, useState } from 'react';
import { MCPServer, AlertEntry, MetricEntry, fetchMetrics, fetchLogs } from './api';

interface Props {
  servers: MCPServer[];
  alerts: AlertEntry[];
  onRefresh: () => void;
}

function Dashboard({ servers, alerts, onRefresh }: Props) {
  const [metrics, setMetrics] = useState<MetricEntry[]>([]);

  useEffect(() => {
    fetchMetrics().then(setMetrics).catch(() => {});
  }, [servers]);

  const runningCount = servers.filter(s => s.status === 'running').length;
  const totalCount = servers.length;
  const installCount = servers.filter(s => s.status === 'installed' || s.status === 'stopped').length;

  const latestCpu = metrics.length > 0 ? metrics[metrics.length - 1].cpu_percent : 0;
  const latestMem = metrics.length > 0 ? metrics[metrics.length - 1].memory_mb : 0;
  const avgResponse = metrics.length > 0
    ? Math.round(metrics.reduce((sum, m) => sum + m.response_time_ms, 0) / metrics.length)
    : 0;

  return (
    <div>
      <h2 style={styles.title}>Dashboard</h2>

      <div style={styles.statsGrid}>
        <div style={styles.statCard}>
          <div style={styles.statValue}>{totalCount}</div>
          <div style={styles.statLabel}>Total Servers</div>
        </div>
        <div style={styles.statCard}>
          <div style={{...styles.statValue, color: '#34d399'}}>{runningCount}</div>
          <div style={styles.statLabel}>Running</div>
        </div>
        <div style={styles.statCard}>
          <div style={{...styles.statValue, color: '#60a5fa'}}>{installCount}</div>
          <div style={styles.statLabel}>Installed</div>
        </div>
        <div style={styles.statCard}>
          <div style={{...styles.statValue, color: '#f59e0b'}}>{latestCpu.toFixed(1)}%</div>
          <div style={styles.statLabel}>CPU</div>
        </div>
        <div style={styles.statCard}>
          <div style={{...styles.statValue, color: '#a78bfa'}}>{latestMem.toFixed(0)} MB</div>
          <div style={styles.statLabel}>Memory</div>
        </div>
        <div style={styles.statCard}>
          <div style={{...styles.statValue, color: '#f472b6'}}>{avgResponse} ms</div>
          <div style={styles.statLabel}>Avg Response</div>
        </div>
      </div>

      {alerts.length > 0 && (
        <div style={styles.section}>
          <h3 style={styles.sectionTitle}>Active Alerts</h3>
          {alerts.slice(0, 5).map(alert => (
            <div key={alert.id} style={styles.alertRow}>
              <span style={{
                ...styles.alertSeverity,
                color: alert.severity === 'critical' ? '#ef4444' : alert.severity === 'warning' ? '#f59e0b' : '#3b82f6',
              }}>
                {alert.severity.toUpperCase()}
              </span>
              <span style={styles.alertMessage}>{alert.message}</span>
              <span style={styles.alertServer}>{alert.server_id}</span>
            </div>
          ))}
        </div>
      )}

      {servers.length > 0 && (
        <div style={styles.section}>
          <h3 style={styles.sectionTitle}>Recent Servers</h3>
          {servers.slice(0, 5).map(server => (
            <div key={server.id} style={styles.serverRow}>
              <div>
                <strong style={{color: '#f1f5f9'}}>{server.name}</strong>
                <span style={styles.serverType}>{server.server_type}</span>
              </div>
              <span style={{
                ...styles.miniStatus,
                color: server.status === 'running' ? '#34d399' : '#94a3b8',
              }}>
                {server.status}
              </span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

const styles: Record<string, React.CSSProperties> = {
  title: { fontSize: '24px', fontWeight: 700, color: '#f1f5f9', marginBottom: '24px' },
  statsGrid: {
    display: 'grid',
    gap: '16px',
    gridTemplateColumns: 'repeat(auto-fill, minmax(180px, 1fr))',
    marginBottom: '32px',
  },
  statCard: {
    background: '#1e293b',
    border: '1px solid #334155',
    borderRadius: '12px',
    padding: '20px',
    textAlign: 'center',
  },
  statValue: {
    fontSize: '28px',
    fontWeight: 700,
    color: '#f1f5f9',
    marginBottom: '4px',
  },
  statLabel: {
    fontSize: '13px',
    color: '#64748b',
    fontWeight: 500,
  },
  section: {
    marginBottom: '24px',
  },
  sectionTitle: {
    fontSize: '16px',
    fontWeight: 600,
    color: '#e2e8f0',
    marginBottom: '12px',
  },
  alertRow: {
    display: 'flex',
    gap: '12px',
    padding: '10px 16px',
    background: '#1e293b',
    border: '1px solid #334155',
    borderRadius: '8px',
    marginBottom: '8px',
    alignItems: 'center',
  },
  alertSeverity: {
    fontSize: '11px',
    fontWeight: 700,
    minWidth: '60px',
  },
  alertMessage: {
    flex: 1,
    color: '#cbd5e1',
    fontSize: '14px',
  },
  alertServer: {
    fontSize: '12px',
    color: '#64748b',
  },
  serverRow: {
    display: 'flex',
    justifyContent: 'space-between',
    alignItems: 'center',
    padding: '12px 16px',
    background: '#1e293b',
    border: '1px solid #334155',
    borderRadius: '8px',
    marginBottom: '8px',
  },
  serverType: {
    fontSize: '12px',
    color: '#64748b',
    marginLeft: '12px',
  },
  miniStatus: {
    fontSize: '13px',
    fontWeight: 600,
  },
};

export default Dashboard;
