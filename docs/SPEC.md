# Technical Specification — ARVEDEPLOY

## 1. Stack acuan
- Backend/control plane: Go.
- Dashboard: React + TypeScript, build menjadi aset statis.
- Metadata database: PostgreSQL lokal.
- Reverse proxy: Nginx native.
- Process manager: systemd.
- Runtime isolation: Docker Engine opsional, hanya untuk preset yang membutuhkannya.
- Terminal UI: xterm.js; backend WebSocket + PTY (fase lanjutan).
- CI/build: GitHub Actions.
- Router HTTP: `net/http` standar; tambah router hanya jika benar-benar dibutuhkan.

Versi dependency wajib dipin dan diperbarui melalui proses security review.

## 2. Direktori host
```text
/opt/arvedeploy/                 # binary, dashboard, versi aplikasi control plane
/etc/arvedeploy/                 # konfigurasi root-readable saja
/var/lib/arvedeploy/             # database state jika bukan di PostgreSQL, metadata cache
/var/lib/arvedeploy/projects/    # metadata dan workspace terkontrol
/var/lib/arvedeploy/releases/    # artifact/release immutable
/var/log/arvedeploy/             # log ter-rotate
/run/arvedeploy/                 # socket dan pid runtime
```
Project release sebaiknya dipisahkan dari workspace terminal. Ownership tidak boleh membuat developer dapat menulis ke release aktif.

## 3. Komponen
- API server: autentikasi, RBAC, project, domain, deployment, audit.
- Worker: antrean deployment, artifact validation, release activation, cleanup.
- GitHub adapter: webhook, status/check, repository metadata.
- Artifact receiver: upload terautentikasi dengan batas ukuran dan checksum.
- Runtime manager: systemd unit atau Docker runtime sesuai preset.
- Nginx manager: generate konfigurasi dari template ter-escape, test `nginx -t`, reload.
- Terminal gateway (fase lanjutan): ticket, WebSocket, PTY, lifecycle sandbox.
- Scheduler: SSL renewal check, cleanup, backup check, resource sampling.

## 4. Data model minimum
- `users(id,email,password_hash,status,created_at,totp_secret,totp_enabled,totp_last_step)`
- `roles(id,name)`
- `memberships(user_id,role_id,scope_type,scope_id)`
- `projects(id,name,slug,repository_id,branch,preset,status,created_at)`
- `repositories(id,provider,owner,name,credential_ref)`
- `domains(id,project_id,hostname,tls_status,verification_status)`
- `deployments(id,project_id,commit_sha,artifact_digest,status,started_at,finished_at,release_id,trigger)`
- `releases(id,project_id,artifact_path,manifest_json,health_status,created_at)`
- `audit_logs(id,actor_id,action,resource_type,resource_id,metadata_json,created_at)`
- `secrets(id,scope_type,scope_id,ciphertext,key_version,created_at)`
- `env_vars(id,project_id,key,scope,ciphertext,key_version,updated_at)` — unik `(project_id,key,scope)`; scope `build` atau `runtime`.
- `deployment_logs(id,deployment_id,seq,level,message,created_at)` — sumber replay SSE.
- `monitoring_samples(id,project_id nullable,cpu_percent,mem_bytes,disk_bytes,recorded_at)` — retensi 7 hari.

Gunakan foreign key, index pada foreign key dan kolom pencarian, timestamp UTC, serta migration versioning.

