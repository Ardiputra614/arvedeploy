import React, { useState } from 'react';
import { apiFetch, SessionUser, totpErrorMessage } from './api';

interface Props {
  user: SessionUser;
  onChanged: (enabled: boolean) => void;
}

/** Turns the authenticator code for password logins on or off. */
export default function TwoStepLogin({ user, onChanged }: Props) {
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  async function send(e: React.FormEvent, path: string, body: Record<string, string>, done: (res: any) => void) {
    e.preventDefault();
    setError('');
    setBusy(true);
    try {
      done(await apiFetch(`/api/v1/auth/totp/${path}`, { method: 'POST', body: JSON.stringify(body) }));
    } catch (err) {
      setError(totpErrorMessage((err as Error).message));
    } finally {
      setPassword('');
      setCode('');
      setBusy(false);
    }
  }

  const passwordInput = (
    <input type="password" autoComplete="current-password" placeholder="Password akun" aria-label="Password akun"
      value={password} onChange={(e) => setPassword(e.target.value)} required />
  );
  const codeInput = (
    <input inputMode="numeric" autoComplete="one-time-code" maxLength={7} placeholder="Kode 6 angka" aria-label="Kode 6 angka"
      value={code} onChange={(e) => setCode(e.target.value)} required />
  );

  return (
    <div className="card">
      <h3>Login dua langkah</h3>
      {error && <p style={{ color: 'var(--danger)' }}>{error}</p>}
      {user.github_login ? (
        <p className="muted">Akun ini masuk lewat GitHub. Aktifkan two-factor authentication di pengaturan GitHub kamu.</p>
      ) : user.totp_enabled ? (
        <>
          <p className="muted"><span className="badge ok">Aktif</span> Login dengan password juga meminta kode dari aplikasi autentikator.</p>
          <form className="row" onSubmit={(e) => void send(e, 'disable', { password, code }, () => onChanged(false))}>
            {passwordInput}
            {codeInput}
            <button className="nav-btn bordered" type="submit" disabled={busy}>Matikan</button>
          </form>
        </>
      ) : setup ? (
        <>
          <p className="muted">
            Di aplikasi autentikator (Google Authenticator, Aegis, 1Password, dan lainnya), tambahkan akun dengan kunci di bawah,
            lalu masukkan kode yang muncul. Bila kamu membuka halaman ini di HP, <a href={setup.uri} style={{ color: 'var(--primary)' }}>buka langsung di aplikasinya</a>.
          </p>
          <div className="device-code" style={{ fontSize: 18, overflowWrap: 'anywhere' }}>{setup.secret.replace(/(.{4})(?=.)/g, '$1 ')}</div>
          <form className="row" style={{ marginTop: 12 }} onSubmit={(e) => void send(e, 'enable', { code }, () => { setSetup(null); onChanged(true); })}>
            {codeInput}
            <button className="primary" type="submit" disabled={busy}>Aktifkan</button>
            <button className="nav-btn" type="button" onClick={() => { setSetup(null); setError(''); }}>Batal</button>
          </form>
          <p className="muted small">Kehilangan aplikasinya? Jalankan <code>arvedeploy 2fa-off</code> di server.</p>
        </>
      ) : (
        <>
          <p className="muted">
            <span className="badge warn">Belum aktif</span> Setelah aktif, password saja tidak cukup untuk masuk: panel juga meminta kode 6 angka dari HP kamu.
          </p>
          <form className="row" onSubmit={(e) => void send(e, 'setup', { password }, setSetup)}>
            {passwordInput}
            <button className="primary" type="submit" disabled={busy}>Mulai</button>
          </form>
        </>
      )}
    </div>
  );
}
