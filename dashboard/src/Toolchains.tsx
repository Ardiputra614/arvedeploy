import { useCallback, useEffect, useState } from 'react';
import { apiFetch } from './api';

export interface Toolchain {
  name: 'go' | 'node' | 'php' | 'mariadb' | 'pgclient';
  installed: boolean;
  version: string;
  path: string;
  source: string;
  state: 'ready' | 'missing' | 'installing' | 'failed';
  error: string;
  /** Other versions installed for projects that asked for them. */
  versions?: string[];
}

const LABELS: Record<Toolchain['name'], { title: string; usedBy: string }> = {
  go: { title: 'Go', usedBy: 'Project Go server' },
  node: { title: 'Node.js', usedBy: 'React/Vite, Next.js, aset Vite Laravel' },
  php: { title: 'PHP (FrankenPHP + Composer)', usedBy: 'Laravel' },
  mariadb: { title: 'MariaDB', usedBy: 'Database Laravel dan WordPress' },
  pgclient: { title: 'PostgreSQL client 18', usedBy: 'Memindahkan database dari server yang lebih baru (mis. Aiven)' },
};

const STATE_LABEL: Record<Toolchain['state'], string> = {
  ready: 'Terpasang',
  missing: 'Belum terpasang',
  installing: 'Sedang dipasang…',
  failed: 'Gagal dipasang',
};

interface Props {
  confirm: (title: string, action: () => Promise<void>) => void;
}

export default function Toolchains({ confirm }: Props) {
  const [items, setItems] = useState<Toolchain[] | null>(null);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    try {
      const res = await apiFetch<{ toolchains: Toolchain[] }>('/api/v1/toolchains');
      setItems(res.toolchains);
      setError('');
    } catch (err) {
      setError((err as Error).message);
    }
  }, []);

  useEffect(() => { void load(); }, [load]);

  // Poll while an install is running so the state updates on its own.
  const busy = items?.some((t) => t.state === 'installing') ?? false;
  useEffect(() => {
    if (!busy) return;
    const id = window.setInterval(() => { void load(); }, 3000);
    return () => window.clearInterval(id);
  }, [busy, load]);

  function install(t: Toolchain) {
    const verb = t.installed ? 'Pasang ulang' : 'Pasang';
    confirm(`${verb} ${LABELS[t.name].title}?`, async () => {
      try {
        await apiFetch(`/api/v1/toolchains/${t.name}/install`, { method: 'POST' });
      } catch (err) {
        setError((err as Error).message);
      }
      await load();
    });
  }

  return (
    <div className="card">
      <h3>Toolchain</h3>
      <p className="muted">
        Bahasa dan alat build yang dipakai project. Yang belum terpasang dipasang otomatis saat deploy pertama yang
        membutuhkannya; di sini kamu bisa memasangnya lebih dulu. Unduhan memakai versi tetap yang diverifikasi checksum
        dan disimpan di <code>/opt/arvedeploy-toolchain</code>, tanpa mengubah paket sistem. Proyek yang meminta versi
        lain (lewat <code>go.mod</code>, <code>.nvmrc</code>, <code>package.json</code> atau pengaturan proyek) mendapat
        versi itu di samping versi utama, juga dicek dengan checksum resmi.
      </p>
      {error && <p style={{ color: 'var(--danger)' }}>{error}</p>}
      {!items ? <p className="muted">Memuat…</p> : (
        <table className="stack">
          <thead>
            <tr><th>Toolchain</th><th>Status</th><th>Versi</th><th>Dipakai untuk</th><th></th></tr>
          </thead>
          <tbody>
            {items.map((t) => (
              <tr key={t.name}>
                <td className="cell-main"><strong>{LABELS[t.name]?.title ?? t.name}</strong></td>
                <td data-label="Status">
                  <span className={`badge ${t.state === 'ready' ? 'ok' : t.state === 'failed' ? 'err' : 'warn'}`}>
                    {STATE_LABEL[t.state] ?? t.state}
                  </span>
                  {t.state === 'failed' && t.error && <div className="muted small">{t.error}</div>}
                </td>
                <td data-label="Versi">
                  {t.version || '-'}
                  {t.source === 'system' && <div className="muted small">dari sistem ({t.path})</div>}
                  {t.versions && t.versions.length > 0 && (
                    <div className="muted small">versi lain untuk proyek: {t.versions.join(', ')}</div>
                  )}
                </td>
                <td className="muted small" data-label="Dipakai untuk">{LABELS[t.name]?.usedBy}</td>
                <td className="actions">
                  {t.source !== 'system' && (
                    <button className="nav-btn bordered" disabled={t.state === 'installing'} onClick={() => install(t)}>
                      {t.installed ? 'Pasang ulang' : 'Pasang'}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
