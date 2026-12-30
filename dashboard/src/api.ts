// Session uses HttpOnly cookie; CSRF token is kept in memory only (never localStorage).
let csrfToken = '';

export function setCsrfToken(token: string) {
  csrfToken = token;
}

export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
    ...(init.headers as Record<string, string> | undefined),
  };
  if (init.method && init.method !== 'GET' && csrfToken) {
    headers['X-CSRF-Token'] = csrfToken;
  }
  const res = await fetch(path, {
    ...init,
    credentials: 'same-origin',
    headers,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error((data as { error?: string }).error || `Request failed (${res.status})`);
  }
  return data as T;
}

/** apiRaw is for non-JSON bodies (file manager). Errors still come back as JSON. */
export async function apiRaw(path: string, init: RequestInit = {}): Promise<Response> {
  const headers: Record<string, string> = { ...(init.headers as Record<string, string> | undefined) };
  if (init.method && init.method !== 'GET' && csrfToken) {
    headers['X-CSRF-Token'] = csrfToken;
  }
  const res = await fetch(path, { ...init, credentials: 'same-origin', headers });
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw new Error((data as { error?: string }).error || `Request failed (${res.status})`);
  }
  return res;
}

export interface FileEntry {
  name: string;
  type: 'file' | 'dir' | 'symlink' | 'other';
  size: number;
  mode: string;
  mod_time: string;
}

export const NATIVE_PRESETS = ['go-binary', 'nextjs-node', 'laravel', 'wordpress'];

export function presetLabel(p: string): string {
  return ({ 'react-static': 'Static', 'nextjs-node': 'Next.js', 'go-binary': 'Go', laravel: 'Laravel', wordpress: 'WordPress' } as Record<string, string>)[p] || p;
}

export interface Detection {
  preset: 'react-static' | 'go-binary' | 'nextjs-node' | 'laravel' | 'wordpress';
  framework: string;
  output_dir?: string;
  build_target?: string;
  health_check_path?: string;
  notes?: string[];
}

export interface Project {
  id: string;
  name: string;
  slug: string;
  repo_full_name?: string;
  branch: string;
  preset: 'react-static' | 'go-binary' | 'nextjs-node' | 'laravel' | 'wordpress';
  status: string;
  health_check_path: string;
  output_dir?: string;
  build_target?: string;
  github_installation_id?: number;
  /** Runtime versions chosen for this project; empty means automatic. */
  go_version?: string;
  node_version?: string;
  php_version?: string;
  /** Visitors get a 503 maintenance page; callbacks still reach the app. */
  maintenance?: boolean;
  /** Push to the branch deploys; off means only a manual deploy does. */
  auto_deploy?: boolean;
  /** Where pushes are built: on this server or by GitHub Actions. */
  build_mode?: 'server' | 'github';
  created_at?: string;
}

/** The workflow page on GitHub, where a build can be started by hand. */
export function githubRunURL(p: Project): string {
  return `https://github.com/${p.repo_full_name}/actions/workflows/arvedeploy-${p.slug}.yml`;
}

export interface GitHubConnection {
  connected: boolean;
  account?: string;
  created_at?: string;
  updated_at?: string;
}

export interface GitHubRepo {
  full_name: string;
  private: boolean;
  archived: boolean;
  default_branch: string;
  installation_id?: number;
  account?: string;
}

export interface GitHubInstallation {
  id: number;
  account_login: string;
  account_type: string;
  created_at: string;
}

export interface GitHubAppStatus {
  configured: boolean;
  slug?: string;
  installations: GitHubInstallation[];
}

export interface HTTPSSettings {
  ssl_mode: string;
  email_set: boolean;
  /** "env" when ARVEDEPLOY_ACME_EMAIL is set, "dashboard" when saved here. */
  source: '' | 'env' | 'dashboard';
  can_edit: boolean;
  can_manage: boolean;
  /** Only returned to server managers. */
  acme_email?: string;
}

