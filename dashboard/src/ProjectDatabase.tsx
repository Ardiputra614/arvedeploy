import { useCallback, useEffect, useState } from 'react';
import { apiFetch } from './api';

interface Props {
  projectId: string;
  preset: string;
  onCreated: () => Promise<void>;
}

type Engine = 'mariadb' | 'postgres';

interface DatabaseStatus {
  database: string;
  mariadb: { created: boolean; server: 'ready' | 'stopped' | 'missing' | 'installing' | 'unavailable' };
  postgres: { created: boolean; server: 'ready' | 'unavailable'; database_url_taken: boolean };
}

const MARIADB_SERVER: Record<string, string> = {
  missing: 'MariaDB belum terpasang di server ini. Pasang dulu dari menu Toolchain kalau mau memakainya.',
  stopped: 'MariaDB terpasang tapi tidak berjalan (systemctl start mariadb).',
  installing: 'MariaDB sedang dipasang dari menu Toolchain. Tunggu sampai selesai.',
  unavailable: 'MariaDB tidak tersedia di server ini.',
};

// A database for this project, created only when someone asks for it here.
// Nothing is installed from this card: MariaDB comes from the Toolchain page,
// and PostgreSQL is the server ARVEDEPLOY itself runs on.
export default function ProjectDatabase({ projectId, preset, onCreated }: Props) {
  const [info, setInfo] = useState<DatabaseStatus | null>(null);
  // Go and Node projects start on PostgreSQL, the PHP ones on MariaDB.
  const [engine, setEngine] = useState<Engine>(preset === 'go-binary' || preset === 'nextjs-node' ? 'postgres' : 'mariadb');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    try {
      setInfo(await apiFetch<DatabaseStatus>(`/api/v1/projects/${projectId}/database`));
    } catch (err) {
      setError((err as Error).message);
    }
  }, [projectId]);

  useEffect(() => { void load(); }, [load]);

  const create = async () => {
    setBusy(true);
    setError('');
    try {
      await apiFetch(`/api/v1/projects/${projectId}/database`, { method: 'POST', body: JSON.stringify({ engine }) });
      await load();
      await onCreated();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  };

  if (!info) {
    return error ? <div className="card"><p style={{ color: 'var(--danger)', margin: 0 }}>{error}</p></div> : null;
  }

  const created = engine === 'mariadb' ? info.mariadb.created : info.postgres.created;
  let blocked = '';
  if (!created && engine === 'mariadb' && info.mariadb.server !== 'ready') {
    blocked = MARIADB_SERVER[info.mariadb.server] || '';
  } else if (!created && engine === 'postgres') {
    if (info.postgres.server !== 'ready') {
      blocked = 'PostgreSQL tidak tersedia di server ini.';
    } else if (info.postgres.database_url_taken) {
      blocked = 'Project ini sudah punya DATABASE_URL sendiri, jadi tidak ditimpa. Hapus variabel itu dulu kalau mau database dari ARVEDEPLOY.';
    }
  }

  return (
    <div className="card">
      <h3>Database project</h3>
      {(info.mariadb.created || info.postgres.created) && (
        <ul className="small" style={{ paddingLeft: 18 }}>
          {info.mariadb.created && <li>MariaDB <code>{info.database}</code> aktif, lewat variabel <code>DB_*</code>.</li>}
          {info.postgres.created && <li>PostgreSQL <code>{info.database}</code> aktif, lewat variabel <code>DATABASE_URL</code>.</li>}
        </ul>
      )}
      <p className="muted small">
        Database hanya dibuat kalau kamu memintanya di sini, dengan user khusus project ini yang tidak bisa membuka database
        project lain. Kredensial disimpan terenkripsi di Environment; deploy ulang agar aplikasi memakainya. Untuk database
        luar, isi variabelnya sendiri.
      </p>
      <div className="row" style={{ gap: 10, flexWrap: 'wrap', alignItems: 'center' }}>
        <select value={engine} onChange={(e) => { setEngine(e.target.value as Engine); setError(''); }} aria-label="Jenis database">
          <option value="mariadb">MariaDB (MySQL): variabel DB_*</option>
          {preset !== 'wordpress' && <option value="postgres">PostgreSQL: variabel DATABASE_URL</option>}
        </select>
        {!created && (
          <button className="primary" disabled={busy || !!blocked} onClick={() => void create()}>
            {busy ? 'Membuat…' : 'Buat database'}
          </button>
        )}
      </div>
      {created && <p className="small muted">Database {engine === 'mariadb' ? 'MariaDB' : 'PostgreSQL'} untuk project ini sudah ada.</p>}
      {blocked && <p className="small muted">{blocked}</p>}
      {error && <p className="small" style={{ color: 'var(--danger)' }}>{error}</p>}
    </div>
  );
}
