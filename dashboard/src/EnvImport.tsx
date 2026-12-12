import { useState } from 'react';
import { apiFetch, EnvVar } from './api';

interface Row {
  key: string;
  value: string;
  comment?: string;
  selected: boolean;
  exists: boolean;
}

interface Props {
  projectId: string;
  existing: EnvVar[];
  onSaved: () => Promise<void> | void;
}

/** Parses .env text the same way the server parses .env.example. */
function parseEnv(text: string): { key: string; value: string; comment?: string }[] {
  const out: { key: string; value: string; comment?: string }[] = [];
  const seen = new Set<string>();
  let comment = '';
  for (const raw of text.split('\n')) {
    let line = raw.replace(/\r$/, '').trim();
    if (!line) { comment = ''; continue; }
    if (line.startsWith('#')) { comment = comment ? `${comment} ${line.replace(/^#+/, '').trim()}` : line.replace(/^#+/, '').trim(); continue; }
    line = line.replace(/^export\s+/, '');
    const i = line.indexOf('=');
    const key = i > 0 ? line.slice(0, i).trim() : '';
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key) || seen.has(key) || key.startsWith('ARVEDEPLOY_')) { comment = ''; continue; }
    let value = line.slice(i + 1).trim();
    if (value.length >= 2 && ((value[0] === '"' && value.endsWith('"')) || (value[0] === "'" && value.endsWith("'")))) {
      value = value.slice(1, -1);
    } else if (value.includes(' #')) {
      value = value.slice(0, value.indexOf(' #')).trim();
    }
    seen.add(key);
    out.push({ key, value, comment: comment || undefined });
    comment = '';
  }
  return out;
}