/** httpsErrorMessage turns the API's missing-email error into a dashboard hint. */
export function httpsErrorMessage(message: string): string {
  if (message.includes('email is not set')) {
    return "Email Let's Encrypt belum diisi. Isi dulu di Pengaturan > HTTPS, lalu klik Buat HTTPS lagi.";
  }
  if (message.includes('certificate request is already running')) {
    return 'Sertifikat lain sedang dibuat. Tunggu sampai selesai, lalu coba lagi.';
  }
  if (message === 'certificate issuance failed') {
    return "Let's Encrypt belum bisa membuat sertifikat. Pastikan A record domain sudah mengarah ke IP server ini dan port 80 terbuka, lalu coba lagi.";
  }
  return message;
}

/**
 * lostWhileWaiting is true when the browser stopped waiting for a long
 * request (proxy timeout or dropped connection) without an answer from the
 * API itself. The server may still be working on it.
 */
export function lostWhileWaiting(e: unknown): boolean {
  if (e instanceof TypeError) return true;
  return /^Request failed \((502|503|504)\)$/.test((e as Error)?.message || '');
}

export interface AuthProviders {
  password: boolean;
  github: { web: boolean; device: boolean };
}

export interface DeviceLoginStart {
  login_id: string;
  user_code: string;
  verification_uri: string;
  expires_in: number;
  interval: number;
}

export interface SessionUser {
  id?: string;
  email: string;
  github_login?: string;
  /** Password logins of this account also ask for an authenticator code. */
  totp_enabled?: boolean;
}

/** totpErrorMessage translates the API's two-step login errors. */
export function totpErrorMessage(message: string): string {
  return ({
    'invalid credentials': 'Email atau password salah.',
    'wrong password': 'Password salah.',
    'wrong or expired code': 'Kode salah atau sudah dipakai. Tunggu kode berikutnya, lalu coba lagi.',
    'too many wrong codes; try again in 15 minutes': 'Terlalu banyak kode salah. Coba lagi 15 menit lagi.',
    'too many wrong passwords; try again in 15 minutes': 'Terlalu banyak password salah. Coba lagi 15 menit lagi.',
    'too many failed logins for this account; try again in 15 minutes': 'Terlalu banyak percobaan untuk akun ini. Coba lagi 15 menit lagi.',
  } as Record<string, string>)[message] || message;
}

/** Deployment statuses that will not change any more. */
export const TERMINAL_STATUSES = ['SUCCESS', 'FAILED', 'CANCELLED', 'SUPERSEDED', 'ROLLED_BACK'];

export function statusBadge(status: string): string {
  if (status === 'SUCCESS' || status === 'active') return 'ok';
  if (status === 'FAILED' || status === 'degraded') return 'err';
  return 'warn';
}

/** Turns a repository name into a valid project slug. */
export function slugify(v: string): string {
  return v
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/-+/g, '-')
    .replace(/^-|-$/g, '')
    .slice(0, 63);
}

export interface GitHubBranch {
  name: string;
  protected: boolean;
}

export interface Deployment {
  id: string;
  project_id: string;
  commit_sha: string;
  status: string;
  trigger_type: string;
  release_id?: string;
  error_message?: string;
  /** Step a running deployment is on; stays on the step where it failed. */
  phase?: string;
  /** First line of the pushed commit's message, when GitHub sent one. */
  commit_message?: string;
  started_at: string;
  finished_at?: string;
}

export interface Domain {
  id: string;
  project_id: string;
  hostname: string;
  tls_status: string;
  verification_status: string;
  /** Set by the server each time it finishes a certificate attempt. */
  last_checked_at?: string;
  expires_at?: string;
  /** A "Buat HTTPS" request for this domain is running on the server. */
  issuing?: boolean;
  issuing_for_seconds?: number;
  /** Browser time the running request started (set when loaded, not sent by the API). */
  issuing_started_at?: number;
}

export interface EnvVar {
  id: string;
  project_id: string;
  key: string;
  scope: 'build' | 'runtime';
  masked_value: string;
  updated_at: string;
}

export interface ServerMonitoring {
  free_disk_bytes: number;
  free_mem_bytes: number;
  total_mem_bytes: number;
  cpu_percent: number;
  access_mode: string;
  ssl_mode: string;
  build_concurrency: number;
  apply_concurrency: number;
}

export interface NotificationItem {
  id: string;
  project_id?: string;
  severity: 'info' | 'warning' | 'critical';
  title: string;
  message: string;
  created_at: string;
}
