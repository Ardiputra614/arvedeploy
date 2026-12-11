import { useState } from 'react';
import { apiFetch, Project } from './api';

interface Props {
  project: Project;
  /** Called after the project is gone, with any warnings from the server. */
  onDeleted: (warnings: string[]) => Promise<void> | void;
}

/**
 * Danger zone for the server owner: delete a project. The owner types the
 * project's name to confirm. App data and the project's database are kept
 * unless the separate box is ticked; HTTPS certificates are never deleted.
 */
export default function DeleteProject({ project, onDeleted }: Props) {
  const [open, setOpen] = useState(false);
  const [name, setName] = useState('');
  const [withData, setWithData] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const close = () => {
    if (busy) return;
    setOpen(false);
    setName('');
    setWithData(false);
    setError('');
  };

  const submit = async () => {
    setBusy(true);
    setError('');
    try {
      const res = await apiFetch<{ status: string; warnings?: string[] }>(`/api/v1/projects/${encodeURIComponent(project.id)}`, {
        method: 'DELETE',
        body: JSON.stringify({ confirm_name: name, delete_data: withData }),
      });
      setOpen(false);
      await onDeleted(res.warnings || []);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  const matches = name.trim() === project.name;

  return (
    <div className="card danger-zone">
      <h3>Hapus proyek</h3>
      <p className="muted small">
        Menghentikan aplikasi, menghapus konfigurasi nginx, semua rilis, staging, log, domain, environment, dan riwayat deploy proyek ini.
        Catatan di audit log tetap disimpan.
      </p>
      <button className="danger" onClick={() => setOpen(true)}>Hapus proyek…</button>

      {open && (
        <div className="modal-backdrop" onClick={close}>
          <div className="modal" role="dialog" aria-modal="true" aria-labelledby="delete-project-title" onClick={(e) => e.stopPropagation()}>
            <h3 id="delete-project-title">Hapus {project.name}?</h3>
            <p className="muted small">Tindakan ini tidak bisa dibatalkan. Ketik nama proyek untuk konfirmasi:</p>
            <p className="small"><code>{project.name}</code></p>
            <input
              autoFocus
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={project.name}
              aria-label="Nama proyek"
              disabled={busy}
            />
            <label className="small" style={{ display: 'flex', gap: 8, alignItems: 'flex-start', marginTop: 14 }}>
              <input type="checkbox" checked={withData} onChange={(e) => setWithData(e.target.checked)} disabled={busy} style={{ marginTop: 3 }} />
              <span>Hapus juga data aplikasi (folder data, cache, dan database MariaDB atau PostgreSQL yang dibuat ARVEDEPLOY untuk proyek ini). Tidak bisa dibatalkan.</span>
            </label>
            <p className="muted small">Sertifikat HTTPS tidak ikut dihapus.</p>
            {error && <p className="small" style={{ color: 'var(--danger)' }}>{error}</p>}
            <div className="row" style={{ justifyContent: 'flex-end', marginTop: 18 }}>
              <button className="nav-btn bordered" onClick={close} disabled={busy}>Batal</button>
              <button className="danger" onClick={() => void submit()} disabled={!matches || busy}>
                {busy ? 'Menghapus…' : 'Hapus proyek'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