export default function EnvImport({ projectId, existing, onSaved }: Props) {
  const [rows, setRows] = useState<Row[] | null>(null);
  const [source, setSource] = useState('');
  const [paste, setPaste] = useState<string | null>(null);
  const [scope, setScope] = useState<'runtime' | 'build'>('runtime');
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);

  function load(vars: { key: string; value: string; comment?: string }[], from: string, fromExample: boolean) {
    const have = new Set(existing.map((e) => e.key));
    setRows(vars.map((v) => {
      // A listen address must use the port ARVEDEPLOY assigns to the release.
      const addr = /^(127\.0\.0\.1|localhost|0\.0\.0\.0)?:\d{2,5}$/.exec(v.value);
      if (addr) {
        return {
          ...v,
          value: `${addr[1] === '0.0.0.0' || !addr[1] ? '127.0.0.1' : addr[1]}:\${PORT}`,
          comment: [v.comment, 'Port diganti ${PORT} supaya memakai port dari ARVEDEPLOY.'].filter(Boolean).join(' · '),
          exists: have.has(v.key),
          selected: !have.has(v.key),
        };
      }
      return {
        ...v,
        exists: have.has(v.key),
        // Example values are placeholders: from .env.example nothing is ticked
        // until you edit it; pasted .env values are real and ticked.
        selected: !fromExample && !have.has(v.key),
      };
    }));
    setSource(from);
    setMsg(null);
  }

  async function fromRepo() {
    setBusy(true);
    setMsg(null);
    try {
      const res = await apiFetch<{ found: boolean; file?: string; vars?: { key: string; value: string; comment?: string }[] }>(
        `/api/v1/projects/${projectId}/env/template`,
      );
      if (!res.found || !res.vars?.length) {
        setMsg({ ok: false, text: 'Tidak ada .env.example di repository (root atau folder backend).' });
        return;
      }
      load(res.vars, res.file || '.env.example', true);
    } catch (e) {
      setMsg({ ok: false, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  }

  async function save() {
    if (!rows) return;
    const chosen = rows.filter((r) => r.selected);
    setBusy(true);
    const failed: string[] = [];
    for (const r of chosen) {
      try {
        await apiFetch(`/api/v1/projects/${projectId}/env/${encodeURIComponent(r.key)}`, {
          method: 'PUT',
          body: JSON.stringify({ value: r.value, scope }),
        });
      } catch (e) {
        failed.push(`${r.key}: ${(e as Error).message}`);
      }
    }
    setBusy(false);
    await onSaved();
    if (failed.length) {
      setMsg({ ok: false, text: `${chosen.length - failed.length} tersimpan, ${failed.length} gagal — ${failed.join('; ')}` });
      setRows(rows.filter((r) => !r.selected || failed.some((f) => f.startsWith(`${r.key}:`))));
    } else {
      setMsg({ ok: true, text: `${chosen.length} variabel tersimpan. Berlaku pada deploy berikutnya atau Restart.` });
      setRows(null);
    }
  }

  const update = (i: number, patch: Partial<Row>) => setRows((rs) => rs && rs.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  const count = rows?.filter((r) => r.selected).length || 0;

  return (
    <div className="card">
      <div className="row spread">
        <h3 style={{ margin: 0 }}>Isi cepat</h3>
        <div className="row">
          <button className="nav-btn bordered small" disabled={busy} onClick={() => void fromRepo()}>Ambil dari .env.example</button>
          <button className="nav-btn bordered small" disabled={busy} onClick={() => { setPaste(''); setRows(null); setMsg(null); }}>Tempel .env</button>
        </div>
      </div>
      {paste !== null && !rows && (
        <div style={{ marginTop: 12 }}>
          <textarea rows={8} placeholder={'APP_URL=https://contoh.com\nDATABASE_URL=postgres://...'} value={paste} onChange={(e) => setPaste(e.target.value)} />
          <div className="row" style={{ marginTop: 8 }}>
            <button className="primary small" disabled={!paste.trim()} onClick={() => { load(parseEnv(paste), 'teks yang ditempel', false); setPaste(null); }}>Lanjut</button>
            <button className="nav-btn small" onClick={() => setPaste(null)}>Batal</button>
          </div>
        </div>
      )}
      {msg && <p className="small" style={{ color: msg.ok ? 'var(--success)' : 'var(--danger)', marginBottom: 0 }}>{msg.text}</p>}
      {rows && (
        <>
          <p className="muted small">
            Dari <code>{source}</code>. Isi nilainya; baris yang kamu ubah otomatis dicentang. Nilai contoh (mis. USER:PASSWORD) jangan disimpan apa adanya — centang manual kalau nilai contohnya memang mau dipakai.
          </p>
          <table className="stack env-import">
            <thead><tr><th style={{ width: 32 }} /><th style={{ width: '38%' }}>Key</th><th>Nilai</th></tr></thead>
            <tbody>
              {rows.map((r, i) => (
                <tr key={r.key}>
                  <td className="cell-check"><input type="checkbox" checked={r.selected} onChange={(e) => update(i, { selected: e.target.checked })} aria-label={`Simpan ${r.key}`} /></td>
                  <td className="cell-main">
                    <code>{r.key}</code>
                    {r.exists && <span className="badge" style={{ marginLeft: 8 }}>sudah ada</span>}
                    {r.comment && <div className="faint small">{r.comment}</div>}
                  </td>
                  <td>
                    <input
                      className="full"
                      value={r.value}
                      placeholder="kosong"
                      onChange={(e) => update(i, { value: e.target.value, selected: true })}
                    />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="row" style={{ marginTop: 12 }}>
            <select value={scope} onChange={(e) => setScope(e.target.value as 'runtime' | 'build')} aria-label="Scope">
              <option value="runtime">runtime</option>
              <option value="build">build</option>
            </select>
            <button className="primary" disabled={busy || count === 0} onClick={() => void save()}>
              {busy ? 'Menyimpan…' : `Simpan ${count} variabel`}
            </button>
            <button className="nav-btn" onClick={() => setRows(null)}>Batal</button>
          </div>
        </>
      )}
    </div>
  );
}
