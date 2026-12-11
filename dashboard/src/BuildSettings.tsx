import { useEffect, useState } from 'react';
import { apiFetch, Detection, Project } from './api';

interface Props {
  project: Project;
  onSaved: () => Promise<void> | void;
}

// Versions the server uses when a project asks for nothing else. Keep in step
// with backend/internal/runtimever (a backend test checks the helper scripts).
const GO_PIN = '1.27.5';
const NODE_PIN = '20.18.1';
const PHP_PIN = '1.13.1';

/** Edit how an existing project is built; changes apply to the next deploy. */
export default function BuildSettings({ project, onSaved }: Props) {
  const [preset, setPreset] = useState(project.preset);
  const [branch, setBranch] = useState(project.branch);
  const [outputDir, setOutputDir] = useState(project.output_dir || '');
  const [buildTarget, setBuildTarget] = useState(project.build_target || '');
  const [healthPath, setHealthPath] = useState(project.health_check_path || '/');
  const [goVersion, setGoVersion] = useState(project.go_version || '');
  const [nodeVersion, setNodeVersion] = useState(project.node_version || '');
  const [phpVersion, setPhpVersion] = useState(project.php_version || '');
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);

  useEffect(() => {
    setPreset(project.preset);
    setBranch(project.branch);
    setOutputDir(project.output_dir || '');
    setBuildTarget(project.build_target || '');
    setHealthPath(project.health_check_path || '/');
    setGoVersion(project.go_version || '');
    setNodeVersion(project.node_version || '');
    setPhpVersion(project.php_version || '');
    setMsg(null);
  }, [project]);

  const changed = preset !== project.preset || branch !== project.branch || outputDir !== (project.output_dir || '')
    || buildTarget !== (project.build_target || '') || healthPath !== (project.health_check_path || '/')
    || goVersion !== (project.go_version || '') || nodeVersion !== (project.node_version || '')
    || phpVersion !== (project.php_version || '');

  async function detect() {
    if (!project.repo_full_name) return;
    setBusy(true);
    setMsg(null);
    try {
      const q = new URLSearchParams({ repo: project.repo_full_name, branch });
      if (project.github_installation_id) q.set('installation_id', String(project.github_installation_id));
      const res = await apiFetch<{ detected: boolean; detection?: Detection }>(`/api/v1/github/detect?${q}`);
      if (!res.detected || !res.detection) {
        setMsg({ ok: false, text: 'Framework tidak terdeteksi otomatis.' });
        return;
      }
      const d = res.detection;
      setPreset(d.preset);
      setOutputDir(d.output_dir || '');
      setBuildTarget(d.build_target || '');
      if (d.health_check_path) setHealthPath(d.health_check_path);
      setMsg({ ok: true, text: `Terdeteksi: ${d.framework}. ${(d.notes || []).join(' ')} Periksa lalu simpan.` });
    } catch (e) {
      setMsg({ ok: false, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  }

  async function save() {
    setBusy(true);
    setMsg(null);
    try {
      await apiFetch(`/api/v1/projects/${project.id}`, {
        method: 'PATCH',
        body: JSON.stringify({
          preset,
          branch,
          output_dir: preset === 'react-static' || preset === 'go-binary' ? outputDir : '',
          build_target: preset === 'go-binary' ? buildTarget : '',
          health_check_path: healthPath,
          go_version: goVersion.trim(),
          node_version: nodeVersion.trim(),
          php_version: phpVersion.trim(),
        }),
      });
      setMsg({ ok: true, text: 'Tersimpan. Berlaku pada deploy berikutnya.' });
      await onSaved();
    } catch (e) {
      setMsg({ ok: false, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="card">
      <div className="row spread">
        <h3 style={{ margin: 0 }}>Pengaturan build</h3>
        {project.repo_full_name && (
          <button className="nav-btn bordered small" disabled={busy} onClick={() => void detect()}>Deteksi ulang</button>
        )}
      </div>
      <div className="form-grid" style={{ gridTemplateColumns: '1fr' }}>
        <label>Framework
          <select value={preset} onChange={(e) => setPreset(e.target.value as Project['preset'])}>
            <option value="react-static">Static (React/Vite/HTML)</option>
            <option value="nextjs-node">Next.js (server)</option>
            <option value="go-binary">Go server</option>
            <option value="laravel">Laravel (PHP)</option>
            <option value="wordpress">WordPress (PHP)</option>
          </select>
        </label>
        <label>Branch produksi<input value={branch} onChange={(e) => setBranch(e.target.value)} /></label>
        {preset === 'react-static' && (
          <label>Folder output<input placeholder="dist" value={outputDir} onChange={(e) => setOutputDir(e.target.value)} /></label>
        )}
        {preset === 'go-binary' && (
          <>
            <label>Package Go<input placeholder="." value={buildTarget} onChange={(e) => setBuildTarget(e.target.value)} /></label>
            <label>Frontend (opsional)<input placeholder="frontend/dist" value={outputDir} onChange={(e) => setOutputDir(e.target.value)} /></label>
          </>
        )}
        <label>Health check<input placeholder="/" value={healthPath} onChange={(e) => setHealthPath(e.target.value)} />
          <span className="faint small" style={{ fontWeight: 400 }}><code>/</code> cukup memastikan aplikasi menjawab. Path khusus (mis. <code>/api/v1/health</code>) harus menjawab 2xx.</span>
        </label>
      </div>
      <h4 style={{ marginBottom: 4 }}>Versi runtime</h4>
      <p className="faint small" style={{ marginTop: 0 }}>
        Kosongkan untuk otomatis. Versi yang belum ada diunduh saat deploy berikutnya dan dicek checksum resminya.
      </p>
      <div className="form-grid" style={{ gridTemplateColumns: '1fr' }}>
        {preset === 'go-binary' && (
          <label>Go<input placeholder={`otomatis (go.mod, minimal ${GO_PIN})`} value={goVersion} onChange={(e) => setGoVersion(e.target.value)} />
            <span className="faint small" style={{ fontWeight: 400 }}>Contoh <code>1.22.5</code>. Otomatis memakai baris <code>toolchain</code> atau <code>go</code> di go.mod bila lebih baru dari {GO_PIN}.</span>
          </label>
        )}
        {preset !== 'wordpress' && (
          <label>Node.js<input placeholder={`otomatis (.nvmrc / package.json, bawaan ${NODE_PIN})`} value={nodeVersion} onChange={(e) => setNodeVersion(e.target.value)} />
            <span className="faint small" style={{ fontWeight: 400 }}>Contoh <code>18</code> atau <code>22.11.0</code>. Hanya dipakai bila proyek punya package.json.</span>
          </label>
        )}
        {(preset === 'laravel' || preset === 'wordpress') && (
          <label>FrankenPHP<input placeholder={`bawaan server (${PHP_PIN})`} value={phpVersion} onChange={(e) => setPhpVersion(e.target.value)} />
            <span className="faint small" style={{ fontWeight: 400 }}>Versi PHP ikut versi FrankenPHP yang dipilih, contoh <code>1.12.2</code>.</span>
          </label>
        )}
      </div>
      {msg && <p className="small" style={{ color: msg.ok ? 'var(--success)' : 'var(--danger)', marginTop: 0 }}>{msg.text}</p>}
      <button className="primary" disabled={busy || !changed} onClick={() => void save()}>{busy ? 'Menyimpan…' : 'Simpan'}</button>
    </div>
  );
}
