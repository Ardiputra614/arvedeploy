import { useEffect, useState } from 'react';
import { Deployment, TERMINAL_STATUSES } from './api';

/** Steps a deployment goes through, in order. */
export const DEPLOY_STEPS: { id: string; label: string }[] = [
  { id: 'queued', label: 'Antre' },
  { id: 'prepare', label: 'Persiapan' },
  { id: 'checkout', label: 'Clone' },
  { id: 'build', label: 'Build' },
  { id: 'start', label: 'Siapkan rilis' },
  { id: 'health_check', label: 'Health check' },
  { id: 'switch', label: 'Pindah traffic' },
  { id: 'verify', label: 'Verifikasi' },
];

// Older deployments (and the moment before the worker records a phase) only
// have a status; map it to the closest step.
const STATUS_STEP: Record<string, string> = {
  QUEUED: 'queued', VALIDATING: 'prepare', STARTING: 'start',
  HEALTH_CHECK: 'health_check', SWITCHING: 'switch', VERIFYING: 'verify',
};

export function isRunning(d?: Deployment): boolean {
  return !!d && !TERMINAL_STATUSES.includes(d.status);
}

/** The step a deployment is on, or the step where it stopped. */
export function deployStep(d: Deployment): string {
  if (d.phase === 'github_build') return 'build';
  if (d.status === 'QUEUED' && d.phase !== 'prepare') return 'queued';
  if (d.phase && DEPLOY_STEPS.some((s) => s.id === d.phase)) return d.phase;
  return STATUS_STEP[d.status] || 'prepare';
}

export function stepIndex(d: Deployment): number {
  return Math.max(0, DEPLOY_STEPS.findIndex((s) => s.id === deployStep(d)));
}

export function stepLabel(d: Deployment): string {
  return DEPLOY_STEPS[stepIndex(d)].label;
}

/** Waiting for GitHub Actions to send the finished build. */
export function isWaitingForGitHub(d: Deployment): boolean {
  return d.status === 'QUEUED' && d.phase === 'github_build';
}

export function shortSHA(sha: string): string {
  return /^[0-9a-f]{7,}$/i.test(sha) ? sha.slice(0, 7) : 'manual';
}

export function triggerLabel(t: string): string {
  if (t === 'github_webhook') return 'git push';
  if (t === 'github_actions') return 'GitHub Actions';
  if (t === 'manual') return 'manual';
  if (t === 'rollback') return 'rollback';
  return t || 'manual';
}

