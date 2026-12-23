import React, { useState, useEffect } from 'react';
import { MCPServer, RegistryServer, analyzeServer, installServer, startServer, stopServer, restartServer, listAgents, registerWithAgent, unregisterFromAgent, AgentInfo, fetchRegistryServers, SemanticSearchResult, semanticSearchServers } from './api';

interface Props {
  servers: MCPServer[];
  onRefresh: () => void;
}

function ServerBrowser({ servers, onRefresh }: Props) {
  const [repoUrl, setRepoUrl] = useState('');
  const [analyzing, setAnalyzing] = useState(false);
  const [agents, setAgents] = useState<AgentInfo[]>([]);
  const [showAgentModal, setShowAgentModal] = useState<string | null>(null);
  const [tab, setTab] = useState<'installed' | 'registry'>('installed');
  const [registryServers, setRegistryServers] = useState<RegistryServer[]>([]);
  const [registryLoading, setRegistryLoading] = useState(false);
  const [registryError, setRegistryError] = useState<string | null>(null);
  const [registrySearch, setRegistrySearch] = useState('');
  const [searchMode, setSearchMode] = useState<'keyword' | 'smart'>('keyword');
  const [smartResults, setSmartResults] = useState<SemanticSearchResult[]>([]);
  const [smartSearching, setSmartSearching] = useState(false);

  useEffect(() => {
    if (tab === 'registry' && registryServers.length === 0 && !registryLoading && !registryError) {
      setRegistryLoading(true);
      setRegistryError(null);
      fetchRegistryServers()
        .then(setRegistryServers)
        .catch(err => setRegistryError(err.message))
        .finally(() => setRegistryLoading(false));
    }
  }, [tab]);

  async function handleAnalyze() {
    if (!repoUrl.trim()) return;
    setAnalyzing(true);
    try {
      await analyzeServer(repoUrl.trim());
      setRepoUrl('');
      onRefresh();
    } catch (err) {
      console.error('Analysis failed:', err);
    } finally {
      setAnalyzing(false);
    }
  }

  async function handleInstall(id: string) {
    try {
      await installServer(id);
      onRefresh();
    } catch (err) {
      console.error('Install failed:', err);
    }
  }

  async function handleStart(id: string) {
    try {
      await startServer(id);
      onRefresh();
    } catch (err) {
      console.error('Start failed:', err);
    }
  }

  async function handleStop(id: string) {
    try {
      await stopServer(id);
      onRefresh();
    } catch (err) {
      console.error('Stop failed:', err);
    }
  }

  async function handleRestart(id: string) {
    try {
      await restartServer(id);
      onRefresh();
    } catch (err) {
      console.error('Restart failed:', err);
    }
  }

  function openAgentModal(id: string) {
    listAgents().then(setAgents).catch(console.error);
    setShowAgentModal(id);
  }

  async function handleRegister(serverId: string, agentName: string) {
    try {
      await registerWithAgent(serverId, agentName);
      onRefresh();
    } catch (err) {
      console.error('Registration failed:', err);
    }
  }

  async function handleUnregister(serverId: string, agentName: string) {
    try {
      await unregisterFromAgent(serverId, agentName);
      onRefresh();
    } catch (err) {
      console.error('Unregistration failed:', err);
    }
  }

  const filteredRegistry = registryServers.filter(s =>
    !registrySearch || s.name.toLowerCase().includes(registrySearch.toLowerCase()) || s.description.toLowerCase().includes(registrySearch.toLowerCase())
  );

  return (
    <div>
      <div style={styles.header}>
        <h2 style={styles.title}>MCP Servers</h2>
        <div style={styles.tabRow}>
          <button
            onClick={() => setTab('installed')}
            style={{...styles.tab, ...(tab === 'installed' ? styles.tabActive : {})}}
          >
            Installed ({servers.length})
          </button>
          <button
            onClick={() => setTab('registry')}
            style={{...styles.tab, ...(tab === 'registry' ? styles.tabActive : {})}}
          >
            Registry
          </button>
        </div>
      </div>

      {tab === 'installed' && (
        <>
          <div style={styles.analyzeBar}>
            <input
              type="text"
              placeholder="Enter GitHub repo URL (e.g. https://github.com/user/repo)"
              value={repoUrl}
              onChange={(e) => setRepoUrl(e.target.value)}
              onKeyDown={(e) => e.key === 'Enter' && handleAnalyze()}
              style={styles.input}
            />
            <button
              onClick={handleAnalyze}
              disabled={analyzing || !repoUrl.trim()}
              style={styles.analyzeBtn}
            >
              {analyzing ? 'Analyzing...' : 'Analyze & Install'}
            </button>
          </div>

          <div style={styles.grid}>
            {servers.length === 0 && (
              <div style={styles.empty}>
                <p>No MCP servers installed yet.</p>
                <p style={styles.emptyHint}>Enter a GitHub repository URL above to get started.</p>
              </div>
            )}

            {servers.map((server) => (
          <div key={server.id} style={styles.card}>
            <div style={styles.cardHeader}>
              <h3 style={styles.cardTitle}>{server.name}</h3>
              <span style={{
                ...styles.statusBadge,
                background: server.status === 'running' ? '#065f46' : server.status === 'installed' ? '#1e3a5f' : '#3b3b3b',
                color: server.status === 'running' ? '#34d399' : server.status === 'installed' ? '#60a5fa' : '#9ca3af',
              }}>
                {server.status}
              </span>
            </div>
            <p style={styles.repoUrl}>{server.repo_url}</p>
            <p style={styles.type}>{server.server_type}</p>

            {server.install_path && <p style={styles.path}>{server.install_path}</p>}

            <div style={styles.cardActions}>
              <button onClick={() => handleStart(server.id)} style={styles.actionBtn}>Start</button>
              <button onClick={() => handleStop(server.id)} style={styles.actionBtn}>Stop</button>
              <button onClick={() => handleRestart(server.id)} style={styles.actionBtn}>Restart</button>
              <button onClick={() => openAgentModal(server.id)} style={styles.actionBtn}>Register</button>
            </div>
          </div>
        ))}
          </div>
        </>
      )}

      {tab === 'registry' && (
        <div>
          <div style={styles.searchBar}>
            <input
              type="text"
              placeholder={searchMode === 'smart' ? 'Describe what you need (e.g. "manage kubernetes clusters")...' : 'Search registry servers...'}
              value={registrySearch}
              onChange={(e) => setRegistrySearch(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && searchMode === 'smart' && registrySearch.trim()) {
                  setSmartSearching(true);
                  semanticSearchServers(registrySearch.trim())
                    .then(res => setSmartResults(res.results ?? []))
                    .catch(err => console.error('Smart search failed:', err))
                    .finally(() => setSmartSearching(false));
                }
              }}
              style={{...styles.input, flex: 1}}
            />
            <div style={styles.searchToggle}>
              <button
                onClick={() => { setSearchMode('keyword'); setSmartResults([]); }}
                style={{...styles.tab, ...(searchMode === 'keyword' ? styles.tabActive : {})}}
              >
                Keyword
              </button>
              <button
                onClick={() => { setSearchMode('smart'); setSmartResults([]); }}
                style={{...styles.tab, ...(searchMode === 'smart' ? styles.tabActive : {})}}
              >
                Smart Search
              </button>
            </div>
          </div>
          {registryLoading && <div style={styles.loading}>Loading registry...</div>}
          {registryError && <div style={styles.errorBox}>Failed to load registry: {registryError}</div>}
          {smartSearching && <div style={styles.loading}>Searching semantically...</div>}
          {!registryLoading && !registryError && !smartSearching && searchMode === 'smart' && smartResults.length > 0 && (
            <div style={styles.grid}>
              {smartResults.map((server) => (
                <div key={server.name} style={styles.card}>
                  <div style={styles.cardHeader}>
                    <h3 style={styles.cardTitle}>{server.name}</h3>
                    <span style={{...styles.statusBadge, background: '#065f46', color: '#34d399'}}>
                      Score: {server.score.toFixed(3)}
                    </span>
                  </div>
                  <p style={styles.description}>{server.description}</p>
                  {server.registry_url && <p style={styles.repoUrl}>{server.registry_url}</p>}
                </div>
              ))}
            </div>
          )}
          {!registryLoading && !registryError && !smartSearching && searchMode === 'smart' && smartResults.length === 0 && registrySearch && (
            <div style={styles.empty}><p>Press Enter to search.</p></div>
          )}
          {!registryLoading && !registryError && searchMode === 'keyword' && (
            <div style={styles.grid}>
              {filteredRegistry.length === 0 && (
                <div style={styles.empty}>
                  <p>{registrySearch ? 'No servers match your search.' : 'No servers found in registry.'}</p>
                </div>
              )}
              {filteredRegistry.map((server) => (
                <div key={server.name} style={styles.card}>
                  <div style={styles.cardHeader}>
                    <h3 style={styles.cardTitle}>{server.name.split('/').pop()}</h3>
                    <span style={{...styles.statusBadge, background: '#1e3a5f', color: '#60a5fa'}}>
                      {server.version}
                    </span>
                  </div>
                  <p style={styles.repoUrl}>{server.name}</p>
                  <p style={styles.description}>{server.description}</p>
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      {showAgentModal && (
        <div style={styles.modalOverlay} onClick={() => setShowAgentModal(null)}>
          <div style={styles.modal} onClick={e => e.stopPropagation()}>
            <h3 style={styles.modalTitle}>Register with Agent</h3>
            {agents.map(agent => (
                <div key={agent.agent_name} style={styles.agentRow}>
                  <div>
                    <strong>{agent.agent_name}</strong>
                  {agent.found && <span style={styles.foundBadge}>Found</span>}
                  {!agent.found && <span style={styles.notFoundBadge}>Not Found</span>}
                </div>
                <div style={styles.agentActions}>
                  <button onClick={() => handleRegister(showAgentModal, agent.agent_name)} style={styles.agentBtn}>Register</button>
                  <button onClick={() => handleUnregister(showAgentModal, agent.agent_name)} style={{...styles.agentBtn, ...styles.unregisterBtn}}>Unregister</button>
                </div>
              </div>
            ))}
            <button onClick={() => setShowAgentModal(null)} style={styles.closeBtn}>Close</button>
          </div>
        </div>
      )}
    </div>
  );
}

const styles: Record<string, React.CSSProperties> = {
  header: {
    display: 'flex',
    justifyContent: 'space-between',
    alignItems: 'center',
    marginBottom: '24px',
  },
  title: { fontSize: '24px', fontWeight: 700, color: '#f1f5f9' },
  count: { fontSize: '14px', color: '#64748b' },
  tabRow: { display: 'flex', gap: '4px', marginLeft: '24px' },
  tab: {
    padding: '8px 16px',
    background: 'transparent',
    color: '#64748b',
    border: '1px solid #334155',
    borderRadius: '8px',
    cursor: 'pointer',
    fontSize: '14px',
    fontWeight: 500,
  },
  tabActive: {
    background: '#1e293b',
    color: '#38bdf8',
    borderColor: '#38bdf8',
  },
  analyzeBar: {
    display: 'flex',
    gap: '12px',
    marginBottom: '24px',
  },
  searchBar: {
    display: 'flex',
    gap: '12px',
    marginBottom: '24px',
  },
  searchToggle: {
    display: 'flex',
    gap: '4px',
  },
  input: {
    flex: 1,
    padding: '10px 16px',
    background: '#1e293b',
    border: '1px solid #334155',
    borderRadius: '8px',
    color: '#e2e8f0',
    fontSize: '14px',
    outline: 'none',
  },
  analyzeBtn: {
    padding: '10px 24px',
    background: '#2563eb',
    color: '#fff',
    border: 'none',
    borderRadius: '8px',
    cursor: 'pointer',
    fontWeight: 600,
    fontSize: '14px',
  },
  grid: {
    display: 'grid',
    gap: '16px',
    gridTemplateColumns: 'repeat(auto-fill, minmax(360px, 1fr))',
  },
  card: {
    background: '#1e293b',
    border: '1px solid #334155',
    borderRadius: '12px',
    padding: '20px',
  },
  cardHeader: {
    display: 'flex',
    justifyContent: 'space-between',
    alignItems: 'center',
    marginBottom: '12px',
  },
  cardTitle: { fontSize: '16px', fontWeight: 600, color: '#f1f5f9' },
  statusBadge: {
    fontSize: '12px',
    fontWeight: 600,
    padding: '4px 10px',
    borderRadius: '6px',
  },
  repoUrl: {
    fontSize: '13px',
    color: '#64748b',
    marginBottom: '4px',
    wordBreak: 'break-all',
  },
  type: {
    fontSize: '12px',
    color: '#94a3b8',
    marginBottom: '4px',
  },
  description: {
    fontSize: '13px',
    color: '#94a3b8',
    lineHeight: '1.4',
    marginTop: '8px',
  },
  loading: {
    textAlign: 'center',
    padding: '48px',
    color: '#64748b',
    fontSize: '16px',
  },
  errorBox: {
    background: '#7f1d1d',
    color: '#fca5a5',
    padding: '12px 16px',
    borderRadius: '8px',
    marginBottom: '16px',
  },
  path: {
    fontSize: '12px',
    color: '#64748b',
    marginBottom: '8px',
    fontFamily: 'monospace',
  },
  cardActions: {
    display: 'flex',
    gap: '8px',
    marginTop: '12px',
  },
  actionBtn: {
    padding: '6px 14px',
    background: '#334155',
    color: '#e2e8f0',
    border: 'none',
    borderRadius: '6px',
    cursor: 'pointer',
    fontSize: '13px',
  },
  empty: {
    gridColumn: '1 / -1',
    textAlign: 'center',
    padding: '48px',
    color: '#64748b',
  },
  emptyHint: { fontSize: '14px', marginTop: '8px' },
  modalOverlay: {
    position: 'fixed',
    inset: 0,
    background: 'rgba(0,0,0,0.6)',
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'center',
    zIndex: 1000,
  },
  modal: {
    background: '#1e293b',
    border: '1px solid #334155',
    borderRadius: '12px',
    padding: '24px',
    minWidth: '400px',
  },
  modalTitle: { fontSize: '18px', fontWeight: 600, color: '#f1f5f9', marginBottom: '16px' },
  agentRow: {
    display: 'flex',
    justifyContent: 'space-between',
    alignItems: 'center',
    padding: '10px 0',
    borderBottom: '1px solid #334155',
  },
  foundBadge: {
    marginLeft: '8px',
    fontSize: '11px',
    color: '#34d399',
    background: '#065f46',
    padding: '2px 8px',
    borderRadius: '4px',
  },
  notFoundBadge: {
    marginLeft: '8px',
    fontSize: '11px',
    color: '#9ca3af',
    background: '#3b3b3b',
    padding: '2px 8px',
    borderRadius: '4px',
  },
  agentActions: { display: 'flex', gap: '8px' },
  agentBtn: {
    padding: '4px 12px',
    background: '#2563eb',
    color: '#fff',
    border: 'none',
    borderRadius: '4px',
    cursor: 'pointer',
    fontSize: '12px',
  },
  unregisterBtn: { background: '#dc2626' },
  closeBtn: {
    marginTop: '16px',
    padding: '8px 20px',
    background: '#334155',
    color: '#e2e8f0',
    border: 'none',
    borderRadius: '6px',
    cursor: 'pointer',
    width: '100%',
  },
};

export default ServerBrowser;
