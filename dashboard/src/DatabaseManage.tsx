import { useCallback, useEffect, useRef, useState } from 'react';
import { apiFetch } from './api';

interface Backup {
  file: string;
  kind: 'lokal' | 'luar' | 'sebelum-restore' | 'sebelum-pindah';
  size_bytes: number;
  created_at: string;
}

interface Manage {
  local: boolean;
  database: string;
  external: { host: string; provider: string; name: string; variables: string[] } | null;
  moved: { from: string; at: string } | null;
  backups: Backup[];
  job: { action: string; state: 'running' | 'done' | 'failed'; message: string } | null;
}

interface Props {
  projectId: string;
  confirm: (title: string, action: () => Promise<void>) => void;
  onChanged: () => Promise<void>;
}

const KIND: Record<Backup['kind'], string> = {
  lokal: 'Database di server ini',
  luar: 'Database luar',
  'sebelum-restore': 'Otomatis, sebelum dipulihkan',
  'sebelum-pindah': 'Otomatis, sebelum pindah',
};

const RUNNING: Record<string, string> = {
  backup: 'Mencadangkan…',
  restore: 'Memulihkan… aplikasi dihentikan sebentar.',
  password: 'Mengganti password…',
  move: 'Memindahkan data… aplikasi dihentikan sampai selesai.',
  move_undo: 'Mengembalikan ke database lama…',
};

function size(bytes: number): string {
  if (bytes < 1024 * 1024) return `${Math.ceil(bytes / 1024)} KB`;
  return `${(bytes / 1024 ** 2).toFixed(1)} MB`;
}

// Backup, restore, password and "move to this server" for a project's
// PostgreSQL database. Owner only. Work runs on the server and is polled here,
// so closing the page does not stop it.
export default function DatabaseManage({ projectId, confirm, onChanged }: Props) {
  const [info, setInfo] = useState<Manage | null>(null);
  const [error, setError] = useState('');
  const [replace, setReplace] = useState(false);
  const wasRunning = useRef(false);
  const base = `/api/v1/projects/${projectId}/database`;

  const load = useCallback(async () => {
    try {
      setInfo(await apiFetch<Manage>(`${base}/manage`));
    } catch (err) {
      setError((err as Error).message);
    }
  }, [base]);

  useEffect(() => { setInfo(null); setError(''); setReplace(false); void load(); }, [load]);

  const busy = info?.job?.state === 'running';
  useEffect(() => {
    if (busy) {
      wasRunning.current = true;
      const id = window.setInterval(() => { void load(); }, 2000);
      return () => window.clearInterval(id);
    }
    if (wasRunning.current) {
      wasRunning.current = false;
      void onChanged(); // variables may have changed
    }
    return undefined;
  }, [busy, load, onChanged]);

  const run = async (path: string, body?: object, method = 'POST') => {
    setError('');
    try {
      await apiFetch(`${base}/${path}`, { method, body: body ? JSON.stringify(body) : undefined });
    } catch (err) {
      setError((err as Error).message);
    }
    await load();
  };

  if (!info) return error ? <div className="card"><p style={{ color: 'var(--danger)', margin: 0 }}>{error}</p></div> : null;
  const { external, local, moved, backups, job } = info;
  if (!external && !local && !moved && backups.length === 0) return null;
  const source = external ? `${external.provider || external.host}` : '';

  return (
    <div className="card">
      <h3>Kelola PostgreSQL</h3>
      <p className="muted small">
        {external
          ? <>Aplikasi memakai database luar <code>{external.name}</code> di {source}, lewat <code>{external.variables.join(', ')}</code>.</>
          : <>Aplikasi memakai database <code>{info.database}</code> di server ini.</>}
      </p>

      <div className="row" style={{ gap: 10, flexWrap: 'wrap', alignItems: 'center' }}>
        {external && (
          <button className="primary" disabled={busy} onClick={() => confirm(
            `Pindahkan database dari ${source} ke server ini? Aplikasi dihentikan selama data disalin. Database lama hanya dibaca, tidak diubah.`,
            () => run('move', { replace }),
          )}>Pindahkan ke server ini</button>
        )}
        {(external || local) && <button className="nav-btn bordered" disabled={busy} onClick={() => void run('backup')}>Cadangkan sekarang</button>}
        {local && !external && (
          <button className="nav-btn bordered" disabled={busy} onClick={() => confirm(
            'Buat password database baru? Environment diperbarui dan aplikasi dijalankan ulang.',
            () => run('password'),
          )}>Ganti password</button>
        )}
        {moved && (
          <button className="nav-btn bordered" disabled={busy} onClick={() => confirm(
            `Kembali ke database lama di ${moved.from}? Data yang masuk sejak dipindah hanya ada di database server ini, tidak ikut ke database lama.`,
            () => run('move/undo'),
          )}>Kembali ke database lama</button>
        )}
      </div>
      {external && (local || job?.message.includes('Timpa')) && (
        <label className="small muted" style={{ display: 'block', marginTop: 8 }}>
          <input type="checkbox" checked={replace} onChange={(e) => setReplace(e.target.checked)} />{' '}
          Timpa isi database lokal (dicadangkan dulu)
        </label>
      )}

      {busy && job && <p className="small muted">{RUNNING[job.action] ?? 'Sedang diproses…'}</p>}
      {!busy && job && <p className="small" style={{ color: job.state === 'failed' ? 'var(--danger)' : undefined }}>{job.message}</p>}
      {error && <p className="small" style={{ color: 'var(--danger)' }}>{error}</p>}

      {backups.length > 0 && (
        <table className="stack">
          <thead>
            <tr><th>Cadangan</th><th>Asal</th><th>Ukuran</th><th></th></tr>
          </thead>
          <tbody>
            {backups.map((b) => (
              <tr key={b.file}>
                <td className="cell-main">{new Date(b.created_at).toLocaleString('id-ID')}</td>
                <td data-label="Asal">{KIND[b.kind]}</td>
                <td data-label="Ukuran">{size(b.size_bytes)}</td>
                <td className="actions">
                  <a className="nav-btn bordered" href={`${base}/backups/${b.file}`} download>Unduh</a>{' '}
                  {b.kind !== 'luar' && local && !external && (
                    <button className="nav-btn bordered" disabled={busy} onClick={() => confirm(
                      'Pulihkan database dari cadangan ini? Isi sekarang dicadangkan dulu, lalu diganti. Aplikasi dihentikan sebentar.',
                      () => run('restore', { file: b.file }),
                    )}>Pulihkan</button>
                  )}{' '}
                  <button className="nav-btn bordered" disabled={busy} onClick={() => confirm(
                    'Hapus cadangan ini?',
                    () => run(`backups/${b.file}`, undefined, 'DELETE'),
                  )}>Hapus</button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <p className="muted small">
        Disimpan 7 cadangan terbaru per project, di server ini. Salinan di luar server dibuat oleh backup harian
        (<code>sudo arvedeploy backup drive</code>).
      </p>
    </div>
  );
}
