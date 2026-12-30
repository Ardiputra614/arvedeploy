import { useCallback, useEffect, useState } from 'react';
import { apiFetch, Project } from './api';

interface Props {
  project: Project;
  onSaved: () => Promise<void> | void;
}

interface GitHubBuild {
  error?: string;
  path?: string;
  content?: string;
  installed?: 'yes' | 'no' | 'outdated' | 'unknown';
  install_url?: string;
  edit_url?: string;
}

/** Choose where pushes are built: on this server or by GitHub Actions. */
export default function BuildPlace({ project, onSaved }: Props) {
  const mode = project.build_mode || 'server';
  const [info, setInfo] = useState<GitHubBuild | null>(null);
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    const q = new URLSearchParams({ origin: window.location.origin });
    try {
      setInfo(await apiFetch<GitHubBuild>(`/api/v1/projects/${project.id}/github-build?${q}`));
      setError('');
    } catch (e) {
      setError((e as Error).message);
    }
  }, [project.id]);

  // The branch is part of the workflow file, so check it again when it
  // changes, and when the owner comes back from GitHub.
  useEffect(() => {
    if (mode !== 'github') return;
    void load();
    const onVisible = () => { if (!document.hidden) void load(); };
    document.addEventListener('visibilitychange', onVisible);
    return () => document.removeEventListener('visibilitychange', onVisible);
  }, [mode, load, project.branch]);

  async function choose(next: 'server' | 'github') {
    setBusy(true);
    setError('');
    try {
      await apiFetch(`/api/v1/projects/${project.id}/build-mode`, { method: 'POST', body: JSON.stringify({ mode: next }) });
      await onSaved();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(info?.content || '');
      setCopied(true);
      window.setTimeout(() => setCopied(false), 2000);
    } catch {
      setError('Tidak bisa menyalin otomatis. Buka isi berkas di bawah, lalu salin sendiri.');
    }
  }

  return (
    <div className="card">
      <h3>Tempat build</h3>
      <div className="form-grid" style={{ gridTemplateColumns: '1fr' }}>
        <label>Setiap push di-build di
          <select value={mode} disabled={busy} onChange={(e) => void choose(e.target.value as 'server' | 'github')}>
            <option value="server">Server ini</option>
            <option value="github">GitHub, server terima jadi</option>
          </select>
          <span className="faint small" style={{ fontWeight: 400 }}>
            {mode === 'github'
              ? 'Server tidak ikut build. Repo privat memakai jatah menit GitHub Actions akunmu.'
              : 'Build memakai CPU, RAM, dan disk server ini.'}
          </span>
        </label>
      </div>
      {error && <p className="small" style={{ color: 'var(--danger)', marginTop: 0 }}>{error}</p>}
      {mode === 'github' && info?.error && <p className="small" style={{ color: 'var(--danger)', marginTop: 0 }}>{info.error}</p>}
      {mode === 'github' && info?.content && (
        <>
          {info.installed === 'yes' && <p className="small" style={{ color: 'var(--success)', marginTop: 0 }}>Berkas build sudah terpasang di branch <code>{project.branch}</code>.</p>}
          {info.installed === 'no' && (
            <p className="small" style={{ marginTop: 0 }}>
              Satu langkah lagi: klik <strong>Pasang di GitHub</strong>, lalu tekan <strong>Commit changes</strong> di halaman yang terbuka. Build pertama langsung jalan.
            </p>
          )}
          {info.installed === 'outdated' && (
            <p className="small" style={{ color: 'var(--danger)', marginTop: 0 }}>
              Isi berkas di GitHub berbeda dari yang dibuat panel. Klik <strong>Salin isi</strong>, lalu <strong>Buka di GitHub</strong> dan ganti seluruh isinya.
            </p>
          )}
          {info.installed === 'unknown' && (
            <p className="small muted" style={{ marginTop: 0 }}>Panel tidak bisa memeriksa repository. Pastikan berkas <code>{info.path}</code> ada di branch <code>{project.branch}</code>.</p>
          )}
          <div className="row">
            {(info.installed === 'no' || info.installed === 'unknown') && <a className="nav-btn bordered small" href={info.install_url} target="_blank" rel="noreferrer">Pasang di GitHub</a>}
            {info.installed === 'outdated' && <a className="nav-btn bordered small" href={info.edit_url} target="_blank" rel="noreferrer">Buka di GitHub</a>}
            <button className="nav-btn bordered small" onClick={() => void copy()}>{copied ? 'Tersalin' : 'Salin isi'}</button>
          </div>
          <details style={{ marginTop: 10 }}>
            <summary className="small muted">Lihat isi {info.path}</summary>
            <textarea readOnly rows={12} value={info.content} style={{ marginTop: 8 }} aria-label="Isi berkas build" />
          </details>
          <p className="faint small" style={{ marginBottom: 0 }}>
            Yang dikirim ke GitHub saat build hanya variabel Environment dengan scope <code>build</code> dan yang memang publik
            (<code>NEXT_PUBLIC_</code>, <code>VITE_</code>, dan sejenisnya). Variabel runtime lain tetap di server.
            Setelah mengubah variabel itu, jalankan build lagi.
          </p>
        </>
      )}
    </div>
  );
}
