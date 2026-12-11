import { useEffect, useMemo, useState } from 'react';
import { apiFetch, slugify, Detection, GitHubBranch, GitHubRepo, Project } from './api';

interface Props {
  repos: GitHubRepo[];
  /** True when repositories come from the GitHub App. */
  appMode: boolean;
  canInstall: boolean;
  onInstall: () => void;
  /** warning is set when the project was created but its database was not. */
  onCreated: (project: Project, warning?: string) => void | Promise<void>;
}

/**
 * Vercel-style import: pick a repository, confirm branch and framework, and
 * deploy. Every later push to the branch deploys automatically.
 */
export default function NewProject({ repos, appMode, canInstall, onInstall, onCreated }: Props) {
  const [query, setQuery] = useState('');
  const [repo, setRepo] = useState<GitHubRepo | null>(null);
  const [manualRepo, setManualRepo] = useState('');
  const [name, setName] = useState('');
  const [slug, setSlug] = useState('');
  const [branch, setBranch] = useState('main');
  const [branches, setBranches] = useState<GitHubBranch[]>([]);
  const [preset, setPreset] = useState<Project['preset']>('react-static');
  const [outputDir, setOutputDir] = useState('');
  const [buildTarget, setBuildTarget] = useState('');
  const [healthPath, setHealthPath] = useState('');
  const [database, setDatabase] = useState<'' | 'mariadb' | 'postgres'>('');
  const [busy, setBusy] = useState(false);
  const [detecting, setDetecting] = useState(false);
  const [detected, setDetected] = useState<Detection | null | undefined>(undefined);
  const [error, setError] = useState('');

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return repos.filter((r) => !r.archived && (!q || r.full_name.toLowerCase().includes(q))).slice(0, 50);
  }, [repos, query]);

  const repoFullName = repo?.full_name || manualRepo.trim();

  useEffect(() => {
    if (!repo) {
      setBranches([]);
      return;
    }
    const q = new URLSearchParams({ repo: repo.full_name });
    if (repo.installation_id) q.set('installation_id', String(repo.installation_id));
    apiFetch<{ branches: GitHubBranch[] }>(`/api/v1/github/branches?${q}`)
      .then((res) => setBranches(res.branches || []))
      .catch(() => setBranches([]));
  }, [repo]);

  // Suggest framework settings whenever the repository or branch changes.
  useEffect(() => {
    if (!repoFullName || !/^[\w.-]+\/[\w.-]+$/.test(repoFullName)) return;
    let cancelled = false;
    const q = new URLSearchParams({ repo: repoFullName });
    if (branch) q.set('branch', branch);
    if (repo?.installation_id) q.set('installation_id', String(repo.installation_id));
    setDetecting(true);
    const t = window.setTimeout(() => {
      apiFetch<{ detected: boolean; detection?: Detection }>(`/api/v1/github/detect?${q}`)
        .then((res) => {
          if (cancelled) return;
          const d = res.detected && res.detection ? res.detection : null;
          setDetected(d);
          if (d) {
            setPreset(d.preset);
            setOutputDir(d.output_dir || '');
            setBuildTarget(d.build_target || '');
            setHealthPath(d.health_check_path || '');
          }
        })
        .catch(() => { if (!cancelled) setDetected(null); })
        .finally(() => { if (!cancelled) setDetecting(false); });
    }, 250);
    return () => { cancelled = true; window.clearTimeout(t); };
  }, [repoFullName, branch, repo]);

  function pick(r: GitHubRepo) {
    setRepo(r);
    const base = r.full_name.split('/')[1] || r.full_name;
    setName(base);
    setSlug(slugify(base));
    setBranch(r.default_branch || 'main');
    setError('');
  }

  async function deploy() {
    setError('');
    if (!name || !slug) {
      setError('Nama dan slug wajib diisi.');
      return;
    }
    setBusy(true);
    try {
      const project = await apiFetch<Project>('/api/v1/projects', {
        method: 'POST',
        body: JSON.stringify({
          name,
          slug,
          repo_full_name: repoFullName,
          branch,
          preset,
          output_dir: preset === 'react-static' || preset === 'go-binary' ? outputDir : '',
          build_target: preset === 'go-binary' ? buildTarget : '',
          health_check_path: healthPath,
          github_installation_id: repo?.installation_id || 0,
        }),
      });
      // A database is created only when one was chosen, before the first
      // deploy so the app starts with its connection variables.
      let warning = '';
      const engine = preset === 'react-static' ? '' : database;
      if (engine) {
        try {
          await apiFetch(`/api/v1/projects/${project.id}/database`, { method: 'POST', body: JSON.stringify({ engine }) });
        } catch (err) {
          warning = `Project dibuat, tapi database belum: ${(err as Error).message}. Buat dari tab Environment.`;
        }
      }
      if (repoFullName) {
        await apiFetch(`/api/v1/projects/${project.id}/deployments`, {
          method: 'POST',
          body: JSON.stringify({ commit_sha: 'manual-trigger' }),
        });
      }
      setRepo(null);
      setManualRepo('');
      setQuery('');
      setDatabase('');
      await onCreated(project, warning || undefined);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  if (!repo && !manualRepo) {
    return (
      <div className="card">
        <h3>Import Git Repository</h3>
        {appMode && repos.length === 0 && (
          <p style={{ color: 'var(--muted)' }}>
            Belum ada repository yang bisa diakses.{' '}
            {canInstall && <button className="nav-btn bordered" onClick={onInstall}>Pasang GitHub App</button>}
          </p>
        )}
        {repos.length > 0 && (
          <>
            <input
              placeholder="Cari repository…"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              style={{ width: '100%', marginBottom: 10 }}
            />
            <div className="repo-list">
              {filtered.map((r) => (
                <div key={`${r.installation_id || 0}/${r.full_name}`} className="repo-item">
                  <div>
                    <strong>{r.full_name}</strong>
                    <span className="muted"> · {r.default_branch}{r.private ? ' · private' : ''}</span>
                  </div>
                  <button className="primary" onClick={() => pick(r)}>Import</button>
                </div>
              ))}
              {filtered.length === 0 && <p className="muted">Tidak ada repository yang cocok.</p>}
            </div>
          </>
        )}
        <div className="row" style={{ marginTop: 12 }}>
          <input
            placeholder="atau ketik owner/repo publik"
            onKeyDown={(e) => {
              const v = (e.target as HTMLInputElement).value.trim();
              if (e.key === 'Enter' && /^[\w.-]+\/[\w.-]+$/.test(v)) {
                setManualRepo(v);
                const base = v.split('/')[1];
                setName(base);
                setSlug(slugify(base));
              }
            }}
          />
          {canInstall && appMode && repos.length > 0 && (
            <button className="nav-btn bordered" onClick={onInstall}>Tambah akun/organisasi GitHub</button>
          )}
        </div>
      </div>
    );
  }

  return (
    <div className="card">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h3 style={{ margin: 0 }}>Konfigurasi {repoFullName}</h3>
        <button className="nav-btn" onClick={() => { setRepo(null); setManualRepo(''); setDetected(undefined); }}>Ganti repository</button>
      </div>
      {error && <p style={{ color: 'var(--danger)' }}>{error}</p>}
      <div className={`detect ${detected ? 'ok' : ''}`} role="status">
        {detecting ? (
          <span className="muted">Mendeteksi framework…</span>
        ) : detected ? (
          <>
            <span>Terdeteksi: <strong>{detected.framework}</strong>. Pengaturan di bawah sudah diisi; ubah bila perlu.</span>
            {detected.notes?.map((n) => <span key={n} className="detect-note">{n}</span>)}
          </>
        ) : detected === null ? (
          <span className="muted">Framework tidak terdeteksi otomatis. Pilih manual di bawah.</span>
        ) : null}
      </div>
      <div className="form-grid">
        <label>Nama project<input value={name} onChange={(e) => setName(e.target.value)} /></label>
        <label>Slug (URL)<input value={slug} onChange={(e) => setSlug(slugify(e.target.value))} /></label>
        <label>
          Branch produksi
          {branches.length > 0 ? (
            <select value={branch} onChange={(e) => setBranch(e.target.value)}>
              {branches.map((b) => <option key={b.name} value={b.name}>{b.name}</option>)}
            </select>
          ) : (
            <input value={branch} onChange={(e) => setBranch(e.target.value)} />
          )}
        </label>
        <label>
          Framework
          <select value={preset} onChange={(e) => setPreset(e.target.value as Project['preset'])}>
            <option value="react-static">Static (React/Vite/HTML)</option>
            <option value="nextjs-node">Next.js (server)</option>
            <option value="go-binary">Go server</option>
            <option value="laravel">Laravel (PHP)</option>
            <option value="wordpress">WordPress (PHP)</option>
          </select>
        </label>
        {preset === 'react-static' ? (
          <label>Folder output<input placeholder="dist" value={outputDir} onChange={(e) => setOutputDir(e.target.value)} /></label>
        ) : preset === 'go-binary' ? (
          <>
            <label>Package Go<input placeholder="." value={buildTarget} onChange={(e) => setBuildTarget(e.target.value)} /></label>
            <label>Frontend (opsional)<input placeholder="frontend/dist" value={outputDir} onChange={(e) => setOutputDir(e.target.value)} /></label>
          </>
        ) : null}
        {preset !== 'react-static' && (
          <label>
            Database
            <select value={database} onChange={(e) => setDatabase(e.target.value as '' | 'mariadb' | 'postgres')}>
              <option value="">Tidak ada</option>
              <option value="mariadb">MariaDB (MySQL)</option>
              {preset !== 'wordpress' && <option value="postgres">PostgreSQL</option>}
            </select>
          </label>
        )}
        <label>
          Health check
          <input placeholder={preset === 'wordpress' ? '/arvedeploy-health.php' : '/'} value={healthPath} onChange={(e) => setHealthPath(e.target.value)} />
        </label>
      </div>
      {preset === 'go-binary' && (
        <p className="muted">
          Server Go harus listen di port dari variabel <code>PORT</code>. Kalau aplikasi memakai variabel lain, isi di Environment,
          misalnya <code>APP_ADDR=127.0.0.1:${'{'}PORT{'}'}</code>. Package Go boleh di subfolder (<code>./backend/cmd/server</code>).
          Frontend: folder hasil build (mis. <code>frontend/dist</code>); <code>npm run build</code> dijalankan di folder di atasnya dan hasilnya
          disertakan sebagai folder <code>public/</code> di samping aplikasi.
        </p>
      )}
      {preset === 'nextjs-node' && (
        <p className="muted">Tambahkan <code>output: 'standalone'</code> di <code>next.config.js</code>. Untuk situs yang seluruhnya static, pilih Static dengan folder output <code>out</code> dan <code>output: 'export'</code>.</p>
      )}
      {preset === 'wordpress' && (
        <p className="muted">
          Repo boleh berisi WordPress lengkap, atau hanya folder <code>wp-content</code> (tema/plugin): inti WordPress versi stabil
          terbaru diunduh saat deploy dan diverifikasi checksum. <code>wp-config.php</code> dibuat otomatis dari Environment
          (<code>DB_*</code>): pilih Database MariaDB di atas, atau buat nanti di Environment lalu deploy ulang.
          Upload media disimpan permanen di luar release; instal plugin/update dari wp-admin dimatikan (lewat Git + deploy).
        </p>
      )}
      {preset === 'laravel' && (
        <p className="muted">
          PHP (FrankenPHP + Composer) dipasang otomatis bila belum ada. Saat deploy: <code>composer install</code>, build Vite bila ada
          <code> package.json</code>, lalu <code>php artisan migrate --force</code> sebelum traffic dipindah. Scheduler dan queue worker
          berjalan otomatis. Isi <code>DB_*</code> di Environment untuk MySQL/PostgreSQL; tanpa itu dipakai SQLite yang persisten.
          Health check Laravel 11+: <code>/up</code>.
        </p>
      )}
      <button className="primary" disabled={busy} onClick={() => void deploy()}>{busy ? 'Membuat…' : 'Deploy'}</button>
    </div>
  );
}
