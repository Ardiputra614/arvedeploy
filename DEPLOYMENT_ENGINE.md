# ARVEDEPLOY Deployment Engine

Tanggal: 2026-12-06

Dokumen ini menjelaskan status **aktual** deployment engine berdasarkan source, bukan target. Preset `react-static` dan `go-binary` memiliki pipeline nyata dan lulus unit test. Preset `go-container`, `nextjs-node`, dan `go-react-embedded` belum didukung dan ditolak secara eksplisit. Seluruh alur host (nginx/systemd/Postgres nyata) **belum diuji end-to-end**.

## Ringkasan status

| Preset | Status | Perilaku worker |
| --- | --- | --- |
| `react-static` | Didukung (unit test) | Materialize artifact → health check `index.html` → symlink `current` + nginx site → verifikasi |
| `go-binary` | Didukung (unit test) | Materialize artifact → start process native + port → health check HTTP → nginx upstream switch → verifikasi → stop proses lama |
| `go-container` | Belum didukung | Deployment FAILED: "runtime preset is not supported" |
| `nextjs-node` | Belum didukung | Deployment FAILED |
| `go-react-embedded` | Belum didukung | Deployment FAILED |

Tidak ada klaim zero-downtime untuk runtime native. Untuk static, switch symlink bersifat atomik pada level filesystem. Untuk native, switch nginx mengarahkan upstream ke port proses baru, tetapi koneksi yang sedang berjalan tidak di-drain dan routing belum diuji end-to-end di host.

## Pipeline aktual

Entry point: `Worker.ProcessOnce` → `Worker.executePipeline` (`backend/internal/worker/worker.go`). Worker mengambil satu job pending dari persistent queue (`AcquireNextJob`, concurrency 1).

1. **Admission** — cek free disk/memory (`internal/admission`).
2. **Validasi preset & artifact** — hanya `react-static`/`go-binary` diterima; commit SHA wajib ada. Manifest staging (`manifest.json`) dibaca lebih dulu; jika `preset` di manifest tidak cocok dengan project, deployment FAILED.
3. **Materialize** — `runtime.Manager.MaterializeRelease` menyalin:
   ```
   <releases-dir>/<project>/staging/<commit-sha>/unpacked
   ```
   ke:
   ```
   <releases-dir>/<project>/releases/<release-id>
   ```
   Salinan dibuat di direktori temp lalu di-`rename` agar release parsial tidak pernah dianggap valid.
4. **Runtime native (khusus `go-binary`)** — sebelum release record dibuat:
   - entrypoint diambil dari manifest (`entrypoint`); jika kosong, `DetectEntrypoint` mencari executable di root atau `bin/`;
   - env scope `runtime` didekripsi AES-256-GCM (master key wajib, worker kini menerima key yang sama dengan API) dan diteruskan ke proses; value tidak pernah dilog;
   - environment proses hanya allowlist PATH/LANG/LC_ALL/TZ/HOME/TMPDIR/PORT + env project; env control plane tidak diwarisi;
   - `AllocatePort` memilih port loopback bebas (30000–39999);
   - `StartProcess` menjalankan entrypoint sebagai process group detached dengan `cwd` = release dir, `PORT=<port>`, stdout/stderr ke log per release (rotasi 10 MiB), dan state PID/port/start-time persisten di `runtime/<release-id>.json`.
5. **Release record** — record `Release` dibuat dengan `artifact_path`, `manifest_json`, `port` (native), dan `health_status=unknown`.
6. **Health check** — static: `index.html` harus ada dan regular file. Native: HTTP check ke `http://127.0.0.1:<port><health_check_path>` dengan retry window 10 percobaan/1 detik agar proses yang butuh waktu bind port tidak langsung gagal; status dibandingkan dengan `health_check_status`. Kegagalan membuat deployment FAILED, proses kandidat dihentikan, dan release aktif lama tetap dipertahankan.
7. **Switch traffic** — `traffic.Switcher.Switch` (`backend/internal/traffic/traffic.go`):
   - static: `SwitchStaticSymlink` memperbarui symlink `<releases-dir>/<project>/current` secara atomik (temp symlink + rename);
   - native: menulis/reload satu site nginx per domain yang mengarah ke `http://127.0.0.1:<port>`;
   - site mendukung WebSocket/SSE dan HSTS saat TLS aktif; config ditulis lewat temp file unik + rename;
   - nginx hanya dijalankan bila `Nginx`/`Store` dikonfigurasi (unit test/dev tanpa nginx tetap jalan);
   - **native wajib punya minimal satu domain**; tanpa domain, switch gagal dan deployment tidak diklaim sukses.
