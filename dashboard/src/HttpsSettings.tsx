import { useEffect, useState } from 'react';
import { apiFetch, HTTPSSettings } from './api';

interface Props {
  settings: HTTPSSettings | null;
  onSaved: (s: HTTPSSettings) => void;
}

const EMAIL_PATTERN = /^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,63}$/;

export default function HttpsSettings({ settings, onSaved }: Props) {
  const [email, setEmail] = useState('');
  const [error, setError] = useState('');
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    setEmail(settings?.acme_email ?? '');
  }, [settings?.acme_email]);

  if (!settings) {
    return <div className="card"><h3>HTTPS (Let's Encrypt)</h3><p className="muted">Memuat…</p></div>;
  }

  const trimmed = email.trim();
  const valid = trimmed === '' || EMAIL_PATTERN.test(trimmed);
  const changed = trimmed !== (settings.acme_email ?? '');

  async function save() {
    setError('');
    setSaved(false);
    if (!valid) {
      setError('Format email tidak valid.');
      return;
    }
    setBusy(true);
    try {
      const res = await apiFetch<HTTPSSettings>('/api/v1/settings/https', {
        method: 'PUT',
        body: JSON.stringify({ acme_email: trimmed }),
      });
      onSaved(res);
      setSaved(true);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="card">
      <h3>HTTPS (Let&apos;s Encrypt)</h3>
      <p className="muted">
        Sertifikat HTTPS gratis dari Let&apos;s Encrypt. Email dipakai untuk mendaftarkan akun dan menerima peringatan
        bila sertifikat hampir habis. Setelah diisi, domain baru otomatis mendapat HTTPS setelah deploy, dan tombol
        <strong> Buat HTTPS</strong> di tab Domain bisa dipakai. Berlaku langsung, tanpa restart.
      </p>
      {settings.ssl_mode === 'off' && (
        <p style={{ color: 'var(--danger)' }}>HTTPS dimatikan di server ini (ARVEDEPLOY_SSL_MODE=off).</p>
      )}
      {error && <p style={{ color: 'var(--danger)' }}>{error}</p>}
      {settings.source === 'env' ? (
        <p className="muted">
          Email diatur di file server <code>/etc/arvedeploy/arvedeploy.env</code> (ARVEDEPLOY_ACME_EMAIL)
          {settings.acme_email ? <>: <strong>{settings.acme_email}</strong></> : null}. Ubah di file itu bila perlu.
        </p>
      ) : !settings.can_manage ? (
        <p className="muted">
          {settings.email_set ? 'Email Let’s Encrypt sudah diisi.' : 'Email Let’s Encrypt belum diisi.'} Hanya owner server yang bisa mengubahnya.
        </p>
      ) : (
        <div className="row">
          <input
            type="email"
            placeholder="email@domainkamu.com"
            value={email}
            onChange={(e) => { setEmail(e.target.value); setSaved(false); }}
            style={{ minWidth: 280 }}
            aria-label="Email Let's Encrypt"
          />
          <button className="primary" disabled={busy || !changed || !valid} onClick={() => void save()}>
            {busy ? 'Menyimpan…' : 'Simpan'}
          </button>
          {!valid && <span className="muted small">Format email tidak valid.</span>}
          {saved && <span className="badge ok">Tersimpan</span>}
          {!settings.email_set && !saved && <span className="badge warn">Belum diisi</span>}
        </div>
      )}
    </div>
  );
}
