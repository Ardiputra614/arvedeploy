import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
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
  NATIVE_PRESETS,
  presetLabel,
  HTTPSSettings,
  httpsErrorMessage,
  lostWhileWaiting,
  githubRunURL,
} from './api';
import FileManager from './FileManager';
import AppLogs from './AppLogs';
import BuildSettings from './BuildSettings';
import BuildPlace from './BuildPlace';
import EnvImport from './EnvImport';
import LoginPage from './LoginPage';
import NewProject from './NewProject';
import GitHubSettings, { startAppInstall } from './GitHubSettings';
import Toolchains from './Toolchains';
import Databases from './Databases';
import ProjectDatabase from './ProjectDatabase';
import DatabaseManage from './DatabaseManage';
import HttpsSettingsCard from './HttpsSettings';
import TwoStepLogin from './TwoStepLogin';
import DeleteProject from './DeleteProject';
import DeployProgress, { DeployPill, isRecentlyFinished, isRunning, isWaitingForGitHub, shortSHA, stepLabel, triggerLabel } from './DeployProgress';
// The terminal (xterm.js) is loaded only when its tab is opened.
const ProjectTerminal = lazy(() => import('./Terminal'));

type Page = 'projects' | 'project' | 'monitoring' | 'databases' | 'toolchains' | 'settings';
type Tab = 'overview' | 'deployments' | 'logs' | 'applogs' | 'domains' | 'environment' | 'files' | 'terminal';

const TABS: { id: Tab; label: string; native?: boolean; owner?: boolean }[] = [
  { id: 'overview', label: 'Ringkasan' },
  { id: 'deployments', label: 'Deployment' },
  { id: 'logs', label: 'Log deploy' },
  { id: 'applogs', label: 'Log aplikasi', native: true },
  { id: 'domains', label: 'Domain' },
  { id: 'environment', label: 'Environment' },
  { id: 'files', label: 'File', native: true },
  { id: 'terminal', label: 'Terminal', native: true, owner: true },
];

const STATUS_LABEL: Record<string, string> = {
  SUCCESS: 'Berhasil', FAILED: 'Gagal', QUEUED: 'Antre', BUILDING: 'Build', DEPLOYING: 'Deploy',
  VALIDATING: 'Persiapan', STARTING: 'Deploy', HEALTH_CHECK: 'Health check', SWITCHING: 'Pindah traffic', VERIFYING: 'Verifikasi',
  CANCELLED: 'Dibatalkan', SUPERSEDED: 'Dilewati', ROLLED_BACK: 'Di-rollback',
  active: 'Aktif', paused: 'Berhenti', degraded: 'Bermasalah', created: 'Baru', ready: 'Siap', deploying: 'Deploy',
};
const statusText = (s: string) => STATUS_LABEL[s] || s;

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

interface IssuingTLS {
  projectId: string;
  hostname: string;
  startedAt: number;
}

const PAGE_TITLE: Record<string, string> = {
  projects: 'Project', monitoring: 'Monitoring', databases: 'Database', toolchains: 'Toolchain', settings: 'Pengaturan',
};

const sleep = (ms: number) => new Promise((r) => window.setTimeout(r, ms));

function projectURL(domains: Domain[] | undefined): string {
  const d = domains?.[0];
  if (!d) return '';
  return `${d.tls_status === 'active' ? 'https' : 'http'}://${d.hostname}`;
}