8. **Verify** — health check diulang. Jika gagal, traffic dikembalikan ke release sebelumnya dan metadata active release dipulihkan. Jika ini release pertama (tidak ada release sebelumnya), symlink/nginx site dihapus (`Clear`) agar tidak menunjuk release mati.
9. **Activate** — `SetActiveRelease` menandai release baru aktif, deployment SUCCESS, project `active`.
10. **Stop proses lama (native)** — setelah release baru live, proses release sebelumnya dihentikan (`StopReleaseProcess`). Kegagalan menghentikan proses lama dicatat sebagai warning, tidak membatalkan deployment yang sudah sukses.
11. **Retention & cleanup** — `PruneReleases` menyimpan release aktif, release sebelumnya (untuk rollback), dan `RetentionCount` release terbaru; process state/log release yang dihapus ikut dibersihkan. Staging `<commit-sha>` dihapus setelah sukses.

Setiap langkah penting dicatat ke deployment log. Pesan error tidak memuat secret.

## Job queue dan streaming

- `AcquireNextJob` mengambil satu job pending per worker, dengan lease 30 menit. Job `running` yang lease-nya kedaluwarsa (worker crash/kill -9/reboot) di-requeue; job yang sudah mencapai `max_attempts` dipindahkan ke `dead_letter` dan deployment-nya ditandai FAILED. `CompleteJob` membersihkan lease.
- `GET /api/v1/deployments/{id}/stream` mengirim backlog log (mendukung `Last-Event-ID`), mem-poll log baru tiap detik, mengirim heartbeat 15 detik, memakai write deadline 30 detik, lalu mengirim event `done` saat deployment terminal.
- Request deploy manual/webhook membuat deployment `QUEUED` + job durable; kegagalan enqueue menandai deployment FAILED, bukan sukses palsu.

## Keamanan materialisasi

`MaterializeRelease`/`CleanupStaging` menolak:

- project ID / release ID kosong, `.`, `..`, mengandung `/`, `\`, atau NUL;
- commit SHA yang bukan 40 karakter hex lowercase;
- staging yang bukan direktori;
- symlink di dalam artifact;
- file non-regular (device, socket, FIFO);
- path yang keluar dari direktori release (path traversal).

Jika penyalinan gagal, direktori release tidak dipublikasikan. Staging tidak dihapus saat deployment gagal agar bisa diinspeksi/di-retry secara manual.

## Keamanan eksekusi proses (`runtime.StartProcess`)

- `releaseDir` harus berada di dalam `ReleasesDir` dan bukan `ReleasesDir` itu sendiri.
- Entrypoint harus path relatif, tidak absolut, tidak mengandung `..`, tidak keluar dari release dir, berupa regular file, dan executable.
- Nama env divalidasi (`^[A-Za-z_][A-Za-z0-9_]*$`), tidak boleh mengandung NUL, dan nama `ARVEDEPLOY_*` ditolak.
- Environment proses tidak mewarisi `os.Environ()`; hanya allowlist kecil + env project sehingga secret control plane tidak bocor.
- Port harus valid dan bebas.
- Proses dijalankan sebagai process group (`Setpgid`) agar stop mengirim sinyal ke seluruh grup.
- `StopProcess` mengirim SIGTERM ke group, menunggu 5 detik, lalu SIGKILL; zombie dianggap sudah berhenti agar tidak menunggu selamanya.
- State menyimpan start time `/proc/<pid>/stat`; PID yang didaur ulang tidak dianggap proses aplikasi.
- Proses tidak diikat ke `ctx` request deployment (tetap hidup setelah request selesai) dan di-`Wait()` di background agar tidak menjadi zombie.
- Log proses dirotasi pada 10 MiB (`<release>.log.1` menyimpan satu generasi sebelumnya).

Catatan: proses masih berjalan sebagai user service ARVEDEPLOY, belum sebagai systemd unit/cgroup dan belum sebagai user terpisah per aplikasi.

## Struktur direktori

```text
<releases-dir>/<project>/
  staging/<commit-sha>/unpacked/      # hasil upload, sementara
  staging/<commit-sha>/manifest.json  # manifest tervalidasi
  releases/<release-id>/              # immutable, isi artifact
  current -> releases/<release-id>    # symlink untuk static
  runtime/<release-id>.json           # state PID/port native
  logs/<release-id>.log               # stdout/stderr proses native
```

`ReleasesDir` berasal dari config (`ARVEDEPLOY_RELEASES_DIR`).

## Health check

Implementasi aktif: `httpHealthChecker` di `backend/cmd/arvedeploy-worker/main.go`.

- **Static**: wajib ada `index.html` regular file di `artifact_path`.
- **Native (`go-binary`)**: wajib punya `Port`; jika `Port == 0`, health check error. HTTP check memakai `http://127.0.0.1:<port><health_check_path>` dan membandingkan `health_check_status`.

## Rollback

