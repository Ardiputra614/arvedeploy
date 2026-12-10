import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  apiFetch,
  setCsrfToken,
  statusBadge,
  Project,
  Deployment,
  Domain,
  EnvVar,
  ServerMonitoring,
  NotificationItem,
  GitHubAppStatus,
  GitHubConnection,
  GitHubRepo,
  SessionUser,
  TERMINAL_STATUSES,
} from './api';
import LoginPage from './LoginPage';
import NewProject from './NewProject';
import GitHubSettings, { startAppInstall } from './GitHubSettings';
import Toolchains from './Toolchains';
import ProjectDatabase from './ProjectDatabase';

type Page = 'projects' | 'deployments' | 'domains' | 'environment' | 'logs' | 'monitoring' | 'toolchains' | 'settings';

const PAGES: { id: Page; label: string }[] = [
  { id: 'projects', label: 'Projects' },
  { id: 'deployments', label: 'Deployments' },
  { id: 'domains', label: 'Domains' },
  { id: 'environment', label: 'Environment' },
  { id: 'logs', label: 'Logs' },
  { id: 'monitoring', label: 'Monitoring' },
  { id: 'toolchains', label: 'Toolchain' },
  { id: 'settings', label: 'Settings' },
];

const INSTALL_MESSAGES: Record<string, string> = {
  ok: 'GitHub App terhubung. Pilih repository untuk di-deploy.',
  requested: 'Permintaan instalasi dikirim; pemilik organisasi perlu menyetujuinya di GitHub.',
  updated: 'Akses repository GitHub App diperbarui.',
  invalid_state: 'Instalasi tidak bisa diverifikasi. Bila app dipasang langsung dari GitHub, buka Settings lalu klik "Sinkronkan instalasi yang sudah ada".',
  invalid_installation: 'Instalasi GitHub App tidak dikenali.',
  forbidden: 'Hanya owner/admin yang bisa menghubungkan GitHub.',
  not_configured: 'GitHub App belum dikonfigurasi di server.',
  save_failed: 'Instalasi gagal disimpan.',
  app_created: 'GitHub App dibuat. Server sedang dimuat ulang; sebentar lagi kamu diarahkan untuk memilih repository…',
  app_exists: 'GitHub App sudah terpasang di server ini.',
  manifest_failed: 'GitHub App tidak bisa diambil dari GitHub (kode kedaluwarsa?). Coba lagi dari Settings.',
  apply_failed: 'GitHub App dibuat di GitHub, tapi gagal disimpan di server. Lihat: arvedeploy logs api',
};

// After the GitHub App is created the services restart; wait until the API
// reports it, then continue to the installation (repository selection).
async function continueAfterAppCreated() {
  for (let i = 0; i < 45; i++) {
    await new Promise((r) => setTimeout(r, 2000));
    try {
      const app = await apiFetch<GitHubAppStatus>('/api/v1/github/app');
      if (app.configured) {
        await startAppInstall();
        return true;
      }
    } catch {
      // API restarting
    }
  }
  return false;
}

function readAndClearParams(): { loginError?: string; install?: string } {
  const params = new URLSearchParams(window.location.search);
  const out = { loginError: params.get('login_error') || undefined, install: params.get('github_install') || undefined };
  if (out.loginError || out.install) window.history.replaceState(null, '', '/');
  return out;
}

function timeAgo(iso?: string): string {
  if (!iso) return '';
  const s = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 1000));
  if (s < 60) return `${s} dtk lalu`;
  if (s < 3600) return `${Math.round(s / 60)} mnt lalu`;
  if (s < 86400) return `${Math.round(s / 3600)} jam lalu`;
  return `${Math.round(s / 86400)} hari lalu`;
}

function projectURL(domains: Domain[] | undefined): string {
  const d = domains?.[0];
  if (!d) return '';
  return `${d.tls_status === 'active' ? 'https' : 'http'}://${d.hostname}`;
}

