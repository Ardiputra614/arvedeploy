import { useEffect, useRef, useState } from 'react';
import { Terminal as XTerm } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import '@xterm/xterm/css/xterm.css';

interface Props {
  projectId: string;
}

type State = 'connecting' | 'open' | 'closed';

const REASONS: Record<string, string> = {
  exited: 'Shell ditutup.',
  idle: 'Terminal ditutup karena 10 menit tidak dipakai.',
  max_duration: 'Terminal ditutup karena sudah terbuka 30 menit. Klik Buka lagi untuk lanjut.',
  logged_out: 'Terminal ditutup karena kamu logout.',
  project_deleted: 'Terminal ditutup karena proyek dihapus.',
  disconnected: 'Koneksi terputus.',
};

/**
 * Terminal for one project. The shell runs as the app's own user in the
 * active release, with the project's environment. Only the server owner can
 * open it, and every session is recorded in the audit log.
 */
export default function ProjectTerminal({ projectId }: Props) {
  const boxRef = useRef<HTMLDivElement>(null);
  const [state, setState] = useState<State>('connecting');
  const [message, setMessage] = useState('');
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    if (!boxRef.current) return;
    const term = new XTerm({
      cursorBlink: true,
      fontFamily: 'ui-monospace, "SF Mono", "Cascadia Mono", "JetBrains Mono", Menlo, Consolas, monospace',
      fontSize: 13,
      scrollback: 5000,
      theme: { background: '#16212c', foreground: '#e3e9ee' },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(boxRef.current);
    fit.fit();

    setState('connecting');
    setMessage('');
    const scheme = window.location.protocol === 'https:' ? 'wss' : 'ws';
    const ws = new WebSocket(`${scheme}://${window.location.host}/api/v1/projects/${encodeURIComponent(projectId)}/terminal`);
    ws.binaryType = 'arraybuffer';
    const encoder = new TextEncoder();
    let gotEnd = false;

    const sendSize = () => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }));
      }
    };

    ws.onopen = () => {
      setState('open');
      sendSize();
      term.focus();
    };
    ws.onmessage = (evt) => {
      if (evt.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(evt.data));
        return;
      }
      try {
        const msg = JSON.parse(evt.data as string);
        if (msg.type === 'error') {
          gotEnd = true;
          setMessage(msg.message || 'Terminal tidak bisa dibuka.');
        } else if (msg.type === 'exit') {
          gotEnd = true;
          setMessage(REASONS[msg.reason] || 'Terminal ditutup.');
        }
      } catch {
        // ignore malformed control messages
      }
    };
    ws.onclose = () => {
      setState('closed');
      if (!gotEnd) {
        setMessage((m) => m || 'Terminal tidak bisa dibuka. Hanya owner server yang bisa membukanya, dan aplikasi perlu sudah pernah dijalankan.');
      }
    };

    const input = term.onData((data) => {
      if (ws.readyState === WebSocket.OPEN) ws.send(encoder.encode(data));
    });
    const binary = term.onBinary((data) => {
      if (ws.readyState !== WebSocket.OPEN) return;
      const bytes = new Uint8Array(data.length);
      for (let i = 0; i < data.length; i++) bytes[i] = data.charCodeAt(i) & 0xff;
      ws.send(bytes);
    });
    const resized = term.onResize(() => sendSize());
    const observer = new ResizeObserver(() => {
      try {
        fit.fit();
      } catch {
        // element hidden
      }
    });
    observer.observe(boxRef.current);

    return () => {
      observer.disconnect();
      input.dispose();
      binary.dispose();
      resized.dispose();
      ws.close();
      term.dispose();
    };
  }, [projectId, attempt]);

  return (
    <div className="card flush">
      <div className="card-head">
        <h3>Terminal</h3>
        <div className="row">
          <span className={`muted small`}>
            {state === 'connecting' ? 'Menghubungkan…' : state === 'open' ? 'Terhubung' : 'Terputus'}
          </span>
          {state === 'closed' && (
            <button className="nav-btn bordered small" onClick={() => setAttempt((a) => a + 1)}>Buka lagi</button>
          )}
        </div>
      </div>
      <p className="muted small" style={{ margin: '12px 20px 4px' }}>
        Shell berjalan sebagai user aplikasi di folder rilis aktif, dengan environment proyek. Kode rilis hanya bisa dibaca, tanpa sudo. Data
        yang bisa ditulis ada di folder HOME. Setiap sesi tercatat di audit log.
      </p>
      {message && <div className="alert" style={{ margin: '8px 20px' }}>{message}</div>}
      <div className="terminal-box" ref={boxRef} />
    </div>
  );
}
