import { useState } from 'react';
import { apiFetch, GitHubAppStatus, GitHubConnection } from './api';

interface Props {
  app: GitHubAppStatus | null;
  legacy: GitHubConnection | null;
  onChanged: () => Promise<void>;
  confirm: (title: string, action: () => Promise<void>) => void;
}

export async function startAppInstall() {
  const res = await apiFetch<{ url: string }>('/api/v1/github/app/install', { method: 'POST' });
  window.location.href = res.url;
}

// createGitHubApp sends the owner to GitHub with a prefilled app (manifest
// flow). GitHub only accepts the manifest as a form POST, so build one.
export async function createGitHubApp(organization: string) {
  const res = await apiFetch<{ url: string; manifest: string }>('/api/v1/github/app/manifest', {
    method: 'POST',
    body: JSON.stringify({ organization: organization.trim() }),
  });
  const form = document.createElement('form');
  form.method = 'POST';
  form.action = res.url;
  const input = document.createElement('input');
  input.type = 'hidden';
  input.name = 'manifest';
  input.value = res.manifest;
  form.appendChild(input);
  document.body.appendChild(form);
  form.submit();
}

export default function GitHubSettings({ app, legacy, onChanged, confirm }: Props) {
  const [token, setToken] = useState('');
  const [org, setOrg] = useState('');
  const [useOrg, setUseOrg] = useState(false);
  const [error, setError] = useState('');

  async function run(fn: () => Promise<unknown>) {
    setError('');
    try {
      await fn();
      await onChanged();
    } catch (err) {
      setError((err as Error).message);
    }
  }

  if (app?.configured) {
    return (
      <div className="card">
        <h3>GitHub App{app.slug ? ` (${app.slug})` : ''}</h3>
        {error && <p style={{ color: 'var(--danger)' }}>{error}</p>}
        <p className="muted">
          Akses repository memakai token instalasi GitHub App yang berumur pendek. Setiap push ke branch project
          memicu deploy otomatis.
        </p>
        {app.installations.length === 0 ? (
          <p>Belum ada akun atau organisasi yang terhubung.</p>
        ) : (
          <table className="stack">
            <thead><tr><th>Akun</th><th>Tipe</th><th>ID instalasi</th><th /></tr></thead>
            <tbody>
              {app.installations.map((inst) => (
                <tr key={inst.id}>
                  <td className="cell-main">{inst.account_login}</td>
                  <td data-label="Tipe">{inst.account_type}</td>
                  <td data-label="ID instalasi"><code>{inst.id}</code></td>
                  <td className="actions">
                    <button className="danger small" onClick={() => confirm(
                      `Putuskan ${inst.account_login} dari ARVEDEPLOY? Project dari akun ini tidak bisa build sampai dihubungkan lagi.`,
                      () => run(() => apiFetch(`/api/v1/github/app/installations/${inst.id}`, { method: 'DELETE' })),
                    )}>Putuskan</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <div className="row" style={{ marginTop: 12 }}>
          <button className="primary" onClick={() => void run(startAppInstall)}>Hubungkan akun/organisasi GitHub</button>
          <button className="nav-btn bordered" onClick={() => void run(() => apiFetch('/api/v1/github/app/sync', { method: 'POST' }))}>
            Sinkronkan instalasi yang sudah ada
          </button>
        </div>
      </div>
    );
  }

  const createCard = app && !app.configured && (
    <div className="card">
      <h3>Hubungkan GitHub</h3>
      {error && <p style={{ color: 'var(--danger)' }}>{error}</p>}
      <p className="muted">
        Sekali klik: GitHub membuat GitHub App khusus server ini (webhook, izin baca repository, dan login GitHub sudah
        terisi). Setelah kembali ke sini, pilih repository yang boleh di-deploy.
      </p>
      <label className="row" style={{ gap: 8, marginBottom: 8 }}>
        <input type="checkbox" checked={useOrg} onChange={(e) => setUseOrg(e.target.checked)} />
        Buat di organisasi GitHub
      </label>
      {useOrg && (
        <input placeholder="nama organisasi" value={org} onChange={(e) => setOrg(e.target.value)} style={{ marginBottom: 8 }} />
      )}
      <div className="row">
        <button className="primary" onClick={() => void run(() => createGitHubApp(useOrg ? org : ''))}>
          Hubungkan GitHub
        </button>
      </div>
    </div>
  );

  if (legacy === null) return createCard || null;

  return (
    <>
    {createCard}
    <div className="card">
      <h3>GitHub (token manual)</h3>
      {!createCard && error && <p style={{ color: 'var(--danger)' }}>{error}</p>}
      <p className="muted">
        Cara lama tanpa GitHub App: token pribadi untuk membaca repository. Auto deploy dan login GitHub butuh GitHub
        App di atas.
      </p>
      {legacy.connected ? (
        <>
          <p>Terhubung sebagai <strong>{legacy.account}</strong>. Token disimpan terenkripsi dan tidak pernah ditampilkan lagi.</p>
          <button className="danger" onClick={() => confirm(
            'Putuskan GitHub? Build dari repository privat berhenti sampai token dihubungkan lagi.',
            () => run(() => apiFetch('/api/v1/github/connection', { method: 'DELETE' })),
          )}>Putuskan</button>
        </>
      ) : (
        <div className="row">
          <input type="password" placeholder="GitHub token" value={token} onChange={(e) => setToken(e.target.value)} />
          <button className="primary" onClick={() => void run(async () => {
            if (!token) return;
            await apiFetch('/api/v1/github/connection', { method: 'POST', body: JSON.stringify({ token }) });
            setToken('');
          })}>Hubungkan</button>
        </div>
      )}
    </div>
    </>
  );
}