- **Static**: API melakukan symlink switch ke release sebelumnya sebelum memperbarui metadata; worker juga me-revert symlink jika switch/verifikasi gagal. Switch menolak release di luar `ReleasesDir`, release yang hilang, atau target bukan direktori.
- **Native (`go-binary`)**: API (`handleRollback`, `backend/internal/api/server.go`):
  1. entrypoint diambil dari manifest release, fallback deteksi executable;
  2. env runtime didekripsi;
  3. `EnsureProcess` memastikan proses release lama hidup, atau men-start ulang di port lama bila bebas / port baru;
  4. port baru dipersist bila berubah;
  5. `Switcher.Switch` mengarahkan nginx ke release lama;
  6. metadata active release diperbarui, lalu proses yang aktif sebelum rollback dihentikan.
  Jika switch/metadata gagal, proses yang baru distart dihentikan dan traffic dikembalikan ke release aktif sebelumnya.
- **Preset lain**: API mengembalikan `501 Not Implemented`. Tidak ada perubahan metadata yang mengklaim rollback berhasil.

Bukti test: `backend/internal/api/rollback_test.go` (static + native sukses, release di luar root, release hilang, kegagalan switch).

## Nginx dan privilege

`nginx.Manager` (`backend/internal/nginx/manager.go`):

- hostname divalidasi ketat (mencegah config injection), site name dibatasi regex aman;
- upstream hanya boleh `http://127.0.0.1:<port>` atau `http://[::1]:<port>`;
- static root/TLS path menolak karakter berbahaya;
- config ditulis atomik, lalu `nginx -t` + `systemctl reload nginx`;
- jika validasi/reload gagal, file config lama dipulihkan;
- `RemoveSiteConfig` menghapus site dengan rollback serupa;
- service non-root mengirim permintaan ke helper root `arvedeploy-api nginx-site` lewat `sudo -n` (`backend/internal/nginx/helper.go`); helper memeriksa nilai dan menyusun konfigurasinya sendiri;
- unit API/worker diberi `ReadWritePaths=/etc/nginx/arvedeploy.d` (milik root, hanya helper yang menulis);
- helper menjalankan `nginx -t` lewat `systemd-run` (`backend/internal/nginx/hostrunner.go`), di luar tampilan read-only unit API/worker, sehingga deploy tetap jalan setelah Nginx di-restart. Tanpa systemd, perintahnya dijalankan langsung.

## Yang belum ada (jangan diklaim selesai)

- Checkout source dan isolated build environment (pipeline dimulai dari artifact upload).
- Build timeout/resource limit/concurrency di luar admission check.
- systemd unit application, cgroups (MemoryMax/CPUQuota/TasksMax), restart-on-failure, user terpisah per aplikasi.
- Graceful shutdown/connection draining dan zero-downtime native.
- Nginx per-domain routing, TLS certbot, dan renewal hook yang teruji end-to-end di host.
- Integration test dengan Postgres nyata (migration `003` dan job lease recovery belum diuji di DB nyata).
- E2E host terisolasi (installer/nginx/systemd/certbot).
- Perilaku saat proses mati di luar ARVEDEPLOY atau state process hilang (PID reuse sudah dijaga, pemulihan otomatis belum).

## Cara verifikasi saat ini

```bash
cd backend
go test -count=1 ./...
go build ./...
go vet ./...
gofmt -l .
```

Test yang relevan:

- `backend/internal/runtime/manager_test.go` — materialization, invalid input, symlink rejection, staging cleanup guard, atomic symlink switch/clear.
- `backend/internal/runtime/process_test.go` — lifecycle start/stop, port allocation, entrypoint/path/env validation, env allowlist, PID start-time guard, log rotation, zombie handling, retention prune.
- `backend/internal/worker/worker_test.go` — static dan native sukses + cleanup, missing artifact, health failure (proses kandidat dihentikan), non-static rejection, switch failure clear/revert, post-switch verification revert/clear.
- `backend/internal/traffic/traffic_test.go` — native upstream per domain, domain wajib untuk native, static site root, clear/remove domain.
- `backend/internal/api/rollback_test.go` — rollback static dan native sukses/gagal.
- `backend/internal/api/production_test.go` — domain delete, TLS sukses/gagal, releases/audit, SSE live + terminal close.
- `backend/internal/api/middleware_test.go` — rate limiter bounded/reset/eviction.
- `backend/cmd/arvedeploy-worker/main_test.go` — static `index.html`, native port requirement, health retry window.
- `backend/internal/acme/acme_test.go` — certbot args, hostname rejection, email requirement, expiry parsing.

## Langkah berikutnya

1. Jalankan e2e di host terisolasi: upload artifact `go-binary`, deploy, health check, nginx switch, verifikasi domain, lalu rollback.
2. Uji kegagalan: proses mati setelah start, nginx menolak config, port habis, state proses hilang, rollback saat proses lama mati.
3. Tambahkan systemd/cgroup/resource limit atau helper terpisah untuk runtime native; jangan menjalankan artifact sebagai root.
4. Tambahkan graceful shutdown/connection draining sebelum mengklaim zero-downtime.
5. Jalankan Postgres integration test + migration `003`.