export function duration(fromISO: string, toISO?: string, now = Date.now()): string {
  const end = toISO ? new Date(toISO).getTime() : now;
  const s = Math.max(0, Math.round((end - new Date(fromISO).getTime()) / 1000));
  if (s < 60) return `${s} dtk`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m} mnt ${s % 60} dtk`;
  return `${Math.floor(m / 60)} jam ${m % 60} mnt`;
}

const FINAL_TEXT: Record<string, string> = {
  SUCCESS: 'Deploy berhasil',
  FAILED: 'Deploy gagal',
  CANCELLED: 'Deploy dihentikan',
  SUPERSEDED: 'Deploy dilewati, ada push yang lebih baru',
  ROLLED_BACK: 'Deploy di-rollback',
};

// A finished deployment stays on the page this long so its result is seen.
export const RECENT_MS = 10 * 60 * 1000;

export function isRecentlyFinished(d?: Deployment, now = Date.now()): boolean {
  if (!d || isRunning(d) || !d.finished_at) return false;
  return now - new Date(d.finished_at).getTime() < RECENT_MS;
}

function useNow(active: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    setNow(Date.now());
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [active]);
  return now;
}

interface Props {
  deployment: Deployment;
  repo?: string;
  onLogs: () => void;
  onStop?: () => void;
  onDismiss?: () => void;
}

/** Live progress of a running deployment, or the result of one that just ended. */
export default function DeployProgress({ deployment: d, repo, onLogs, onStop, onDismiss }: Props) {
  const running = isRunning(d);
  const now = useNow(running);
  const current = stepIndex(d);
  const tone = running ? 'run' : d.status === 'SUCCESS' ? 'ok' : d.status === 'FAILED' || d.status === 'ROLLED_BACK' ? 'err' : 'idle';
  const sha = shortSHA(d.commit_sha);
  const commitLink = repo && /^[0-9a-f]{40}$/i.test(d.commit_sha) ? `https://github.com/${repo}/commit/${d.commit_sha}` : '';

  let title: string;
  if (running) {
    title = isWaitingForGitHub(d) ? 'Sedang di-build di GitHub'
      : d.status === 'QUEUED' ? 'Deploy menunggu giliran' : `Sedang deploy: ${DEPLOY_STEPS[current].label}`;
  } else {
    title = FINAL_TEXT[d.status] || d.status;
    if (d.status === 'FAILED') title += ` saat ${DEPLOY_STEPS[current].label}`;
  }

  return (
    <div className={`card deploy-progress ${tone}`} role="status" aria-live="polite">
      <div className="row spread">
        <div>
          <div className="deploy-title">{title}</div>
          <div className="muted small">
            {triggerLabel(d.trigger_type)} ·{' '}
            {commitLink ? <a className="link" href={commitLink} target="_blank" rel="noreferrer"><code>{sha}</code></a> : <code>{sha}</code>}
            {d.commit_message && <> · {d.commit_message}</>}
            {' · '}
            {running ? `berjalan ${duration(d.started_at, undefined, now)}` : d.finished_at ? `selesai dalam ${duration(d.started_at, d.finished_at)}` : ''}
          </div>
        </div>
        <div className="row">
          {repo && isWaitingForGitHub(d) && <a className="nav-btn bordered small" href={`https://github.com/${repo}/actions`} target="_blank" rel="noreferrer">Lihat di GitHub</a>}
          <button className="nav-btn bordered small" onClick={onLogs}>Lihat log</button>
          {running && onStop && <button className="danger small" onClick={onStop}>Stop</button>}
          {!running && onDismiss && <button className="nav-btn small" onClick={onDismiss} aria-label="Tutup">Tutup</button>}
        </div>
      </div>
      <ol className="deploy-steps" aria-label="Tahap deploy">
        {DEPLOY_STEPS.map((s, i) => {
          let state = 'todo';
          if (d.status === 'SUCCESS') state = 'done';
          else if (i < current) state = 'done';
          else if (i === current) state = running ? 'now' : d.status === 'FAILED' || d.status === 'ROLLED_BACK' ? 'fail' : 'stop';
          return (
            <li key={s.id} className={`deploy-step ${state}`} aria-current={state === 'now' ? 'step' : undefined}>
              <span className="deploy-dot" />
              <span className="deploy-label">{s.label}</span>
            </li>
          );
        })}
      </ol>
      {!running && d.error_message && d.status !== 'SUCCESS' && (
        <p className="small" style={{ color: d.status === 'FAILED' ? 'var(--danger)' : 'var(--muted)', margin: '10px 0 0' }}>{d.error_message}</p>
      )}
    </div>
  );
}

/** Compact progress for the project list. */
export function DeployPill({ deployment: d }: { deployment: Deployment }) {
  const i = stepIndex(d);
  const pct = Math.round((100 * (i + 0.5)) / DEPLOY_STEPS.length);
  return (
    <span className="deploy-pill" title={`${stepLabel(d)} (${i + 1} dari ${DEPLOY_STEPS.length})`}>
      <span className="badge warn pulse">{isWaitingForGitHub(d) ? 'Build di GitHub' : d.status === 'QUEUED' ? 'Antre' : stepLabel(d)}</span>
      <span className="deploy-mini" aria-hidden="true"><span style={{ width: `${pct}%` }} /></span>
    </span>
  );
}