export default function App() {
  const params = useMemo(readAndClearParams, []);
  const [page, setPage] = useState<Page>('projects');
  const [user, setUser] = useState<SessionUser | null>(null);
  const [checkedSession, setCheckedSession] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState(params.install ? INSTALL_MESSAGES[params.install] || '' : '');

  const [projects, setProjects] = useState<Project[]>([]);
  const [selectedProjectId, setSelectedProjectId] = useState('');
  const [projDeployments, setProjDeployments] = useState<Record<string, Deployment[]>>({});
  const [projDomains, setProjDomains] = useState<Record<string, Domain[]>>({});
  const [envVars, setEnvVars] = useState<EnvVar[]>([]);
  const [serverStats, setServerStats] = useState<ServerMonitoring | null>(null);
  const [notifications, setNotifications] = useState<NotificationItem[]>([]);
  const [logs, setLogs] = useState<{ seq: number; level: string; message: string }[]>([]);
  const [logDeploymentId, setLogDeploymentId] = useState('');
  const [logFilter, setLogFilter] = useState<'all' | 'info' | 'warn' | 'error'>('all');
  const [showNew, setShowNew] = useState(false);

  const [ghApp, setGhApp] = useState<GitHubAppStatus | null>(null);
  const [ghLegacy, setGhLegacy] = useState<GitHubConnection | null>(null);
  const [ghRepos, setGhRepos] = useState<GitHubRepo[]>([]);

  const [confirmAction, setConfirmAction] = useState<{ title: string; onConfirm: () => Promise<void> } | null>(null);
  const [newDomain, setNewDomain] = useState('');
  const [envKey, setEnvKey] = useState('');
  const [envVal, setEnvVal] = useState('');
  const [envScope, setEnvScope] = useState<'runtime' | 'build'>('runtime');

  const selectedRef = useRef(selectedProjectId);
  selectedRef.current = selectedProjectId;

  const deployments = projDeployments[selectedProjectId] || [];
  const domains = projDomains[selectedProjectId] || [];
  const selectedProject = projects.find((p) => p.id === selectedProjectId);

  const loadDashboardData = useCallback(async (projId?: string) => {
    try {
      const [projRes, monRes, notifRes] = await Promise.all([
        apiFetch<{ projects: Project[] | null }>('/api/v1/projects'),
        apiFetch<ServerMonitoring>('/api/v1/monitoring/server').catch(() => null),
        apiFetch<{ notifications: NotificationItem[] | null }>('/api/v1/notifications').catch(() => ({ notifications: [] })),
      ]);
      const list = projRes.projects || [];
      setProjects(list);
      setServerStats(monRes);
      setNotifications(notifRes.notifications || []);

      const perProject = await Promise.all(list.map(async (p) => {
        const [dep, dom] = await Promise.all([
          apiFetch<{ deployments: Deployment[] | null }>(`/api/v1/projects/${p.id}/deployments`).catch(() => ({ deployments: [] })),
          apiFetch<{ domains: Domain[] | null }>(`/api/v1/projects/${p.id}/domains`).catch(() => ({ domains: [] })),
        ]);
        return [p.id, dep.deployments || [], dom.domains || []] as const;
      }));
      setProjDeployments(Object.fromEntries(perProject.map(([id, d]) => [id, d] as const)));
      setProjDomains(Object.fromEntries(perProject.map(([id, , d]) => [id, d] as const)));

      const activeId = projId || selectedRef.current || list[0]?.id || '';
      setSelectedProjectId(activeId);
      if (activeId) {
        const envRes = await apiFetch<{ env_vars: EnvVar[] | null }>(`/api/v1/projects/${activeId}/env`).catch(() => ({ env_vars: [] }));
        setEnvVars(envRes.env_vars || []);
      }
      setError('');
    } catch (e) {
      setError((e as Error).message);
    }
  }, []);

  const loadGitHub = useCallback(async () => {
    try {
      const app = await apiFetch<GitHubAppStatus>('/api/v1/github/app');
      setGhApp(app);
      if (app.configured) {
        setGhLegacy(null);
        if (app.installations.length > 0) {
          const repos = await apiFetch<{ repositories: GitHubRepo[] | null }>('/api/v1/github/repos');
          setGhRepos(repos.repositories || []);
        } else {
          setGhRepos([]);
        }
        return;
      }
      const conn = await apiFetch<GitHubConnection>('/api/v1/github/connection');
      setGhLegacy(conn);
      if (conn.connected) {
        const repos = await apiFetch<{ repositories: GitHubRepo[] | null }>('/api/v1/github/repos');
        setGhRepos(repos.repositories || []);
      } else {
        setGhRepos([]);
      }
    } catch {
      // Members without server.manage cannot list GitHub settings.
      setGhApp(null);
      setGhLegacy(null);
      setGhRepos([]);
    }
  }, []);

  async function afterLogin(u: SessionUser) {
    setUser(u);
    await Promise.all([loadDashboardData(), loadGitHub()]);
  }

  useEffect(() => {
    apiFetch<{ user: SessionUser; csrf_token?: string }>('/api/v1/me')
      .then(async (res) => {
        if (res.csrf_token) setCsrfToken(res.csrf_token);
        await afterLogin(res.user);
        if (params.install === 'ok') setShowNew(true);
        if (params.install === 'app_created') {
          const ok = await continueAfterAppCreated();
          if (!ok) setNotice('GitHub App dibuat, tapi server belum memuatnya. Muat ulang halaman, lalu buka Settings.');
        }
      })
      .catch(() => setUser(null))
      .finally(() => setCheckedSession(true));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // Refresh while any deployment is still running, like a live build view.
  const anyRunning = useMemo(
    () => Object.values(projDeployments).some((list) => list.some((d) => !TERMINAL_STATUSES.includes(d.status))),
    [projDeployments],
  );
  useEffect(() => {
    if (!user) return;
    const t = window.setInterval(() => void loadDashboardData(), anyRunning ? 4000 : 30000);
    return () => window.clearInterval(t);
  }, [user, anyRunning, loadDashboardData]);

  const streamId = logDeploymentId || deployments[0]?.id || '';
  useEffect(() => {
    if (page !== 'logs' || !streamId) return;
    setLogs([]);
    const es = new EventSource(`/api/v1/deployments/${streamId}/stream`, { withCredentials: true });
    es.addEventListener('log', (evt) => {
      const parsed = JSON.parse((evt as MessageEvent).data);
      setLogs((prev) => (prev.some((l) => l.seq === parsed.seq) ? prev : [...prev, parsed]));
    });
    return () => es.close();
  }, [page, streamId]);

  async function handleLogout() {
    await apiFetch('/api/v1/auth/logout', { method: 'POST' }).catch(() => undefined);
    setCsrfToken('');
    setUser(null);
  }

  async function redeploy(projectId: string) {
    try {
      await apiFetch(`/api/v1/projects/${projectId}/deployments`, {
        method: 'POST',
        body: JSON.stringify({ commit_sha: 'manual-trigger' }),
      });
      await loadDashboardData(projectId);
    } catch (e) {
      setError((e as Error).message);
    }
  }

  function confirm(title: string, onConfirm: () => Promise<void>) {
    setConfirmAction({ title, onConfirm });
  }

  if (!checkedSession) return null;
  if (!user) return <LoginPage onLoggedIn={afterLogin} initialError={params.loginError} />;

  const fmtGiB = (b: number) => `${(b / (1024 ** 3)).toFixed(2)} GiB`;
  const canManageGitHub = ghApp !== null;
  const appMode = !!ghApp?.configured;

  return (
    <div className="layout">
      <aside className="sidebar">
        <div className="brand">ARVEDEPLOY</div>
        {PAGES.map((p) => (
          <button key={p.id} className={`nav-btn ${page === p.id ? 'active' : ''}`} onClick={() => setPage(p.id)}>
            {p.label}
          </button>
        ))}
        <div style={{ marginTop: 'auto', fontSize: '0.8rem', color: 'var(--muted)' }}>
          <div>{user.github_login ? `@${user.github_login}` : user.email}</div>
          <button className="nav-btn" onClick={handleLogout}>Logout</button>
        </div>
      </aside>

      <main className="main">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 16 }}>
          <h1 style={{ margin: 0, fontSize: '1.35rem' }}>{PAGES.find((p) => p.id === page)?.label}</h1>
          {page !== 'projects' && page !== 'settings' && page !== 'monitoring' && projects.length > 0 && (
            <select value={selectedProjectId} onChange={(e) => { setLogDeploymentId(''); void loadDashboardData(e.target.value); }}>
              {projects.map((p) => <option key={p.id} value={p.id}>{p.name} ({p.branch})</option>)}
            </select>
          )}
          {page === 'projects' && (
            <button className="primary" onClick={() => setShowNew((v) => !v)}>{showNew ? 'Tutup' : 'Project baru'}</button>
          )}
        </div>

        {notice && (
          <div className="card notice">
            {notice} <button className="nav-btn" onClick={() => setNotice('')}>×</button>
          </div>
        )}
        {error && <div className="card" style={{ borderColor: 'var(--danger)' }}>{error}</div>}

        {page === 'projects' && (
          <>
            {(showNew || projects.length === 0) && (
              <NewProject
                repos={ghRepos}
                appMode={appMode}
                canInstall={appMode && canManageGitHub}
                onInstall={() => void startAppInstall().catch((e) => setError((e as Error).message))}
                onCreated={async (p) => {
                  setShowNew(false);
                  await loadDashboardData(p.id);
                  setPage('deployments');
                }}
              />
            )}
            <div className="project-grid">
              {projects.map((p) => {
                const latest = projDeployments[p.id]?.[0];
                const url = projectURL(projDomains[p.id]);
                return (
                  <div key={p.id} className="card project-card">
                    <div className="row" style={{ justifyContent: 'space-between' }}>
                      <strong>{p.name}</strong>
                      <span className={`badge ${statusBadge(latest?.status || p.status)}`}>{latest?.status || p.status}</span>
                    </div>
                    {url ? <a href={url} target="_blank" rel="noreferrer" className="link">{url.replace(/^https?:\/\//, '')}</a> : <span className="muted">Belum ada domain</span>}
                    <div className="muted small">
                      {p.repo_full_name ? (
                        <a href={`https://github.com/${p.repo_full_name}/tree/${p.branch}`} target="_blank" rel="noreferrer" className="muted">
                          {p.repo_full_name} @ {p.branch}
                        </a>
                      ) : 'Upload artifact'}
                      {' · '}{p.preset === 'react-static' ? 'Static' : p.preset === 'nextjs-node' ? 'Next.js' : p.preset === 'laravel' ? 'Laravel' : p.preset === 'wordpress' ? 'WordPress' : 'Go'}
                    </div>
                    {latest && (
                      <div className="muted small">
                        <code>{latest.commit_sha.slice(0, 7)}</code> · {latest.trigger_type === 'github_webhook' ? 'push' : latest.trigger_type} · {timeAgo(latest.started_at)}
                      </div>
                    )}
                    <div className="row" style={{ marginTop: 8 }}>
                      <button className="nav-btn bordered" onClick={() => { void loadDashboardData(p.id); setPage('deployments'); }}>Deployments</button>
                      {p.repo_full_name && <button className="nav-btn bordered" onClick={() => void redeploy(p.id)}>Deploy ulang</button>}
                    </div>
                  </div>
                );
              })}
            </div>
            {notifications.length > 0 && (
              <div className="card">
                <h3>Notifikasi terbaru</h3>
                <ul>{notifications.slice(0, 5).map((n) => <li key={n.id}><strong>[{n.severity}]</strong> {n.title} — {n.message}</li>)}</ul>
              </div>
            )}
          </>
        )}

        {page === 'deployments' && (
          <div className="card">
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
              <h3 style={{ margin: 0 }}>Riwayat deployment {selectedProject ? `— ${selectedProject.name}` : ''}</h3>
              {selectedProject?.repo_full_name && (
                <button className="primary" onClick={() => void redeploy(selectedProjectId)}>Deploy branch {selectedProject.branch}</button>
              )}
            </div>
            <table>
              <thead><tr><th>Commit</th><th>Pemicu</th><th>Status</th><th>Mulai</th><th>Aksi</th></tr></thead>
              <tbody>
                {deployments.map((d) => (
                  <tr key={d.id}>
                    <td>
                      {selectedProject?.repo_full_name && /^[0-9a-f]{40}$/i.test(d.commit_sha) ? (
                        <a className="link" href={`https://github.com/${selectedProject.repo_full_name}/commit/${d.commit_sha}`} target="_blank" rel="noreferrer"><code>{d.commit_sha.slice(0, 7)}</code></a>
                      ) : <code>{d.commit_sha.slice(0, 8)}</code>}
                    </td>
                    <td>{d.trigger_type === 'github_webhook' ? 'git push' : d.trigger_type}</td>
                    <td>
                      <span className={`badge ${statusBadge(d.status)}`}>{d.status}</span>
                      {d.error_message && <div className="muted small">{d.error_message}</div>}
                    </td>
                    <td className="muted small">{timeAgo(d.started_at)}</td>
                    <td className="row">
                      <button className="nav-btn bordered" onClick={() => { setLogDeploymentId(d.id); setPage('logs'); }}>Log</button>
                      {d.release_id && d.status === 'SUCCESS' && (
                        <button className="danger" onClick={() => confirm(`Rollback ke release ${d.release_id}?`, async () => {
                          await apiFetch(`/api/v1/deployments/${d.id}/rollback`, { method: 'POST' });
                          await loadDashboardData(selectedProjectId);
                        })}>Rollback</button>
                      )}
                    </td>
                  </tr>
                ))}
                {deployments.length === 0 && <tr><td colSpan={5} className="muted">Belum ada deployment.</td></tr>}
              </tbody>
            </table>
          </div>
        )}

        {page === 'domains' && (
          <div className="card">
            <h3>Domain &amp; HTTPS</h3>
            <div className="row" style={{ marginBottom: 12 }}>
              <input placeholder="app.example.com" value={newDomain} onChange={(e) => setNewDomain(e.target.value)} />
              <button className="primary" onClick={async () => {
                if (!selectedProjectId || !newDomain) return;
                try {
                  await apiFetch(`/api/v1/projects/${selectedProjectId}/domains`, {
                    method: 'POST',
                    body: JSON.stringify({ hostname: newDomain.trim().toLowerCase() }),
                  });
                  setNewDomain('');
                  await loadDashboardData(selectedProjectId);
                } catch (e) {
                  setError((e as Error).message);
                }
              }}>Tambah domain</button>
            </div>
            <p className="muted small">Arahkan DNS A record domain ke IP server ini. HTTPS dibuat otomatis setelah deploy berikutnya bila SSL mode = auto.</p>
            <table>
              <thead><tr><th>Hostname</th><th>HTTPS</th><th /></tr></thead>
              <tbody>
                {domains.map((dom) => (
                  <tr key={dom.id}>
                    <td><a className="link" href={`${dom.tls_status === 'active' ? 'https' : 'http'}://${dom.hostname}`} target="_blank" rel="noreferrer">{dom.hostname}</a></td>
                    <td><span className={`badge ${dom.tls_status === 'active' ? 'ok' : dom.tls_status === 'failed' ? 'err' : 'warn'}`}>{dom.tls_status}</span></td>
                    <td className="row">
                      {dom.tls_status !== 'active' && (
                        <button className="nav-btn bordered" onClick={async () => {
                          try {
                            await apiFetch(`/api/v1/projects/${selectedProjectId}/domains/${dom.id}/tls`, { method: 'POST' });
                          } catch (e) {
                            setError((e as Error).message);
                          }
                          await loadDashboardData(selectedProjectId);
                        }}>Buat HTTPS</button>
                      )}
                      <button className="danger" onClick={() => confirm(`Hapus domain ${dom.hostname}?`, async () => {
                        await apiFetch(`/api/v1/projects/${selectedProjectId}/domains/${dom.id}`, { method: 'DELETE' });
                        await loadDashboardData(selectedProjectId);
                      })}>Hapus</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}

        {page === 'environment' && selectedProjectId && (projects.find((p) => p.id === selectedProjectId)?.preset === 'laravel' || projects.find((p) => p.id === selectedProjectId)?.preset === 'wordpress') && (
          <ProjectDatabase projectId={selectedProjectId} onCreated={() => loadDashboardData(selectedProjectId)} />
        )}

        {page === 'environment' && (
          <div className="card">
            <h3>Environment variables (terenkripsi, selalu disamarkan)</h3>
            <div className="row" style={{ marginBottom: 12 }}>
              <input placeholder="KEY_NAME" value={envKey} onChange={(e) => setEnvKey(e.target.value)} />
              <input type="password" placeholder="Nilai rahasia" value={envVal} onChange={(e) => setEnvVal(e.target.value)} />
              <select value={envScope} onChange={(e) => setEnvScope(e.target.value as 'runtime' | 'build')}>
                <option value="runtime">runtime</option>
                <option value="build">build</option>
              </select>
              <button className="primary" onClick={async () => {
                if (!selectedProjectId || !envKey) return;
                try {
                  await apiFetch(`/api/v1/projects/${selectedProjectId}/env/${encodeURIComponent(envKey)}`, {
                    method: 'PUT',
                    body: JSON.stringify({ value: envVal, scope: envScope }),
                  });
                  setEnvKey(''); setEnvVal('');
                  await loadDashboardData(selectedProjectId);
                } catch (e) {
                  setError((e as Error).message);
                }
              }}>Simpan</button>
            </div>
            <p className="muted small">Perubahan berlaku pada deployment berikutnya.</p>
            <table>
              <thead><tr><th>Key</th><th>Scope</th><th>Nilai</th><th /></tr></thead>
              <tbody>
                {envVars.map((ev) => (
                  <tr key={ev.id}>
                    <td><code>{ev.key}</code></td><td>{ev.scope}</td><td><code>{ev.masked_value}</code></td>
                    <td>
                      <button className="danger" onClick={() => confirm(`Hapus ${ev.key} (${ev.scope})?`, async () => {
                        await apiFetch(`/api/v1/projects/${selectedProjectId}/env/${encodeURIComponent(ev.key)}?scope=${ev.scope}`, { method: 'DELETE' });
                        await loadDashboardData(selectedProjectId);
                      })}>Hapus</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}

        {page === 'logs' && (
          <div className="card">
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 10 }}>
              <h3 style={{ margin: 0 }}>Log build &amp; deploy {streamId && <code>{streamId}</code>}</h3>
              <div className="row">
                <select value={streamId} onChange={(e) => setLogDeploymentId(e.target.value)}>
                  {deployments.map((d) => <option key={d.id} value={d.id}>{d.commit_sha.slice(0, 7)} · {d.status}</option>)}
                </select>
                <select value={logFilter} onChange={(e) => setLogFilter(e.target.value as typeof logFilter)}>
                  <option value="all">Semua</option>
                  <option value="info">info</option>
                  <option value="warn">warn</option>
                  <option value="error">error</option>
                </select>
              </div>
            </div>
            <div className="log-box">
              {logs.filter((l) => logFilter === 'all' || l.level === logFilter).map((l) => (
                <div key={l.seq} className={`log-${l.level}`}>[{l.level.toUpperCase()}] {l.message}</div>
              ))}
              {logs.length === 0 && <div style={{ color: 'var(--muted)' }}>Menunggu log…</div>}
            </div>
          </div>
        )}

        {page === 'monitoring' && (
          <div className="card">
            <h3>Resource server</h3>
            {serverStats ? (
              <div className="grid">
                <div><div className="muted small">Total RAM</div><div className="metric">{fmtGiB(serverStats.total_mem_bytes)}</div></div>
                <div><div className="muted small">RAM bebas</div><div className="metric">{fmtGiB(serverStats.free_mem_bytes)}</div></div>
                <div><div className="muted small">Disk bebas</div><div className="metric">{fmtGiB(serverStats.free_disk_bytes)}</div></div>
                <div><div className="muted small">Project</div><div className="metric">{projects.length}</div></div>
              </div>
            ) : <p className="muted">Metrik tidak tersedia untuk akun ini.</p>}
          </div>
        )}

        {page === 'toolchains' && <Toolchains confirm={confirm} />}

        {page === 'settings' && (
          <>
            <GitHubSettings
              app={ghApp}
              legacy={ghLegacy}
              onChanged={async () => { await loadGitHub(); }}
              confirm={confirm}
            />
            <div className="card">
              <h3>Server</h3>
              <p>Access mode: <strong>{serverStats?.access_mode ?? '-'}</strong> · SSL mode: <strong>{serverStats?.ssl_mode ?? '-'}</strong></p>
            </div>
          </>
        )}

        {confirmAction && (
          <div className="modal-backdrop">
            <div className="modal">
              <h3>Konfirmasi</h3>
              <p>{confirmAction.title}</p>
              <div className="row" style={{ justifyContent: 'flex-end' }}>
                <button className="nav-btn" onClick={() => setConfirmAction(null)}>Batal</button>
                <button className="danger" onClick={async () => {
                  try {
                    await confirmAction.onConfirm();
                  } catch (e) {
                    setError((e as Error).message);
                  }
                  setConfirmAction(null);
                }}>Lanjutkan</button>
              </div>
            </div>
          </div>
        )}
      </main>
    </div>
  );
}