## 5. API surface (contoh awal)
```text
POST   /api/v1/auth/login
POST   /api/v1/auth/logout
POST   /api/v1/auth/totp/setup
POST   /api/v1/auth/totp/enable
POST   /api/v1/auth/totp/disable
GET    /api/v1/me
GET    /api/v1/projects
POST   /api/v1/projects
GET    /api/v1/projects/{id}
PATCH  /api/v1/projects/{id}
POST   /api/v1/projects/{id}/deployments
GET    /api/v1/projects/{id}/deployments
POST   /api/v1/deployments/{id}/rollback
POST   /api/v1/deployments/{id}/cancel
POST   /api/v1/projects/{id}/domains
POST   /api/v1/webhooks/github/{installation_id}
POST   /api/v1/ci/{project_id}/start|plan|artifact|failed   # token identitas GitHub Actions
POST   /api/v1/projects/{id}/build-mode
GET    /api/v1/projects/{id}/github-build
POST   /api/v1/artifacts
GET    /api/v1/projects/{id}/env
PUT    /api/v1/projects/{id}/env/{key}
DELETE /api/v1/projects/{id}/env/{key}
GET    /api/v1/monitoring/server
GET    /api/v1/projects/{id}/health
GET    /api/v1/deployments/{id}/stream
GET    /api/v1/deployments/latest
```
Endpoint `env` hanya mengembalikan nilai masked. Endpoint `stream` adalah SSE dengan `Last-Event-ID`. Endpoint `latest` mengembalikan deployment terbaru tiap project yang boleh dibaca user, termasuk `phase` (`github_build`, `prepare`, `checkout`, `build`, `start`, `health_check`, `switch`, `verify`; tetap di tahap tempat deploy gagal) dan `commit_message` (baris pertama pesan commit dari push GitHub); dashboard memakainya untuk progres langsung.
```
Semua endpoint wajib autentikasi, authorization per resource, validasi input, rate limit yang sesuai, dan response error konsisten. Webhook menggunakan signature provider dan `/ci/` token identitas GitHub Actions, bukan session login.

## 6. Artifact contract
Manifest minimal:
```json
{
  "schema_version": 1,
  "project_id": "project-id",
  "commit_sha": "full-commit-sha",
  "preset": "go-binary",
  "artifact": "artifact.tar.gz",
  "sha256": "hex-digest",
  "created_at": "RFC3339 timestamp",
  "entrypoint": "./app"
}
```
Validasi ukuran, tipe, path traversal, symlink berbahaya, digest, project binding, commit SHA, dan signature/identity pipeline sebelum ekstraksi. Ekstraksi dilakukan ke direktori staging non-root. Jangan menerima path absolut dari manifest.

## 7. Queue dan concurrency
- PostgreSQL-backed durable queue atau tabel job dengan lease/heartbeat.
- Unique lock per project.
- Global apply concurrency = 1 pada baseline VPS kecil.
- Job memiliki timeout, retry policy terbatas, dead-letter/error state.
- Webhook duplicate tidak membuat deployment ganda.
- Build tidak dijalankan oleh worker VPS secara default.

## 8. Release activation
1. Validasi resource dan artifact.
2. Buat direktori release baru immutable.
3. Siapkan runtime slot kandidat.
4. Jalankan candidate dan health check.
5. Validasi konfigurasi Nginx dengan `nginx -t`.
6. Alihkan upstream/symlink secara atomik.
7. Reload Nginx dan verifikasi endpoint publik/lokal.
8. Jika gagal, kembalikan upstream/symlink sebelumnya dan hentikan kandidat.
9. Tandai deployment sukses hanya setelah verifikasi.

### Status deployment
Alur normal:
`QUEUED -> ARTIFACT_RECEIVED -> VALIDATING -> STARTING -> HEALTH_CHECK -> SWITCHING -> VERIFYING -> SUCCESS`

Status akhir: `FAILED`, `CANCELLED`, `SUPERSEDED`, `ROLLED_BACK`.

Build di CI dilacak sebagai status eksternal dari GitHub, bukan state di VPS. Setiap transisi dicatat di database dan aman diulang setelah worker restart.

Release baru berjalan berdampingan dengan release lama sampai health check lulus; traffic dipindah lalu release lama dihentikan setelah drain. Deploy ditolak lebih dulu bila disk atau RAM bebas tidak cukup untuk release baru.

## 9. Runtime presets
| Preset | Cara menjalankan | Catatan |
|---|---|---|
| `react-static` | Nginx static release | **Didukung**; build di CI/source |
| `go-binary` | systemd native | **Didukung**; binary immutable, user non-root |
| `nextjs-node` | Node.js native via systemd (`output: 'standalone'`) | **Didukung** |
| `laravel` | FrankenPHP native via systemd | **Didukung**; migrate, scheduler, queue worker |
| `wordpress` | FrankenPHP native via systemd | **Didukung**; repo lengkap atau `wp-content` |
| `go-container` | Docker terbatas | **Belum didukung**; API dan manifest menolak |
| `go-react-embedded` | satu binary Go | **Belum didukung**; API dan manifest menolak |

Preset yang belum didukung ditolak di boundary API agar tidak ada project yang
dibuat lalu gagal jauh di worker. Endpoint tambahan: `GET /api/v1/toolchains`,
`POST /api/v1/toolchains/{name}/install` (owner), `GET|POST
/api/v1/projects/{id}/database` (database MariaDB atau PostgreSQL per project, hanya bila diminta; body POST `{"engine": "mariadb"|"postgres"}`). `/api/v1/projects/{id}/database/{manage,backup,restore,password,move,move/undo,backups/{file}}` (pemilik server) berjalan di belakang dan statusnya dibaca dari `manage`.
`PATCH /api/v1/projects/{id}` juga menerima `go_version`, `node_version`, dan
`php_version` (string; kosong = otomatis atau bawaan server; PHP diisi versi
FrankenPHP).

## 10. Resource controls
- Cgroup/container memory, CPU, PID limit untuk container.
- systemd `MemoryMax`, `CPUQuota`, `TasksMax` bila native.
- Disk quota/cleanup dan reserved free-space threshold.
- Jangan mulai candidate atau terminal saat memory/disk pressure melewati ambang.
- Nilai limit konfigurabel dan harus diuji per runtime.

## 11. Dashboard access & TLS
Mode `both`: Nginx menyediakan akses IP dan domain. Domain dashboard menjadi canonical origin untuk login dan cookie secure. Akses IP dapat dibatasi atau diarahkan ke halaman informasi; jangan mengizinkan downgrade autentikasi. Let's Encrypt hanya untuk hostname publik yang memenuhi challenge. HTTP-01 memerlukan port 80; TLS service memerlukan port 443. DNS AAAA yang salah dapat mengganggu validasi.

## 12. Configuration
Environment file `/etc/arvedeploy/arvedeploy.env`, mode `0600`, owner root atau user service sesuai kebutuhan. Jangan menaruh secret di argumen proses, log, output installer, atau repo. Rotasi secret harus didukung.

## 13. Backup
- `pg_dump` metadata harian, terenkripsi, dengan retensi 7 hari di VPS.
- Backup `/etc/arvedeploy` dan daftar release aktif.
- Salinan backup disimpan di luar VPS.
- Restore diuji di lingkungan uji sebelum setiap rilis.
