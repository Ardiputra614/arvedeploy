import React, { useEffect, useRef, useState } from 'react';
import { apiFetch, setCsrfToken, AuthProviders, DeviceLoginStart, SessionUser, totpErrorMessage } from './api';

const LOGIN_ERRORS: Record<string, string> = {
  denied: 'Login GitHub dibatalkan.',
  invalid_state: 'Sesi login kedaluwarsa atau tidak valid. Coba lagi.',
  not_allowed: 'Akun GitHub ini belum diizinkan masuk ke ARVEDEPLOY.',
  disabled: 'Akun ini dinonaktifkan.',
  not_configured: 'Login GitHub belum dikonfigurasi di server.',
  exchange_failed: 'GitHub menolak kode login. Coba lagi.',
  rate_limited: 'Terlalu banyak percobaan. Tunggu sebentar.',
};

interface Props {
  onLoggedIn: (user: SessionUser) => void | Promise<void>;
  initialError?: string;
}

export default function LoginPage({ onLoggedIn, initialError }: Props) {
  const [providers, setProviders] = useState<AuthProviders | null>(null);
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [needsCode, setNeedsCode] = useState(false);
  const [error, setError] = useState(initialError ? LOGIN_ERRORS[initialError] || 'Login gagal.' : '');
  const [device, setDevice] = useState<DeviceLoginStart | null>(null);
  const [showPassword, setShowPassword] = useState(false);
  const pollTimer = useRef<number | undefined>(undefined);

  useEffect(() => {
    apiFetch<AuthProviders>('/api/v1/auth/providers')
      .then(setProviders)
      .catch(() => setProviders({ password: true, github: { web: false, device: false } }));
    return () => window.clearTimeout(pollTimer.current);
  }, []);

  const githubEnabled = providers?.github.web || providers?.github.device;

  async function passwordLogin(e: React.FormEvent) {
    e.preventDefault();
    setError('');
    try {
      const res = await apiFetch<{ user: SessionUser; csrf_token: string }>('/api/v1/auth/login', {
        method: 'POST',
        body: JSON.stringify({ email, password, code: needsCode ? code : '' }),
      });
      setCsrfToken(res.csrf_token);
      await onLoggedIn(res.user);
    } catch (err) {
      const message = (err as Error).message;
      setCode('');
      if (message === 'totp_required') {
        setNeedsCode(true);
        return;
      }
      setError(totpErrorMessage(message));
    }
  }

  function poll(loginId: string, intervalSec: number) {
    pollTimer.current = window.setTimeout(async () => {
      try {
        const res = await fetch('/api/v1/auth/github/device/poll', {
          method: 'POST',
          credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ login_id: loginId }),
        });
        const data = await res.json().catch(() => ({}));
        if (res.status === 202) {
          poll(loginId, data.interval || intervalSec);
          return;
        }
        if (!res.ok) {
          setDevice(null);
          setError(data.error || 'Login GitHub gagal.');
          return;
        }
        setCsrfToken(data.csrf_token);
        setDevice(null);
        await onLoggedIn(data.user);
      } catch {
        poll(loginId, intervalSec);
      }
    }, intervalSec * 1000);
  }

  async function startDevice() {
    setError('');
    try {
      const res = await apiFetch<DeviceLoginStart>('/api/v1/auth/github/device', { method: 'POST' });
      setDevice(res);
      poll(res.login_id, res.interval);
    } catch (err) {
      setError((err as Error).message);
    }
  }

  function cancelDevice() {
    window.clearTimeout(pollTimer.current);
    setDevice(null);
  }

  return (
    <div className="login-wrap">
      <section className="login-side">
        <div className="brand" style={{ padding: 0 }}>
          <span className="brand-mark" aria-hidden="true">
            <svg viewBox="0 0 16 16" fill="none" stroke="#fff" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <path d="M2 12.5 8 3l6 9.5" /><path d="M5 12.5h6" />
            </svg>
          </span>
          ARVEDEPLOY
        </div>
        <div>
          <h2>Push ke GitHub, situs langsung terbarui.</h2>
          <p>Build, health check, dan pindah trafik tanpa downtime di server Anda sendiri. Versi lama tetap jalan sampai versi baru siap.</p>
        </div>
        <p className="small" style={{ color: '#7f909f' }}>Next.js · Laravel · WordPress · Go · Static</p>
      </section>
      <section className="login-form">
      <div style={{ maxWidth: 340, width: '100%', margin: '0 auto' }}>
      <h2>Masuk</h2>
      {error && <div className="card alert" role="alert">{error}</div>}

      {device ? (
        <div style={{ textAlign: 'center' }}>
          <p>Buka halaman ini dan masukkan kode:</p>
          <p>
            <a href={device.verification_uri} target="_blank" rel="noreferrer" style={{ color: 'var(--primary)' }}>
              {device.verification_uri}
            </a>
          </p>
          <div className="device-code">{device.user_code}</div>
          <div className="row" style={{ justifyContent: 'center', marginTop: 12 }}>
            <button className="nav-btn" onClick={() => void navigator.clipboard?.writeText(device.user_code)}>Salin kode</button>
            <button className="nav-btn" onClick={cancelDevice}>Batal</button>
          </div>
          <p style={{ color: 'var(--muted)', fontSize: '0.85rem' }}>Menunggu persetujuan di GitHub…</p>
        </div>
      ) : (
        <>
          {githubEnabled && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 10, marginBottom: 16 }}>
              {providers?.github.web && (
                <a className="button github" href="/api/v1/auth/github/login">Masuk dengan GitHub</a>
              )}
              {providers?.github.device && (
                <button className={providers.github.web ? 'nav-btn bordered' : 'button github'} style={{ width: '100%' }} onClick={() => void startDevice()}>
                  Masuk dengan kode perangkat GitHub
                </button>
              )}
            </div>
          )}
          {githubEnabled && !showPassword ? (
            <button className="nav-btn" style={{ width: '100%' }} onClick={() => setShowPassword(true)}>Masuk dengan email dan password</button>
          ) : (
            <form onSubmit={passwordLogin} style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {needsCode ? (
                <>
                  <label className="field">Kode dari aplikasi autentikator
                    <input inputMode="numeric" autoComplete="one-time-code" maxLength={7} autoFocus value={code} onChange={(e) => setCode(e.target.value)} required />
                  </label>
                  <button className="primary" type="submit">Masuk</button>
                  <button className="nav-btn" type="button" onClick={() => { setNeedsCode(false); setCode(''); setError(''); }}>Kembali</button>
                </>
              ) : (
                <>
                  <label className="field">Email<input type="email" autoComplete="username" value={email} onChange={(e) => setEmail(e.target.value)} required /></label>
                  <label className="field">Password<input type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} required /></label>
                  <button className="primary" type="submit">Masuk</button>
                </>
              )}
            </form>
          )}
        </>
      )}
      </div>
      </section>
    </div>
  );
}
