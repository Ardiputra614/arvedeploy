import { useCallback, useEffect, useRef, useState } from 'react';
import { apiFetch, apiRaw, FileEntry } from './api';

interface Props {
  projectId: string;
  confirm: (title: string, action: () => Promise<void>) => void;
}

const TEXT_LIMIT = 2 * 1024 * 1024;

function join(dir: string, name: string) {
  return `${dir.replace(/\/+$/, '')}/${name}`;
}

function fmtSize(n: number) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 ** 2) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 ** 2).toFixed(1)} MB`;
}

function fmtDate(iso: string) {
  const d = new Date(iso);
  return d.toLocaleString(undefined, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' });
}

function Icon({ dir }: { dir: boolean }) {
  return dir ? (
    <svg className="file-icon dir" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
      <path d="M1.5 3.5A1.5 1.5 0 0 1 3 2h3.2l1.6 1.6H13A1.5 1.5 0 0 1 14.5 5v7.5A1.5 1.5 0 0 1 13 14H3a1.5 1.5 0 0 1-1.5-1.5z" />
    </svg>
  ) : (
    <svg className="file-icon" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.3" aria-hidden="true">
      <path d="M4 1.75h5.2L12.5 5v9.25H4z" /><path d="M9 1.75V5.2h3.5" />
    </svg>
  );
}

export default function FileManager({ projectId, confirm }: Props) {
  const [dir, setDir] = useState('/');
  const [entries, setEntries] = useState<FileEntry[] | null>(null);
  const [error, setError] = useState('');
  const [editing, setEditing] = useState<{ path: string; text: string; original: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [dragging, setDragging] = useState(false);
  const uploadRef = useRef<HTMLInputElement>(null);

  const base = `/api/v1/projects/${projectId}/files`;

  const load = useCallback(async (path: string) => {
    setError('');
    try {
      const res = await apiFetch<{ path: string; entries: FileEntry[] }>(`${base}?path=${encodeURIComponent(path)}`);
      setEntries(res.entries);
      setDir(res.path);
    } catch (e) {
      setEntries(null);
      setError((e as Error).message);
    }
  }, [base]);

  useEffect(() => { setEditing(null); void load('/'); }, [load]);

  async function run(fn: () => Promise<unknown>) {
    setBusy(true);
    setError('');
    try {
      await fn();
      await load(dir);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function open(entry: FileEntry) {
    const path = join(dir, entry.name);
    if (entry.type === 'dir') return void load(path);
    if (entry.type !== 'file') return;
    if (entry.size > TEXT_LIMIT) return download(path);
    setError('');
    try {
      const res = await apiRaw(`${base}/content?path=${encodeURIComponent(path)}`);
      const buf = new Uint8Array(await res.arrayBuffer());
      if (buf.slice(0, 8000).includes(0)) return download(path);
      const text = new TextDecoder().decode(buf);
      setEditing({ path, text, original: text });
    } catch (e) {
      setError((e as Error).message);
    }
  }

  function download(path: string) {
    window.location.href = `${base}/content?path=${encodeURIComponent(path)}&download=1`;
  }

  async function upload(list: FileList | null) {
    if (!list || list.length === 0) return;
    await run(async () => {
      for (const file of Array.from(list)) {
        await apiRaw(`${base}/content?path=${encodeURIComponent(join(dir, file.name))}`, { method: 'PUT', body: file });
      }
    });
    if (uploadRef.current) uploadRef.current.value = '';
  }

  const crumbs = dir.split('/').filter(Boolean);

  if (editing) {
    const changed = editing.text !== editing.original;
    return (
      <div className="card flush editor">
        <div className="editor-bar">
          <code>{editing.path}</code>
          <div className="row">
            <button className="nav-btn bordered small" onClick={() => download(editing.path)}>Unduh</button>
            <button className="nav-btn bordered small" onClick={() => {
              if (changed && !window.confirm('Buang perubahan yang belum disimpan?')) return;
              setEditing(null);
            }}>Tutup</button>
            <button className="primary small" disabled={!changed || busy} onClick={() => void run(async () => {
              await apiRaw(`${base}/content?path=${encodeURIComponent(editing.path)}`, { method: 'PUT', body: editing.text });
              setEditing({ ...editing, original: editing.text });
            })}>{busy ? 'Menyimpan…' : 'Simpan'}</button>
          </div>
        </div>
        {error && <div className="alert" style={{ margin: 12 }}>{error}</div>}
        <textarea spellCheck={false} value={editing.text} onChange={(e) => setEditing({ ...editing, text: e.target.value })} />
      </div>
    );
  }

  return (
    <div
      className={`card flush ${dragging ? 'dropzone' : ''}`}
      onDragOver={(e) => { e.preventDefault(); setDragging(true); }}
      onDragLeave={() => setDragging(false)}
      onDrop={(e) => { e.preventDefault(); setDragging(false); void upload(e.dataTransfer.files); }}
    >
      <div className="card-head">
        <nav className="crumbs" aria-label="Folder">
          <button onClick={() => void load('/')}>data</button>
          {crumbs.map((c, i) => (
            <span key={i} className="row" style={{ gap: 2 }}>
              <span>/</span>
              <button onClick={() => void load('/' + crumbs.slice(0, i + 1).join('/'))}>{c}</button>
            </span>
          ))}
        </nav>
        <div className="row">
          <button className="nav-btn bordered small" disabled={busy || entries === null} onClick={() => {
            const name = window.prompt('Nama folder baru');
            if (name) void run(() => apiFetch(`${base}/mkdir`, { method: 'POST', body: JSON.stringify({ path: join(dir, name) }) }));
          }}>Folder baru</button>
          <button className="primary small" disabled={busy || entries === null} onClick={() => uploadRef.current?.click()}>Unggah file</button>
          <input ref={uploadRef} type="file" multiple hidden onChange={(e) => void upload(e.target.files)} />
        </div>
      </div>
      {error && <div className="alert" style={{ margin: '12px 20px' }}>{error}</div>}
      <p className="muted small" style={{ margin: '12px 20px 4px' }}>
        Data permanen aplikasi (upload, storage, SQLite). Tidak berubah saat deploy. Kode aplikasi diatur lewat Git. Maksimal 50 MB per file.
      </p>
      <table className="stack">
        <thead><tr><th>Nama</th><th className="hide-sm">Ukuran</th><th className="hide-sm">Diubah</th><th /></tr></thead>
        <tbody>
          {dir !== '/' && (
            <tr className="clickable" onClick={() => void load(dir.split('/').slice(0, -1).join('/') || '/')}>
              <td colSpan={4}><span className="file-name"><Icon dir />..</span></td>
            </tr>
          )}
          {entries?.map((e) => {
            const path = join(dir, e.name);
            return (
              <tr key={e.name}>
                <td className="cell-main">
                  <button className="file-name" onClick={() => void open(e)} disabled={e.type === 'symlink' || e.type === 'other'}>
                    <Icon dir={e.type === 'dir'} />{e.name}{e.type === 'symlink' && <span className="faint small">(symlink)</span>}
                  </button>
                </td>
                <td className="hide-sm muted">{e.type === 'dir' ? '' : fmtSize(e.size)}</td>
                <td className="hide-sm muted small">{fmtDate(e.mod_time)}</td>
                <td className="actions">
                  {e.type === 'file' && <button className="nav-btn small" onClick={() => download(path)}>Unduh</button>}
                  <button className="nav-btn small" onClick={() => {
                    const to = window.prompt('Nama baru', e.name);
                    if (to && to !== e.name) void run(() => apiFetch(`${base}/rename`, { method: 'POST', body: JSON.stringify({ from: path, to: join(dir, to) }) }));
                  }}>Ganti nama</button>
                  <button className="danger small" onClick={() => confirm(
                    e.type === 'dir' ? `Hapus folder ${e.name} beserta seluruh isinya?` : `Hapus ${e.name}?`,
                    () => run(() => apiFetch(`${base}?path=${encodeURIComponent(path)}`, { method: 'DELETE' })),
                  )}>Hapus</button>
                </td>
              </tr>
            );
          })}
          {entries && entries.length === 0 && (
            <tr><td colSpan={4} className="muted">Folder kosong. Seret file ke sini atau klik Unggah file.</td></tr>
          )}
        </tbody>
      </table>
    </div>
  );
}
