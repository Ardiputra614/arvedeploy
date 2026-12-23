import { useCallback, useEffect, useState } from 'react';
import { apiFetch } from './api';

interface DatabaseEntry {
  project_id: string;
  project_name: string;
  engine: 'postgres' | 'mariadb' | 'sqlite' | '';
  location?: 'server' | 'external' | '';
  provider?: string;
  host?: string;
  name?: string;
  variables: string[];
  size_bytes: number | null;
  status: 'ok' | 'auth' | 'missing' | 'unreachable' | 'unchecked';
}

interface DatabaseList {
  databases: DatabaseEntry[];
  without_database: string[];
  unreadable: string[];
}

const ENGINE: Record<string, string> = { postgres: 'PostgreSQL', mariadb: 'MariaDB', sqlite: 'SQLite', '': 'Tidak dikenali' };

const STATUS: Record<DatabaseEntry['status'], { label: string; tone: string }> = {
  ok: { label: 'Terhubung', tone: 'ok' },
  auth: { label: 'Password ditolak', tone: 'err' },
  missing: { label: 'Database tidak ada', tone: 'err' },
  unreachable: { label: 'Tidak bisa dihubungi', tone: 'err' },
  unchecked: { label: 'Tidak diperiksa', tone: '' },
};

function size(bytes: number | null): string {
  if (bytes === null) return '-';
  if (bytes < 1024 * 1024) return `${Math.ceil(bytes / 1024)} KB`;
  if (bytes < 1024 ** 3) return `${(bytes / 1024 ** 2).toFixed(1)} MB`;
  return `${(bytes / 1024 ** 3).toFixed(2)} GB`;
}

function location(db: DatabaseEntry): string {
  if (db.location === 'server') return 'Di server ini';
  if (db.location === 'external') return `Luar (${db.provider || db.host})`;
  return '-';
}

// Every database the projects point at, with size and status. Read-only.
export default function Databases({ onOpenProject }: { onOpenProject: (id: string) => void }) {
  const [list, setList] = useState<DatabaseList | null>(null);
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    setBusy(true);
    setError('');
    try {
      setList(await apiFetch<DatabaseList>('/api/v1/databases'));
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  return (
    <>
      <div className="page-head">
        <div>
          <h1>Database</h1>
          <p>Database tiap project, dibaca dari Environment-nya. Halaman ini tidak mengubah apa pun.</p>
        </div>
        <button className="nav-btn bordered" disabled={busy} onClick={() => void load()}>{busy ? 'Memeriksa…' : 'Periksa ulang'}</button>
      </div>
      {error && <div className="card"><p style={{ color: 'var(--danger)', margin: 0 }}>{error}</p></div>}
      {!list && busy && <div className="card"><p className="muted" style={{ margin: 0 }}>Menghubungi database…</p></div>}
      {list && (
        <>
          {list.databases.length === 0 ? (
            <div className="card"><p className="muted" style={{ margin: 0 }}>Belum ada project yang memakai database.</p></div>
          ) : (
            <div className="card flush">
              <table className="stack">
                <thead>
                  <tr><th>Project</th><th>Jenis</th><th>Lokasi</th><th>Ukuran</th><th>Status</th></tr>
                </thead>
                <tbody>
                  {list.databases.map((db, i) => (
                    <tr key={`${db.project_id}-${i}`} className="clickable" onClick={() => onOpenProject(db.project_id)}>
                      <td className="cell-main">
                        <div className="project-name">{db.project_name}</div>
                        <div className="project-sub">{db.name ? `${db.name} · ` : ''}{db.variables.join(', ')}</div>
                      </td>
                      <td data-label="Jenis">{ENGINE[db.engine]}</td>
                      <td data-label="Lokasi">{location(db)}</td>
                      <td data-label="Ukuran">{size(db.size_bytes)}</td>
                      <td data-label="Status"><span className={`badge ${STATUS[db.status].tone}`}>{STATUS[db.status].label}</span></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {list.unreadable.length > 0 && (
            <p className="small" style={{ color: 'var(--danger)' }}>
              Sebagian variabel tidak bisa dibaca: {list.unreadable.join(', ')}. Isi ulang di tab Environment.
            </p>
          )}
          {list.without_database.length > 0 && (
            <p className="muted small">Tanpa database: {list.without_database.join(', ')}.</p>
          )}
          <p className="muted small">
            Yang diperiksa adalah isi Environment sekarang. Perubahan di sana baru dipakai aplikasi setelah deploy atau Restart.
          </p>
        </>
      )}
    </>
  );
}
