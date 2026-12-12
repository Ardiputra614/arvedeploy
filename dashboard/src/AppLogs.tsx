import { useCallback, useEffect, useRef, useState } from 'react';
import { apiFetch } from './api';

interface ReleaseRef {
  id: string;
  is_active: boolean;
  created_at: string;
}

interface AppLogResponse {
  release_id: string;
  releases: ReleaseRef[];
  lines: string[];
  size?: number;
  updated_at?: string;
  truncated?: boolean;
}

// Lines that usually mean something went wrong: log levels, Go panics,
// stack traces and 5xx status codes.
const PROBLEM = /\b(error|err=|fatal|panic|exception|traceback|failed|gagal)\b|level=(error|warn)|\s5\d\d\s/i;

function when(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  return d.toLocaleString('id-ID', { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', second: '2-digit' });
}

// The stdout/stderr of a native project's running release, so a live error
// (such as a 502) can be read from the panel without a shell on the server.
export default function AppLogs({ projectId }: { projectId: string }) {
  const [data, setData] = useState<AppLogResponse | null>(null);
  const [release, setRelease] = useState('');
  const [lines, setLines] = useState(500);
  const [query, setQuery] = useState('');
  const [onlyProblems, setOnlyProblems] = useState(false);
  const [live, setLive] = useState(true);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const stick = useRef(true);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const q = new URLSearchParams({ lines: String(lines) });
      if (release) q.set('release', release);
      setData(await apiFetch<AppLogResponse>(`/api/v1/projects/${projectId}/app-logs?${q}`));
      setError('');
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setLoading(false);
    }
  }, [projectId, release, lines]);

  useEffect(() => { void load(); }, [load]);

  useEffect(() => {
    if (!live) return;
    const t = window.setInterval(() => { if (!document.hidden) void load(); }, 5000);
    return () => window.clearInterval(t);
  }, [live, load]);

  // Keep the newest line in view unless the reader scrolled up to read.
  useEffect(() => {
    const el = box.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [data, query, onlyProblems]);

  const onScroll = () => {
    const el = box.current;
    if (el) stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
  };

  const needle = query.trim().toLowerCase();
  const shown = (data?.lines || []).filter((l) =>
    (!onlyProblems || PROBLEM.test(l)) && (!needle || l.toLowerCase().includes(needle)));

  if (error && !data) {
    return <div className="card"><p style={{ color: 'var(--danger)', margin: 0 }}>{error.includes('forbidden') ? 'Log aplikasi hanya bisa dibuka oleh owner atau admin.' : error}</p></div>;
  }

  return (
    <div className="card">
      <div className="row spread" style={{ marginBottom: 10 }}>
        <div>
          <h3 style={{ margin: 0 }}>Log aplikasi</h3>
          <p className="muted applog-sub">
            Output aplikasi yang sedang berjalan. Nilai Environment disamarkan jadi ••••••.
          </p>
        </div>
        <div className="row">
          {data && data.releases.length > 1 && (
            <select value={release || data.release_id} onChange={(e) => setRelease(e.target.value)} aria-label="Rilis">
              {data.releases.map((r) => (
                <option key={r.id} value={r.id}>{r.is_active ? 'Aktif' : 'Rilis'} · {when(r.created_at)}</option>
              ))}
            </select>
          )}
          <select value={lines} onChange={(e) => setLines(Number(e.target.value))} aria-label="Jumlah baris">
            <option value={200}>200 baris terakhir</option>
            <option value={500}>500 baris terakhir</option>
            <option value={2000}>2000 baris terakhir</option>
          </select>
        </div>
      </div>
      <div className="row applog-tools">
        <input type="search" placeholder="Cari di log…" value={query} onChange={(e) => setQuery(e.target.value)} aria-label="Cari di log" />
        <label className="applog-check"><input type="checkbox" checked={onlyProblems} onChange={(e) => setOnlyProblems(e.target.checked)} /> Hanya error</label>
        <label className="applog-check"><input type="checkbox" checked={live} onChange={(e) => setLive(e.target.checked)} /> Otomatis</label>
        <button className="nav-btn bordered small" onClick={() => { stick.current = true; void load(); }} disabled={loading}>
          {loading ? 'Memuat…' : 'Muat ulang'}
        </button>
      </div>
      <div className="log-box applog-box" ref={box} onScroll={onScroll}>
        {shown.map((l, i) => (
          <div key={i} className={PROBLEM.test(l) ? 'log-error' : undefined}>{l || ' '}</div>
        ))}
        {data && shown.length === 0 && (
          <div style={{ color: '#8a9aa8' }}>
            {!data.release_id ? 'Belum ada rilis. Deploy dulu project ini.'
              : data.lines.length === 0 ? 'Log masih kosong. Aplikasi belum menulis apa pun.'
                : 'Tidak ada baris yang cocok.'}
          </div>
        )}
      </div>
      {data?.updated_at && (
        <p className="muted applog-foot">
          Terakhir ditulis {when(data.updated_at)}{data.truncated ? ' · hanya bagian akhir yang ditampilkan' : ''}
          {error ? ` · gagal memuat ulang: ${error}` : ''}
        </p>
      )}
    </div>
  );
}