export default function App() {
  const params = useMemo(readAndClearParams, []);
  const [page, setPage] = useState<Page>('projects');
  const [tab, setTab] = useState<Tab>('overview');
  const [menuOpen, setMenuOpen] = useState(false);
  const [controlBusy, setControlBusy] = useState('');
  const [user, setUser] = useState<SessionUser | null>(null);
  const [checkedSession, setCheckedSession] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState(params.install ? INSTALL_MESSAGES[params.install] || '' : '');

  const [projects, setProjects] = useState<Project[]>([]);
  const [selectedProjectId, setSelectedProjectId] = useState('');
  const [projDeployments, setProjDeployments] = useState<Record<string, Deployment[]>>({});
  const [projDomains, setProjDomains] = useState<Record<string, Domain[]>>({});
  // Newest deployment of each project, polled cheaply for live progress.
  const [latestDeps, setLatestDeps] = useState<Record<string, Deployment>>({});
  const [dismissedDeploys, setDismissedDeploys] = useState<string[]>([]);
  // Kept per project, so one project's variables can never show under another.
  const [projEnv, setProjEnv] = useState<Record<string, EnvVar[]>>({});
  const [serverStats, setServerStats] = useState<ServerMonitoring | null>(null);
  const [notifications, setNotifications] = useState<NotificationItem[]>([]);
  const [logs, setLogs] = useState<{ seq: number; level: string; message: string }[]>([]);
  const [logDeploymentId, setLogDeploymentId] = useState('');
  const [logFilter, setLogFilter] = useState<'all' | 'info' | 'warn' | 'error'>('all');
  const [showNew, setShowNew] = useState(false);

  const [ghApp, setGhApp] = useState<GitHubAppStatus | null>(null);
  const [ghLegacy, setGhLegacy] = useState<GitHubConnection | null>(null);
  const [ghRepos, setGhRepos] = useState<GitHubRepo[]>([]);
  const [httpsSettings, setHttpsSettings] = useState<HTTPSSettings | null>(null);

  const [confirmAction, setConfirmAction] = useState<{ title: string; onConfirm: () => Promise<void> } | null>(null);
  const [newDomain, setNewDomain] = useState('');
  // "Buat HTTPS" requests in flight, by domain id. Kept here so the loading
  // state survives switching tabs or projects while certbot runs.
  const [issuing, setIssuing] = useState<Record<string, IssuingTLS>>({});
  const [clock, setClock] = useState(() => Date.now());
  const [envKey, setEnvKey] = useState('');
  const [envVal, setEnvVal] = useState('');
  const [envScope, setEnvScope] = useState<'runtime' | 'build'>('runtime');
  // Key being changed with the Ubah button; its value is never shown, only replaced.
  const [envEditing, setEnvEditing] = useState<string | null>(null);
  const envValRef = useRef<HTMLInputElement>(null);
  useEffect(() => { setEnvEditing(null); setEnvKey(''); setEnvVal(''); }, [selectedProjectId]);

  // The release rail scrolls sideways on narrow screens; start it at the
  // newest (right-most) release.
  const railRef = useRef<HTMLDivElement>(null);
  const selectedRef = useRef(selectedProjectId);
  selectedRef.current = selectedProjectId;

  const deployments = projDeployments[selectedProjectId] || [];
  const domains = projDomains[selectedProjectId] || [];
  const envVars: EnvVar[] | undefined = projEnv[selectedProjectId]; // undefined while loading
  const selectedProject = projects.find((p) => p.id === selectedProjectId);

  // Every load gets a number. An answer is dropped when a later load of the
  // same data was already shown, so a slow answer never undoes a newer one.
  const loadSeq = useRef(0);
  const shownSeq = useRef<Record<string, number>>({});
  const isNewest = useCallback((what: string, seq: number) => {
    if ((shownSeq.current[what] || 0) > seq) return false;
    shownSeq.current[what] = seq;
    return true;
  }, []);

  // The three lists of one project. When a load fails, what is on screen stays.
  const loadDeployments = useCallback(async (id: string) => {
    const seq = ++loadSeq.current;
    try {
      const res = await apiFetch<{ deployments: Deployment[] | null }>(`/api/v1/projects/${id}/deployments`);
      if (isNewest(`deployments:${id}`, seq)) setProjDeployments((m) => ({ ...m, [id]: res.deployments || [] }));
    } catch {
      setProjDeployments((m) => (m[id] ? m : { ...m, [id]: [] }));
    }
  }, [isNewest]);
  const loadDomains = useCallback(async (id: string) => {
    const seq = ++loadSeq.current;
    try {
      const res = await apiFetch<{ domains: Domain[] | null }>(`/api/v1/projects/${id}/domains`);
      const loadedAt = Date.now();
      const doms = (res.domains || []).map((d) => (d.issuing
        ? { ...d, issuing_started_at: loadedAt - (d.issuing_for_seconds || 0) * 1000 }
        : d));
      if (isNewest(`domains:${id}`, seq)) setProjDomains((m) => ({ ...m, [id]: doms }));
    } catch {
      setProjDomains((m) => (m[id] ? m : { ...m, [id]: [] }));
    }
  }, [isNewest]);
  const loadEnv = useCallback(async (id: string) => {
    const seq = ++loadSeq.current;
    try {
      const res = await apiFetch<{ env_vars: EnvVar[] | null }>(`/api/v1/projects/${id}/env`);
      if (isNewest(`env:${id}`, seq)) setProjEnv((m) => ({ ...m, [id]: res.env_vars || [] }));
    } catch {
      setProjEnv((m) => (m[id] ? m : { ...m, [id]: [] }));
    }
  }, [isNewest]);
  const loadProject = useCallback(async (id: string) => {
    await Promise.all([loadDeployments(id), loadDomains(id), loadEnv(id)]);
  }, [loadDeployments, loadDomains, loadEnv]);

  // Refresh the page data. This never changes which project is open: the user
  // may have moved on while the answers were under way. projId is a project
  // to reload in full besides the open one (it was just changed).
  const deploymentsLoaded = useRef(new Set<string>());
  const loadDashboardData = useCallback(async (projId?: string) => {
    const seq = ++loadSeq.current;
    const full = new Set([projId, selectedRef.current].filter((id): id is string => !!id));
    // Not held up by the general requests below.
    const loads = [...full].map((id) => loadProject(id));
    try {
      const [projRes, monRes, notifRes, httpsRes] = await Promise.all([
        apiFetch<{ projects: Project[] | null }>('/api/v1/projects'),
        apiFetch<ServerMonitoring>('/api/v1/monitoring/server').catch(() => null),
        apiFetch<{ notifications: NotificationItem[] | null }>('/api/v1/notifications').catch(() => ({ notifications: [] })),
        apiFetch<HTTPSSettings>('/api/v1/settings/https').catch(() => null),
      ]);
      const list = projRes.projects || [];
      if (isNewest('general', seq)) {
        setHttpsSettings(httpsRes);
        setProjects(list);
        setServerStats(monRes);
        setNotifications(notifRes.notifications || []);
        // Forget deleted projects.
        const known = new Set([...list.map((p) => p.id), selectedRef.current]);
        const prune = <T,>(m: Record<string, T>) => Object.fromEntries(Object.entries(m).filter(([id]) => known.has(id)));
        setProjDeployments(prune);
        setProjDomains(prune);
        setProjEnv(prune);
      }
      if (!selectedRef.current && list[0]) {
        selectedRef.current = list[0].id;
        setSelectedProjectId(list[0].id);
        full.add(list[0].id);
        loads.push(loadProject(list[0].id));
      }
      for (const { id } of list) {
        if (full.has(id)) {
          deploymentsLoaded.current.add(id);
          continue;
        }
        loads.push(loadDomains(id));
        // Other projects only show their newest deployment, which pollLatest
        // keeps current. One full load makes opening them instant.
        if (!deploymentsLoaded.current.has(id)) {
          deploymentsLoaded.current.add(id);
          loads.push(loadDeployments(id));
        }
      }
      await Promise.all(loads);
      setError('');
    } catch (e) {
      setError((e as Error).message);
    }
  }, [isNewest, loadProject, loadDomains, loadDeployments]);

  const reloadProject = useCallback(() => loadDashboardData(selectedProjectId), [loadDashboardData, selectedProjectId]);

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

  // The newest deployment of a project: the polled one, unless the full
  // list already holds a newer deployment.
  const latestFor = useCallback((projectId: string): Deployment | undefined => {
    const polled = latestDeps[projectId];
    const listed = projDeployments[projectId]?.[0];
    if (!polled) return listed;
    if (!listed || listed.id === polled.id) return polled;
    return new Date(listed.started_at) > new Date(polled.started_at) ? listed : polled;
  }, [latestDeps, projDeployments]);

  // Live progress: poll the newest deployment of every project (one small
  // query), quickly while something runs. When a deployment starts or its
  // status changes, reload the rest of the page data too.
  const latestRef = useRef<Record<string, Deployment> | null>(null);
  const pollLatest = useCallback(async () => {
    if (document.hidden) return;
    try {
      const res = await apiFetch<{ deployments: Deployment[] | null }>('/api/v1/deployments/latest');
      const next: Record<string, Deployment> = {};
      for (const d of res.deployments || []) next[d.project_id] = d;
      const prev = latestRef.current;
      latestRef.current = next;
      setLatestDeps(next);
      if (prev && Object.values(next).some((d) => prev[d.project_id]?.id !== d.id || prev[d.project_id]?.status !== d.status)) {
        void loadDashboardData();
      }
    } catch {
      // Logged out or the API is restarting; the next poll tries again.
    }
  }, [loadDashboardData]);
  const anyRunning = useMemo(() => projects.some((p) => isRunning(latestFor(p.id))), [projects, latestFor]);
  useEffect(() => {
    if (!user) return;
    void pollLatest();
    const t = window.setInterval(() => void pollLatest(), anyRunning ? 2500 : 8000);
    const onVisible = () => { if (!document.hidden) void pollLatest(); };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      window.clearInterval(t);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [user, anyRunning, pollLatest]);
  useEffect(() => {
    if (!user) return;
    const t = window.setInterval(() => void loadDashboardData(), 30000);
    return () => window.clearInterval(t);
  }, [user, loadDashboardData]);
  // Monitoring page: refresh server stats every 5 seconds while it is open and the tab is visible.
  useEffect(() => {
    if (!user || page !== 'monitoring') return;
    let alive = true;
    const load = async () => {
      if (document.hidden) return;
      try {
        const res = await apiFetch<ServerMonitoring>('/api/v1/monitoring/server');
        if (alive) setServerStats(res);
      } catch {
        // Logged out or the API is restarting; the next tick tries again.
      }
    };
    void load();
    const t = window.setInterval(() => void load(), 5000);
    document.addEventListener('visibilitychange', load);
    return () => {
      alive = false;
      window.clearInterval(t);
      document.removeEventListener('visibilitychange', load);
    };
  }, [user, page]);

  const streamId = logDeploymentId || deployments[0]?.id || '';
  useEffect(() => {
    if (page !== 'project' || tab !== 'logs' || !streamId) return;
    setLogs([]);
    const es = new EventSource(`/api/v1/deployments/${streamId}/stream`, { withCredentials: true });
    es.addEventListener('log', (evt) => {
      const parsed = JSON.parse((evt as MessageEvent).data);
      setLogs((prev) => (prev.some((l) => l.seq === parsed.seq) ? prev : [...prev, parsed]));
    });
    return () => es.close();
  }, [page, tab, streamId]);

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

  // Stop a queued or running deployment. The active release keeps serving; a
  // running build or candidate process is stopped by the worker within a few
  // seconds, so the list refreshes shortly after.
  function stopDeployment(d: Deployment) {
    const sha = /^[0-9a-f]{7,}$/i.test(d.commit_sha) ? d.commit_sha.slice(0, 7) : 'manual';
    confirm(`Hentikan deploy ${sha}? Rilis yang aktif tetap berjalan.`, async () => {
      try {
        await apiFetch(`/api/v1/deployments/${d.id}/cancel`, { method: 'POST' });
      } catch (e) {
        setError((e as Error).message);
      }
      await loadDashboardData(d.project_id);
      window.setTimeout(() => { void loadDashboardData(d.project_id); }, 3000);
    });
  }

  async function setMaintenance(projectId: string, enabled: boolean) {
    setControlBusy('maintenance');
    try {
      await apiFetch(`/api/v1/projects/${projectId}/maintenance`, { method: 'POST', body: JSON.stringify({ enabled }) });
      setNotice(enabled ? 'Mode maintenance aktif.' : 'Mode maintenance dimatikan. Situs tampil normal lagi.');
      await loadDashboardData(projectId);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setControlBusy('');
    }
  }

  async function setAutoDeploy(projectId: string, enabled: boolean) {
    setControlBusy('auto-deploy');
    try {
      await apiFetch(`/api/v1/projects/${projectId}/auto-deploy`, { method: 'POST', body: JSON.stringify({ enabled }) });
      setNotice(enabled ? 'Deploy otomatis menyala. Push berikutnya langsung di-deploy.' : 'Deploy otomatis mati. Commit terbaru hanya di-deploy lewat tombol di halaman project.');
      await loadDashboardData(projectId);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setControlBusy('');
    }
  }

  async function control(projectId: string, action: 'restart' | 'stop' | 'start') {
    setControlBusy(action);
    try {
      await apiFetch(`/api/v1/projects/${projectId}/${action}`, { method: 'POST' });
      setNotice(action === 'restart' ? 'Aplikasi di-restart.' : action === 'stop' ? 'Aplikasi dihentikan.' : 'Aplikasi dijalankan.');
      await loadDashboardData(projectId);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setControlBusy('');
    }
  }

  // Requests started from this page, plus any the server reports as running
  // (started before a reload or from another tab).
  const serverJobs = useMemo(() => {
    const out: Record<string, IssuingTLS> = {};
    for (const [projectId, list] of Object.entries(projDomains)) {
      for (const d of list) {
        if (d.issuing) out[d.id] = { projectId, hostname: d.hostname, startedAt: d.issuing_started_at || Date.now() };
      }
    }
    return out;
  }, [projDomains]);
  const tlsJobs = useMemo(() => ({ ...serverJobs, ...issuing }), [serverJobs, issuing]);
  const issuingCount = Object.keys(tlsJobs).length;
  // A request this page did not start: refresh until the server finishes it.
  const watchingServer = Object.keys(serverJobs).some((id) => !issuing[id]);
  useEffect(() => {
    if (!user || !watchingServer) return;
    const t = window.setInterval(() => void loadDashboardData(), 4000);
    return () => window.clearInterval(t);
  }, [user, watchingServer, loadDashboardData]);

  const railKey = `${page}:${tab}:${selectedProjectId}:${deployments[0]?.id || ''}`;
  useEffect(() => {
    const el = railRef.current;
    if (el) el.scrollLeft = el.scrollWidth;
  }, [railKey]);

  // Tick once a second while a certificate is being requested, for the
  // elapsed time on the button.
  useEffect(() => {
    if (!issuingCount) return;
    setClock(Date.now());
    const t = window.setInterval(() => setClock(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [issuingCount]);

  // The sidebar is a drawer on phones: Escape closes it and the page behind
  // it does not scroll while it is open.
  useEffect(() => {
    if (!menuOpen) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setMenuOpen(false); };
    document.addEventListener('keydown', onKey);
    const prev = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      document.removeEventListener('keydown', onKey);
      document.body.style.overflow = prev;
    };
  }, [menuOpen]);

  // After the proxy stopped waiting, the server still finishes the request.
  // Watch the domain until the server records a new attempt.
  async function waitForTLSResult(projectId: string, dom: Domain): Promise<Domain | null> {
    const deadline = Date.now() + 6 * 60 * 1000;
    while (Date.now() < deadline) {
      await sleep(4000);
      try {
        const res = await apiFetch<{ domains: Domain[] | null }>(`/api/v1/projects/${projectId}/domains`);
        const now = (res.domains || []).find((d) => d.id === dom.id);
        if (!now) return null;
        if (now.last_checked_at && now.last_checked_at !== dom.last_checked_at) return now;
      } catch {
        // API briefly unavailable (nginx reload); try again.
      }
    }
    return null;
  }

  async function issueTLS(projectId: string, dom: Domain) {
    if (tlsJobs[dom.id] || Object.keys(tlsJobs).length > 0) return;
    setIssuing((m) => ({ ...m, [dom.id]: { projectId, hostname: dom.hostname, startedAt: Date.now() } }));
    try {
      await apiFetch(`/api/v1/projects/${projectId}/domains/${dom.id}/tls`, { method: 'POST' });
      setNotice(`HTTPS untuk ${dom.hostname} sudah aktif.`);
    } catch (e) {
      if (!lostWhileWaiting(e)) {
        setError(httpsErrorMessage((e as Error).message));
      } else {
        const result = await waitForTLSResult(projectId, dom);
        if (result?.tls_status === 'active') setNotice(`HTTPS untuk ${dom.hostname} sudah aktif.`);
        else if (result?.tls_status === 'failed') setError(`HTTPS untuk ${dom.hostname} gagal dibuat. ${httpsErrorMessage('certificate issuance failed')}`);
        else setNotice(`Sertifikat untuk ${dom.hostname} masih diproses di server. Statusnya di tab Domain berubah sendiri setelah selesai.`);
      }
    } finally {
      setIssuing((m) => {
        const next = { ...m };
        delete next[dom.id];
        return next;
      });
      await loadDashboardData();
    }
  }

  function openProject(id: string, t: Tab = 'overview') {
    setLogDeploymentId('');
    setTab(t);
    setPage('project');
    setMenuOpen(false);
    // Show the project now, with what is already loaded, and refresh only it.
    selectedRef.current = id;
    setSelectedProjectId(id);
    void loadProject(id);
  }

  function go(p: Page) {
    setPage(p);
    setMenuOpen(false);
  }

  function confirm(title: string, onConfirm: () => Promise<void>) {
    setConfirmAction({ title, onConfirm });
  }

  if (!checkedSession) return null;
  if (!user) return <LoginPage onLoggedIn={afterLogin} initialError={params.loginError} />;

  const fmtGiB = (b: number) => `${(b / (1024 ** 3)).toFixed(1)} GiB`;
  const canManageGitHub = ghApp !== null;
  const appMode = !!ghApp?.configured;
  const isNative = !!selectedProject && NATIVE_PRESETS.includes(selectedProject.preset);
  // Only the server owner may open a terminal (the API checks this too).
  const isServerOwner = !!httpsSettings?.can_manage;
  const liveRelease = deployments.find((d) => d.status === 'SUCCESS')?.release_id;
  const selectedURL = projectURL(domains);
  const selectedLatest = selectedProject ? latestFor(selectedProject.id) : undefined;

  const projectStatus = (p: Project) => {
    const latest = latestFor(p.id);
    if (p.status === 'paused') return 'paused';
    if (latest && !TERMINAL_STATUSES.includes(latest.status)) return latest.status;
    if (latest?.status === 'FAILED') return 'FAILED';
    return p.status;
  };
  const dotClass = (st: string) => (st === 'paused' ? '' : statusBadge(st));

  const newProject = (
    <NewProject
      repos={ghRepos}
      appMode={appMode}
      canInstall={appMode && canManageGitHub}
      onInstall={() => void startAppInstall().catch((e) => setError((e as Error).message))}
      onCreated={async (p, warning) => {
        setShowNew(false);
        if (warning) setNotice(warning);
        setProjects((list) => (list.some((x) => x.id === p.id) ? list : [...list, p]));
        openProject(p.id, 'logs');
        void loadDashboardData();
      }}
    />
  );

  return (
    <div className="layout">
      <aside className={`sidebar ${menuOpen ? 'open' : ''}`}>
        <div className="brand">
          <span className="brand-mark" aria-hidden="true">
            <svg viewBox="0 0 16 16" fill="none" stroke="#fff" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <path d="M2 12.5 8 3l6 9.5" /><path d="M5 12.5h6" />
            </svg>
          </span>
          ARVEDEPLOY
        </div>
        <button className={`side-link ${page === 'projects' ? 'active' : ''}`} onClick={() => go('projects')}>
          Project <span className="count">{projects.length}</span>
        </button>
        {projects.map((p) => (
          <button
            key={p.id}
            className={`side-link side-project ${page === 'project' && p.id === selectedProjectId ? 'active' : ''}`}
            onClick={() => openProject(p.id)}
          >
            <span className={`side-dot ${dotClass(projectStatus(p))} ${isRunning(latestFor(p.id)) ? 'pulse' : ''}`} />
            <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{p.name}</span>
          </button>
        ))}
        <div className="nav-group">Server</div>
        <button className={`side-link ${page === 'monitoring' ? 'active' : ''}`} onClick={() => go('monitoring')}>Monitoring</button>
        {isServerOwner && (
          <button className={`side-link ${page === 'databases' ? 'active' : ''}`} onClick={() => go('databases')}>Database</button>
        )}
        <button className={`side-link ${page === 'toolchains' ? 'active' : ''}`} onClick={() => go('toolchains')}>Toolchain</button>
        <button className={`side-link ${page === 'settings' ? 'active' : ''}`} onClick={() => go('settings')}>Pengaturan</button>
        <div className="sidebar-foot">
          <div className="who">{user.github_login ? `@${user.github_login}` : user.email}</div>
          <button onClick={handleLogout}>Keluar</button>
        </div>
      </aside>

      {menuOpen && <div className="sidebar-backdrop" onClick={() => setMenuOpen(false)} aria-hidden="true" />}

      <main className="main">
        <div className="topbar">
          <button className="menu-toggle" onClick={() => setMenuOpen((v) => !v)} aria-label={menuOpen ? 'Tutup menu' : 'Buka menu'} aria-expanded={menuOpen}>
            <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
              <path d="M3 5.5h14M3 10h14M3 14.5h14" />
            </svg>
          </button>
          <span className="topbar-title">{page === 'project' ? selectedProject?.name || 'Project' : PAGE_TITLE[page]}</span>
          {issuingCount > 0 && <span className="badge warn pulse topbar-badge">Membuat HTTPS</span>}
        </div>

        {notice && (
          <div className="card notice" role="status">
            <span>{notice}</span> <button onClick={() => setNotice('')} aria-label="Tutup">×</button>
          </div>
        )}
        {error && (
          <div className="card alert" role="alert">
            <span>{error}</span> <button onClick={() => setError('')} aria-label="Tutup">×</button>
          </div>
        )}

        {page === 'projects' && (
          <>
            <div className="page-head">
              <div>
                <h1>Project</h1>
                <p>Push ke branch produksi otomatis di-build dan di-deploy, kecuali deploy otomatis project itu dimatikan.</p>
              </div>
              {projects.length > 0 && (
                <button className={showNew ? 'ghost' : 'primary'} onClick={() => setShowNew((v) => !v)}>{showNew ? 'Tutup' : 'Project baru'}</button>
              )}
            </div>
            {(showNew || projects.length === 0) && newProject}
            {projects.length > 0 && (
              <div className="card flush">
                <table className="stack">
                  <thead>
                    <tr><th>Project</th><th>Status</th><th className="hide-sm">Alamat</th><th className="hide-sm">Deploy terakhir</th><th /></tr>
                  </thead>
                  <tbody>
                    {projects.map((p) => {
                      const latest = latestFor(p.id);
                      const url = projectURL(projDomains[p.id]);
                      const st = projectStatus(p);
                      return (
                        <tr key={p.id} className="clickable" onClick={() => openProject(p.id)}>
                          <td className="cell-main">
                            <div className="project-name">{p.name}</div>
                            <div className="project-sub">{presetLabel(p.preset)}{p.repo_full_name ? ` · ${p.repo_full_name}` : ''}{p.repo_full_name && p.auto_deploy === false ? ' · deploy manual' : ''}</div>
                          </td>
                          <td>
                            {isRunning(latest) && latest ? <DeployPill deployment={latest} /> : <span className={`badge ${dotClass(st)}`}>{statusText(st)}</span>}
                            {p.maintenance && <span className="badge warn">Maintenance</span>}
                          </td>
                          <td className="hide-sm">
                            {url ? (
                              <a href={url} target="_blank" rel="noreferrer" className="link" onClick={(e) => e.stopPropagation()}>{url.replace(/^https?:\/\//, '')}</a>
                            ) : <span className="faint">Belum ada domain</span>}
                          </td>
                          <td className="hide-sm muted small">
                            {latest ? (
                              <>
                                <code>{shortSHA(latest.commit_sha)}</code>{' '}
                                {isRunning(latest)
                                  ? <>{triggerLabel(latest.trigger_type)} · berjalan</>
                                  : <>{statusText(latest.status).toLowerCase()} {timeAgo(latest.finished_at || latest.started_at)}</>}
                                {latest.commit_message && <div className="faint" style={{ maxWidth: 260, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{latest.commit_message}</div>}
                              </>
                            ) : '—'}
                          </td>
                          <td className="actions">
                            {p.repo_full_name && (
                              p.build_mode === 'github'
                                ? <a className="nav-btn bordered small" href={githubRunURL(p)} target="_blank" rel="noreferrer" onClick={(e) => e.stopPropagation()}>Build di GitHub</a>
                                : <button className="nav-btn bordered small" onClick={(e) => { e.stopPropagation(); void redeploy(p.id); }}>Deploy ulang</button>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
            {notifications.length > 0 && (
              <div className="card">
                <h3>Aktivitas terbaru</h3>
                <table className="stack">
                  <tbody>
                    {notifications.slice(0, 6).map((n) => (
                      <tr key={n.id}>
                        <td className="cell-badge" style={{ width: 110 }}>
                          <span className={`badge ${n.severity === 'critical' ? 'err' : n.severity === 'warning' ? 'warn' : ''}`}>{n.severity === 'critical' ? 'penting' : n.severity === 'warning' ? 'peringatan' : 'info'}</span>
                        </td>
                        <td><strong>{n.title}</strong> <span className="muted">{n.message}</span></td>
                        <td className="muted small hide-sm" style={{ textAlign: 'right' }}>{timeAgo(n.created_at)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </>
        )}

        {page === 'project' && selectedProject && (
          <>
            <div className="project-head">
              <h1>
                {selectedProject.name}
                <span className={`badge ${dotClass(projectStatus(selectedProject))}`}>{statusText(projectStatus(selectedProject))}</span>
                {selectedProject.maintenance && <span className="badge warn">Maintenance</span>}
              </h1>
              <div className="row">
                {selectedURL && <a className="nav-btn bordered" href={selectedURL} target="_blank" rel="noreferrer">Buka situs</a>}
                {selectedProject.maintenance ? (
                  <button className="nav-btn bordered" disabled={!!controlBusy} onClick={() => void setMaintenance(selectedProject.id, false)}>
                    {controlBusy === 'maintenance' ? 'Memproses…' : 'Matikan maintenance'}
                  </button>
                ) : (
                  <button className="nav-btn bordered" disabled={!!controlBusy} onClick={() => confirm(
                    'Aktifkan mode maintenance? Pengunjung melihat halaman pemeliharaan sampai dimatikan. Callback pembayaran/webhook tetap diteruskan ke aplikasi.',
                    () => setMaintenance(selectedProject.id, true),
                  )}>{controlBusy === 'maintenance' ? 'Memproses…' : 'Maintenance'}</button>
                )}
                {isNative && selectedProject.status !== 'paused' && (
                  <>
                    <button className="nav-btn bordered" disabled={!!controlBusy} onClick={() => confirm(
                      'Restart aplikasi? Aplikasi berhenti beberapa detik, lalu jalan lagi dengan Environment terbaru.',
                      () => control(selectedProject.id, 'restart'),
                    )}>{controlBusy === 'restart' ? 'Restart…' : 'Restart'}</button>
                    <button className="nav-btn bordered" disabled={!!controlBusy} onClick={() => confirm(
                      'Hentikan aplikasi? Situs tidak bisa diakses sampai dijalankan lagi.',
                      () => control(selectedProject.id, 'stop'),
                    )}>{controlBusy === 'stop' ? 'Menghentikan…' : 'Stop'}</button>
                  </>
                )}
                {isNative && selectedProject.status === 'paused' && (
                  <button className="nav-btn bordered" disabled={!!controlBusy} onClick={() => void control(selectedProject.id, 'start')}>
                    {controlBusy === 'start' ? 'Menjalankan…' : 'Jalankan'}
                  </button>
                )}
                {selectedProject.repo_full_name && (selectedProject.build_mode === 'github' ? (
                  <a className="nav-btn bordered" href={githubRunURL(selectedProject)} target="_blank" rel="noreferrer" title="Klik Run workflow di GitHub untuk build dan deploy commit terbaru">Build di GitHub</a>
                ) : (
                  <button className="primary" onClick={() => void redeploy(selectedProject.id)}>Deploy ulang</button>
                ))}
              </div>
            </div>
            <div className="project-meta">
              <span>{presetLabel(selectedProject.preset)}</span>
              {selectedProject.repo_full_name && (
                <a href={`https://github.com/${selectedProject.repo_full_name}/tree/${selectedProject.branch}`} target="_blank" rel="noreferrer">
                  {selectedProject.repo_full_name} <code>{selectedProject.branch}</code>
                </a>
              )}
              {selectedURL && <a href={selectedURL} target="_blank" rel="noreferrer">{selectedURL.replace(/^https?:\/\//, '')}</a>}
              {selectedProject.repo_full_name && (
                <label className="auto-deploy">
                  <input type="checkbox" checked={selectedProject.auto_deploy !== false} disabled={!!controlBusy}
                    onChange={(e) => void setAutoDeploy(selectedProject.id, e.target.checked)} />
                  Deploy otomatis
                </label>
              )}
            </div>
            {selectedLatest && (isRunning(selectedLatest) || (isRecentlyFinished(selectedLatest) && !dismissedDeploys.includes(selectedLatest.id))) && (
              <DeployProgress
                deployment={selectedLatest}
                repo={selectedProject.repo_full_name}
                onLogs={() => { setLogDeploymentId(selectedLatest.id); setTab('logs'); }}
                onStop={() => stopDeployment(selectedLatest)}
                onDismiss={() => setDismissedDeploys((ids) => [...ids, selectedLatest.id])}
              />
            )}
            <div className="tabs" role="tablist">
              {TABS.filter((t) => (!t.native || isNative) && (!t.owner || isServerOwner)).map((t) => (
                <button key={t.id} role="tab" aria-selected={tab === t.id} className={`tab ${tab === t.id ? 'active' : ''}`} onClick={() => setTab(t.id)}>
                  {t.label}
                  {t.id === 'domains' && Object.values(tlsJobs).some((j) => j.projectId === selectedProjectId) && <span className="spinner" aria-label="Membuat HTTPS" />}
                </button>
              ))}
            </div>

            {tab === 'overview' && (
              <div className="overview">
                <div className="card">
                  <h3>Riwayat rilis</h3>
                  {deployments.length === 0 ? (
                    <p className="muted">Belum ada deployment. {selectedProject.build_mode === 'github' ? 'Klik Build di GitHub, lalu Run workflow.' : selectedProject.auto_deploy === false ? 'Klik Deploy ulang.' : <>Push ke <code>{selectedProject.branch}</code> atau klik Deploy ulang.</>}</p>
                  ) : (
                    <div className="rail" ref={railRef}>
                      {deployments.slice(0, 8).reverse().map((d) => {
                        const live = d.release_id && d.release_id === liveRelease;
                        return (
                          <button
                            key={d.id}
                            className={`rail-step ${statusBadge(d.status)} ${live ? 'live' : ''}`}
                            title={`${statusText(d.status)}${d.error_message ? `: ${d.error_message}` : ''}`}
                            onClick={() => { setLogDeploymentId(d.id); setTab('logs'); }}
                          >
                            <span className="rail-node" />
                            <span className="rail-sha">{/^[0-9a-f]{7,}$/i.test(d.commit_sha) ? d.commit_sha.slice(0, 7) : 'manual'}</span>
                            <span className="rail-when">{live ? 'aktif' : timeAgo(d.started_at)}</span>
                          </button>
                        );
                      })}
                    </div>
                  )}
                  {deployments[0]?.status === 'FAILED' && deployments[0].error_message && (
                    <p className="small" style={{ color: 'var(--danger)', marginBottom: 0 }}>Deploy terakhir gagal: {deployments[0].error_message}</p>
                  )}
                </div>
                {selectedProject.repo_full_name && (
                  <BuildPlace key={`build-${selectedProject.id}`} project={selectedProject} onSaved={() => loadDashboardData(selectedProject.id)} />
                )}
                <BuildSettings key={`pengaturan-${selectedProject.id}`} project={selectedProject} onSaved={() => loadDashboardData(selectedProject.id)} />
                {isServerOwner && (
                  <DeleteProject
                    key={selectedProject.id}
                    project={selectedProject}
                    onDeleted={async (warnings) => {
                      const name = selectedProject.name;
                      selectedRef.current = '';
                      setSelectedProjectId('');
                      setTab('overview');
                      setPage('projects');
                      setNotice(`Proyek ${name} dihapus.${warnings.length ? ` Catatan: ${warnings.join('; ')}.` : ''}`);
                      await loadDashboardData();
                    }}
                  />
                )}
              </div>
            )}

            {tab === 'deployments' && (
              <div className="card flush">
                <table className="stack">
                  <thead><tr><th>Commit</th><th>Pemicu</th><th>Status</th><th className="hide-sm">Mulai</th><th /></tr></thead>
                  <tbody>
                    {deployments.map((d) => (
                      <tr key={d.id}>
                        <td className="cell-main">
                          {selectedProject.repo_full_name && /^[0-9a-f]{40}$/i.test(d.commit_sha) ? (
                            <a className="link" href={`https://github.com/${selectedProject.repo_full_name}/commit/${d.commit_sha}`} target="_blank" rel="noreferrer"><code>{d.commit_sha.slice(0, 7)}</code></a>
                          ) : <code>{d.commit_sha.slice(0, 8)}</code>}
                          {d.release_id && d.release_id === liveRelease && <span className="badge ok" style={{ marginLeft: 8 }}>aktif</span>}
                          {d.commit_message && <div className="muted small">{d.commit_message}</div>}
                        </td>
                        <td data-label="Pemicu">{triggerLabel(d.trigger_type)}</td>
                        <td data-label="Status">
                          <span className={`badge ${statusBadge(d.status)}`}>{isWaitingForGitHub(d) ? 'Build di GitHub' : isRunning(d) && d.status !== 'QUEUED' ? stepLabel(d) : statusText(d.status)}</span>
                          {d.error_message && <div className="muted small" style={{ marginTop: 4 }}>{d.error_message}</div>}
                        </td>
                        <td className="muted small hide-sm">{timeAgo(d.started_at)}</td>
                        <td className="actions">
                          <button className="nav-btn small" onClick={() => { setLogDeploymentId(d.id); setTab('logs'); }}>Log</button>
                          {!TERMINAL_STATUSES.includes(d.status) && (
                            <button className="danger small" onClick={() => stopDeployment(d)}>Stop</button>
                          )}
                          {d.release_id && d.status === 'SUCCESS' && d.release_id !== liveRelease && (
                            <button className="nav-btn bordered small" onClick={() => confirm(`Kembalikan situs ke commit ${d.commit_sha.slice(0, 7)}?`, async () => {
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

            {tab === 'logs' && (
              <div className="card">
                <div className="row spread" style={{ marginBottom: 12 }}>
                  <h3 style={{ margin: 0 }}>Log build &amp; deploy</h3>
                  <div className="row">
                    <select value={streamId} onChange={(e) => setLogDeploymentId(e.target.value)} aria-label="Deployment">
                      {deployments.map((d) => <option key={d.id} value={d.id}>{d.commit_sha.slice(0, 7)} · {statusText(d.status)}</option>)}
                    </select>
                    <select value={logFilter} onChange={(e) => setLogFilter(e.target.value as typeof logFilter)} aria-label="Level">
                      <option value="all">Semua level</option>
                      <option value="info">info</option>
                      <option value="warn">warn</option>
                      <option value="error">error</option>
                    </select>
                  </div>
                </div>
                <div className="log-box">
                  {logs.filter((l) => logFilter === 'all' || l.level === logFilter).map((l) => (
                    <div key={l.seq} className={`log-${l.level}`}>{l.message}</div>
                  ))}
                  {logs.length === 0 && <div style={{ color: '#8a9aa8' }}>{deployments.length ? 'Menunggu log…' : 'Belum ada deployment.'}</div>}
                </div>
              </div>
            )}

            {tab === 'domains' && (
              <div className="card">
                <h3>Domain &amp; HTTPS</h3>
                <div className="row" style={{ marginBottom: 8 }}>
                  <input className="grow" placeholder="app.example.com" value={newDomain} onChange={(e) => setNewDomain(e.target.value)} aria-label="Domain baru" />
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
                <p className="muted small">Arahkan A record domain ke IP server ini. HTTPS dibuat otomatis setelah deploy bila SSL mode = auto dan email Let&apos;s Encrypt sudah diisi.</p>
                {httpsSettings && !httpsSettings.email_set && httpsSettings.ssl_mode !== 'off' && (
                  <div className="row" style={{ marginBottom: 8 }}>
                    <span className="badge warn">HTTPS belum aktif</span>
                    <span className="muted small">Email Let&apos;s Encrypt belum diisi, jadi sertifikat belum bisa dibuat.</span>
                    <button className="nav-btn bordered small" onClick={() => go('settings')}>Isi di Pengaturan</button>
                  </div>
                )}
                {Object.entries(tlsJobs).filter(([, job]) => job.projectId === selectedProjectId).map(([id, job]) => (
                  <div key={id} className="tls-progress" role="status" aria-live="polite">
                    <span className="spinner" aria-hidden="true" />
                    <div>
                      <strong>Membuat HTTPS untuk {job.hostname}…</strong>
                      <div className="muted small">
                        Meminta sertifikat ke Let&apos;s Encrypt, lalu memuat ulang nginx. Biasanya 10 sampai 60 detik
                        ({Math.max(0, Math.round((clock - job.startedAt) / 1000))} detik berjalan). Kamu boleh pindah halaman, prosesnya tetap jalan di server.
                      </div>
                    </div>
                  </div>
                ))}
                <table className="stack">
                  <thead><tr><th>Domain</th><th>HTTPS</th><th /></tr></thead>
                  <tbody>
                    {domains.map((dom) => {
                      const job = tlsJobs[dom.id];
                      const emailMissing = !!httpsSettings && !httpsSettings.email_set;
                      const sslOff = httpsSettings?.ssl_mode === 'off';
                      return (
                        <tr key={dom.id}>
                          <td className="cell-main"><a className="link" href={`${dom.tls_status === 'active' ? 'https' : 'http'}://${dom.hostname}`} target="_blank" rel="noreferrer">{dom.hostname}</a></td>
                          <td data-label="HTTPS">
                            {job
                              ? <span className="badge warn pulse">memproses</span>
                              : <span className={`badge ${dom.tls_status === 'active' ? 'ok' : dom.tls_status === 'failed' ? 'err' : 'warn'}`}>{dom.tls_status === 'active' ? 'aktif' : dom.tls_status === 'failed' ? 'gagal' : 'menunggu'}</span>}
                          </td>
                          <td className="actions">
                            {(dom.tls_status !== 'active' || job) && (
                              <button
                                className={`nav-btn bordered small ${job ? 'is-loading' : ''}`}
                                disabled={!!job || issuingCount > 0 || emailMissing || sslOff}
                                aria-busy={!!job}
                                title={job ? undefined : emailMissing ? "Isi email Let's Encrypt di Pengaturan > HTTPS dulu" : issuingCount > 0 ? 'Tunggu sertifikat yang sedang dibuat selesai dulu' : undefined}
                                onClick={() => void issueTLS(selectedProjectId, dom)}
                              >
                                {job ? <><span className="spinner" aria-hidden="true" />Membuat HTTPS…</> : 'Buat HTTPS'}
                              </button>
                            )}
                            <button className="danger small" disabled={!!job} onClick={() => confirm(`Hapus domain ${dom.hostname}?`, async () => {
                              await apiFetch(`/api/v1/projects/${selectedProjectId}/domains/${dom.id}`, { method: 'DELETE' });
                              await loadDashboardData(selectedProjectId);
                            })}>Hapus</button>
                          </td>
                        </tr>
                      );
                    })}
                    {domains.length === 0 && <tr><td colSpan={3} className="muted">Belum ada domain.</td></tr>}
                  </tbody>
                </table>
              </div>
            )}

            {tab === 'environment' && isNative && (
              <ProjectDatabase key={`buat-db-${selectedProjectId}`} projectId={selectedProjectId} preset={selectedProject.preset}
                onCreated={() => loadDashboardData(selectedProjectId)} />
            )}

            {tab === 'environment' && isNative && isServerOwner && (
              <DatabaseManage key={`kelola-db-${selectedProjectId}`} projectId={selectedProjectId} confirm={confirm} onChanged={reloadProject} />
            )}

            {tab === 'environment' && envVars && (
              <EnvImport key={`impor-env-${selectedProject.id}`} projectId={selectedProject.id} existing={envVars} onSaved={() => loadDashboardData(selectedProject.id)} />
            )}

            {tab === 'environment' && (
              <div className="card">
                <h3>Environment variables</h3>
                <p className="muted small">Disimpan terenkripsi dan selalu disamarkan. Berlaku setelah deploy berikutnya{isNative ? ' atau Restart' : ''}.</p>
                {envEditing && (
                  <p className="small" style={{ marginBottom: 8 }}>
                    Mengubah <code>{envEditing}</code>. Ketik nilai baru, lalu Simpan. Nilai lama akan diganti.
                  </p>
                )}
                <div className="row" style={{ marginBottom: 12 }}>
                  <input className="grow" placeholder="KEY_NAME" value={envKey} onChange={(e) => setEnvKey(e.target.value)} aria-label="Key" readOnly={!!envEditing} />
                  <input ref={envValRef} className="grow" type="password" placeholder={envEditing ? 'Nilai baru' : 'Nilai'} value={envVal} onChange={(e) => setEnvVal(e.target.value)} aria-label="Nilai" />
                  <select value={envScope} onChange={(e) => setEnvScope(e.target.value as 'runtime' | 'build')} aria-label="Scope" disabled={!!envEditing}>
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
                      setEnvKey(''); setEnvVal(''); setEnvEditing(null);
                      await loadDashboardData(selectedProjectId);
                    } catch (e) {
                      setError((e as Error).message);
                    }
                  }}>Simpan</button>
                  {envEditing && (
                    <button onClick={() => { setEnvEditing(null); setEnvKey(''); setEnvVal(''); }}>Batal</button>
                  )}
                </div>
                <table className="stack">
                  <thead><tr><th>Key</th><th>Scope</th><th>Nilai</th><th /></tr></thead>
                  <tbody>
                    {envVars?.map((ev) => (
                      <tr key={ev.id}>
                        <td className="cell-main"><code>{ev.key}</code></td><td className="muted" data-label="Scope">{ev.scope}</td><td data-label="Nilai"><code className="faint">{ev.masked_value}</code></td>
                        <td className="actions">
                          <button className="small" onClick={() => {
                            setEnvEditing(ev.key);
                            setEnvKey(ev.key);
                            setEnvScope(ev.scope);
                            setEnvVal('');
                            envValRef.current?.scrollIntoView({ block: 'center', behavior: 'smooth' });
                            envValRef.current?.focus();
                          }}>Ubah</button>
                          <button className="danger small" onClick={() => confirm(`Hapus ${ev.key} (${ev.scope})?`, async () => {
                            await apiFetch(`/api/v1/projects/${selectedProjectId}/env/${encodeURIComponent(ev.key)}?scope=${ev.scope}`, { method: 'DELETE' });
                            await loadDashboardData(selectedProjectId);
                          })}>Hapus</button>
                        </td>
                      </tr>
                    ))}
                    {!envVars?.length && <tr><td colSpan={4} className="muted">{envVars ? 'Belum ada variabel.' : 'Memuat variabel…'}</td></tr>}
                  </tbody>
                </table>
              </div>
            )}

            {tab === 'applogs' && isNative && <AppLogs key={selectedProjectId} projectId={selectedProjectId} />}
            {tab === 'files' && isNative && <FileManager key={`file-${selectedProjectId}`} projectId={selectedProjectId} confirm={confirm} />}
            {tab === 'terminal' && isNative && isServerOwner && (
              <Suspense fallback={<div className="card muted">Memuat terminal…</div>}>
                <ProjectTerminal key={selectedProjectId} projectId={selectedProjectId} />
              </Suspense>
            )}
          </>
        )}

        {page === 'monitoring' && (
          <>
            <div className="page-head"><div><h1>Monitoring</h1><p>Sumber daya server saat ini, diperbarui tiap 5 detik.</p></div></div>
            {serverStats ? (
              <div className="grid">
                <div className="card stat">
                  <div className="label">RAM terpakai</div>
                  <div className="metric">{fmtGiB(serverStats.total_mem_bytes - serverStats.free_mem_bytes)}</div>
                  <div className="muted small">dari {fmtGiB(serverStats.total_mem_bytes)}</div>
                  {(() => {
                    const pct = serverStats.total_mem_bytes ? Math.round(100 * (1 - serverStats.free_mem_bytes / serverStats.total_mem_bytes)) : 0;
                    return <div className={`meter ${pct > 85 ? 'hot' : ''}`}><span style={{ width: `${pct}%` }} /></div>;
                  })()}
                </div>
                <div className="card stat">
                  <div className="label">Disk bebas</div>
                  <div className="metric">{fmtGiB(serverStats.free_disk_bytes)}</div>
                </div>
                <div className="card stat">
                  <div className="label">CPU</div>
                  <div className="metric">{Math.round(serverStats.cpu_percent || 0)}%</div>
                  <div className={`meter ${(serverStats.cpu_percent || 0) > 85 ? 'hot' : ''}`}><span style={{ width: `${Math.min(100, serverStats.cpu_percent || 0)}%` }} /></div>
                </div>
                <div className="card stat">
                  <div className="label">Project</div>
                  <div className="metric">{projects.length}</div>
                  <div className="muted small">{projects.filter((p) => p.status === 'paused').length} dihentikan</div>
                </div>
              </div>
            ) : <div className="card"><p className="muted" style={{ margin: 0 }}>Metrik tidak tersedia untuk akun ini.</p></div>}
          </>
        )}

        {page === 'databases' && isServerOwner && <Databases onOpenProject={(id) => openProject(id, 'environment')} />}

        {page === 'toolchains' && (
          <>
            <div className="page-head"><div><h1>Toolchain</h1><p>Go, Node.js, PHP, dan MariaDB untuk build dan menjalankan project.</p></div></div>
            <Toolchains confirm={confirm} />
          </>
        )}

        {page === 'settings' && (
          <>
            <div className="page-head"><div><h1>Pengaturan</h1><p>GitHub, HTTPS, login, dan server.</p></div></div>
            <GitHubSettings
              app={ghApp}
              legacy={ghLegacy}
              onChanged={async () => { await loadGitHub(); }}
              confirm={confirm}
            />
            <HttpsSettingsCard settings={httpsSettings} onSaved={setHttpsSettings} />
            <TwoStepLogin user={user} onChanged={(on) => setUser({ ...user, totp_enabled: on })} />
            <div className="card">
              <h3>Server</h3>
              <dl className="facts">
                <dt>Akses panel</dt><dd>{serverStats?.access_mode ?? '—'}</dd>
                <dt>SSL</dt><dd>{serverStats?.ssl_mode ?? '—'}</dd>
              </dl>
            </div>
          </>
        )}

        {confirmAction && (
          <div className="modal-backdrop" onClick={() => setConfirmAction(null)}>
            <div className="modal" role="dialog" aria-modal="true" onClick={(e) => e.stopPropagation()}>
              <h3>Konfirmasi</h3>
              <p className="muted">{confirmAction.title}</p>
              <div className="row" style={{ justifyContent: 'flex-end', marginTop: 18 }}>
                <button className="nav-btn bordered" onClick={() => setConfirmAction(null)}>Batal</button>
                <button className="primary" onClick={async () => {
                  const action = confirmAction;
                  setConfirmAction(null);
                  try {
                    await action.onConfirm();
                  } catch (e) {
                    setError((e as Error).message);
                  }
                }}>Lanjutkan</button>
              </div>
            </div>
          </div>
        )}
      </main>
    </div>
  );
}
