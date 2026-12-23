import React, { useEffect, useRef, useState } from 'react';
import { useParams, useNavigate } from 'react-router-dom';

interface ProgressMessage {
  type: string;
  data?: string;
  step?: number;
  total?: number;
  description?: string;
  exit_code?: number;
  duration_ms?: number;
  success?: boolean;
  message?: string;
}

function InstallProgress() {
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const [messages, setMessages] = useState<ProgressMessage[]>([]);
  const [currentStep, setCurrentStep] = useState(0);
  const [totalSteps, setTotalSteps] = useState(0);
  const [status, setStatus] = useState<'connecting' | 'running' | 'complete' | 'error'>('connecting');
  const logEndRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!id) return;

    const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsUrl = `${protocol}//${window.location.host}/api/v1/mcp/servers/${id}/terminal`;

    const ws = new WebSocket(wsUrl);

    ws.onopen = () => {
      setStatus('running');
    };

    ws.onmessage = (event) => {
      try {
        const msg: ProgressMessage = JSON.parse(event.data);
        setMessages(prev => [...prev, msg]);

        if (msg.type === 'complete') {
          setStatus('complete');
        } else if (msg.type === 'step_start') {
          setCurrentStep(msg.step || 0);
          setTotalSteps(msg.total || 0);
        } else if (msg.type === 'error') {
          setStatus('error');
        }
      } catch {
        // ignore parse errors
      }
    };

    ws.onerror = () => {
      setStatus('error');
    };

    ws.onclose = () => {
      if (status === 'running') {
        setStatus('complete');
      }
    };

    return () => ws.close();
  }, [id]);

  useEffect(() => {
    logEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  }, [messages]);

  function getStatusText(): string {
    switch (status) {
      case 'connecting': return 'Connecting to installation session...';
      case 'running': return currentStep > 0 ? `Step ${currentStep} of ${totalSteps}` : 'Running...';
      case 'complete': return 'Installation complete!';
      case 'error': return 'Installation failed';
    }
  }

  return (
    <div style={styles.container}>
      <div style={styles.header}>
        <button onClick={() => navigate('/servers')} style={styles.backBtn}>← Back</button>
        <h2 style={styles.title}>Install {id}</h2>
        <span style={{
          ...styles.statusBadge,
          color: status === 'running' ? '#34d399' : status === 'complete' ? '#60a5fa' : status === 'error' ? '#ef4444' : '#94a3b8',
        }}>
          {getStatusText()}
        </span>
      </div>

      {currentStep > 0 && (
        <div style={styles.progressBar}>
          <div style={{
            ...styles.progressFill,
            width: `${(currentStep / totalSteps) * 100}%`,
          }} />
        </div>
      )}

      <div style={styles.logContainer}>
        {messages.map((msg, i) => {
          switch (msg.type) {
            case 'step_start':
              return (
                <div key={i} style={styles.stepHeader}>
                  <span style={styles.stepNum}>Step {msg.step}/{msg.total}</span>
                  <span>{msg.description}</span>
                </div>
              );
            case 'output':
              return <pre key={i} style={styles.logLine}>{msg.data}</pre>;
            case 'step_done':
              return (
                <div key={i} style={msg.exit_code === 0 ? styles.stepOk : styles.stepFail}>
                  Completed in {msg.duration_ms}ms {msg.exit_code !== 0 && `(exit ${msg.exit_code})`}
                </div>
              );
            case 'complete':
              return (
                <div key={i} style={{
                  ...styles.stepOk,
                  fontSize: '16px',
                  fontWeight: 700,
                  padding: '12px 16px',
                }}>
                  Installation {msg.success ? 'succeeded' : 'failed'} in {(msg.duration_ms! / 1000).toFixed(1)}s
                </div>
              );
            case 'error':
              return <div key={i} style={styles.errorLine}>{msg.message}</div>;
            default:
              return null;
          }
        })}
        <div ref={logEndRef} />
      </div>

      {status === 'complete' && (
        <button onClick={() => navigate('/servers')} style={styles.doneBtn}>
          Back to Servers
        </button>
      )}
    </div>
  );
}

const styles: Record<string, React.CSSProperties> = {
  container: { maxWidth: '800px', margin: '0 auto' },
  header: {
    display: 'flex',
    alignItems: 'center',
    gap: '16px',
    marginBottom: '20px',
  },
  backBtn: {
    padding: '6px 14px',
    background: '#334155',
    color: '#e2e8f0',
    border: 'none',
    borderRadius: '6px',
    cursor: 'pointer',
    fontSize: '13px',
  },
  title: { fontSize: '20px', fontWeight: 700, color: '#f1f5f9', flex: 1 },
  statusBadge: { fontSize: '13px', fontWeight: 600 },
  progressBar: {
    height: '8px',
    background: '#334155',
    borderRadius: '4px',
    marginBottom: '16px',
    overflow: 'hidden',
  },
  progressFill: {
    height: '100%',
    background: '#2563eb',
    borderRadius: '4px',
    transition: 'width 0.3s ease',
  },
  logContainer: {
    background: '#0f172a',
    border: '1px solid #334155',
    borderRadius: '8px',
    padding: '16px',
    maxHeight: '500px',
    overflow: 'auto',
    fontFamily: 'monospace',
    fontSize: '13px',
    lineHeight: '1.5',
  },
  stepHeader: {
    color: '#60a5fa',
    fontWeight: 600,
    margin: '8px 0',
  },
  stepNum: {
    color: '#93c5fd',
    marginRight: '8px',
  },
  logLine: {
    color: '#94a3b8',
    margin: '0',
    whiteSpace: 'pre-wrap',
    wordBreak: 'break-all',
  },
  stepOk: {
    color: '#34d399',
    margin: '4px 0',
  },
  stepFail: {
    color: '#fbbf24',
    margin: '4px 0',
  },
  errorLine: {
    color: '#ef4444',
    padding: '8px',
    background: '#7f1d1d',
    borderRadius: '4px',
    margin: '4px 0',
  },
  doneBtn: {
    marginTop: '16px',
    padding: '10px 24px',
    background: '#2563eb',
    color: '#fff',
    border: 'none',
    borderRadius: '8px',
    cursor: 'pointer',
    fontWeight: 600,
    fontSize: '14px',
    width: '100%',
  },
};

export default InstallProgress;
