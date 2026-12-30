# Application Deployment Workflow

## 1. Model build
ARVEDEPLOY mendukung tiga alur:

1. **Build dari source GitHub** (default bila project punya `repo_full_name`).
   Worker me-resolve commit, menjalankan checkout dan build di sandbox systemd,
   lalu memvalidasi serta mematerialisasi output sebagai artifact immutable.
2. **Upload artifact** dari CI eksternal. VPS hanya menerima tar.gz yang sudah
   tervalidasi; source tidak dieksekusi untuk alur ini.

3. **Build di GitHub** (dipilih per project, lihat bagian 13). GitHub Actions
   membangun tiap push dan mengirim hasilnya otomatis; server tidak build.

Semuanya berakhir pada kontrak artifact yang sama: manifest, SHA-256, validasi
path, materialisasi release immutable, health check, lalu traffic switch.

## 2. Alur source deploy
1. Webhook `push` terverifikasi untuk repository dan branch project yang
   **Deploy otomatis**-nya menyala, atau operator memicu deploy manual.
2. Jika `commit_sha` kosong, worker me-resolve head branch dengan
   `git ls-remote`.
3. `arvedeploy-build checkout` mengambil **commit SHA penuh** (shallow fetch),
   memverifikasi `HEAD` sama dengan SHA yang diminta.
4. Toolchain yang dibutuhkan dipasang bila belum ada (`arvedeploy-toolchain
   ensure`), lalu build dijalankan dengan perintah tetap sesuai preset sebagai
   `DynamicUser` sementara di transient systemd unit.
5. Output divalidasi (tidak ada symlink/device node, batas ukuran dan jumlah
   file), dipaketkan menjadi `artifact.tar.gz` + `manifest.json`, lalu
   ditempatkan di staging `<releases>/<project>/staging/<sha>`.
6. Worker mematerialisasi staging ke release immutable, menjalankan health
   check, dan mengalihkan traffic. Jika gagal, release aktif sebelumnya tetap
   melayani traffic.

Webhook selalu membangun ulang dari source. Artifact staging lama tidak dipakai
ulang untuk deployment webhook. Deploy manual boleh memakai artifact upload.

## 3. Preset build
### React static (`react-static`)
- `npm ci` bila `package-lock.json` ada, selain itu `npm install`.
- `npm run build`.
- Output diambil dari `output_dir` (default `dist`) dan wajib punya
  `index.html`.
- Nginx menyajikan release aktif.

### Go binary (`go-binary`)
- `go build -trimpath -buildvcs=false` pada `build_target` (default `.`).
- Binary hasil build dijalankan sebagai entrypoint `app`.
- Berjalan sebagai transient systemd unit dengan `DynamicUser=yes` dan group per
  project `arvedeploy-app-<key>`, sandbox dan cgroup limit; tidak boleh
  membutuhkan root. Release bersifat read-only; state/cache per project berada
  di luar release.

### Next.js (`nextjs-node`)
- Wajib `output: 'standalone'` di `next.config.js`.
- `npm ci --include=dev` (atau `npm install`), lalu `npm run build`.
- `.next/standalone`, `.next/static`, dan `public` dirakit di sandbox; launcher
  `start` menjalankan `node server.js` di `127.0.0.1:$PORT`.
- Health check default `/`.

### Laravel (`laravel`)
- PHP (FrankenPHP + Composer) dipasang otomatis.
- `composer install --no-dev --optimize-autoloader`; bila ada `package.json`,
  `npm ci`/`npm install` lalu `npm run build` (Vite).
- Launcher: `storage/`, cache bootstrap per release, SQLite, dan `APP_KEY` di
  `/var/lib/arvedeploy/apps/<key>/laravel`; `php artisan migrate --force` dan
  `optimize` sebelum listen; satu `schedule:work` per project (flock); queue
  worker kecuali `QUEUE_CONNECTION=sync`; FrankenPHP di `127.0.0.1:$PORT`.
- Pengaturan: `ARV_LARAVEL_MIGRATE`, `ARV_LARAVEL_SCHEDULER`,
  `ARV_LARAVEL_QUEUE`, `ARV_LARAVEL_OPTIMIZE` (`0` untuk mematikan).
- Health check yang disarankan `/up`.

### WordPress (`wordpress`)
- Repo berisi WordPress lengkap, atau hanya `wp-content`: inti versi stabil
  terbaru diunduh dari wordpress.org dan setiap file diverifikasi ke checksum
  api.wordpress.org.
- `wp-config.php` dibuat dari env (`DB_*`, `WP_*`) bila repo tidak punya;
  salt dibuat sekali per project; `DISALLOW_FILE_MODS` aktif.
- Upload di `/var/lib/arvedeploy/apps/<key>/wordpress/uploads`, disajikan
  sebagai file biasa. WP-Cron dijalankan launcher tiap menit (`ARV_WP_CRON=0`
  untuk mematikan).
- Health check default `/arvedeploy-health.php`.

### Docker dan Go + React embedded
Belum didukung; backend menolak preset ini.

## 4. Sandbox build
`arvedeploy-build` dipanggil worker lewat sudo dengan allowlist argumen.
Helper memvalidasi URL `https://github.com/<owner>/<repo>.git`, branch, SHA,
workspace di bawah `/var/lib/arvedeploy/builds`, output dir, dan build target.

Build berjalan sebagai `DynamicUser` sementara (UID baru per build) dengan:

- `NoNewPrivileges=yes`, `ProtectSystem=strict`, `ProtectHome=yes`,
  `PrivateTmp=yes`;
- `ProtectKernelTunables`, `ProtectKernelModules`, `ProtectControlGroups`,
  `RestrictSUIDSGID`;
- `ReadWritePaths` hanya workspace build;
- `MemoryMax=1G`, `MemorySwapMax=0`, `CPUQuota=200%`, `TasksMax=256`,
  `RuntimeMaxSec=1200`.

Toolchain tersedia di `/opt/arvedeploy-toolchain` (Go, Node.js, PHP) atau
versi sistem yang memenuhi syarat; yang belum ada dipasang otomatis dengan
verifikasi checksum. Workspace build dihapus setelah selesai.

## 5. Kredensial GitHub
Cara yang disarankan adalah **GitHub App** (`arvedeploy connect github`, lihat
[GITHUB_APP.md](GITHUB_APP.md)): akses repository memakai installation token
berumur pendek yang dibuat saat dibutuhkan, dan push memicu deploy lewat
webhook app.

Alternatif lama: owner menempelkan token GitHub di **Settings → GitHub**. Token
diverifikasi, dienkripsi AES-256-GCM, hanya didekripsi saat checkout/resolve,
dan tidak pernah dikembalikan API atau ditulis ke log.

## 6. Artifact intake manual
- Autentikasi request dan ikat artifact ke project/commit.
- Terapkan batas ukuran, timeout, rate limit, dan kuota disk.
- Verifikasi digest sebelum ekstraksi.
- Tolak path traversal, absolute path, symlink keluar, hardlink, dan device
  node.
- Ekstrak sebagai user non-root ke staging.

## 7. Activation strategy
React static: buat release directory, validasi, update symlink atomik, reload
Nginx, smoke test, rollback symlink jika gagal.

Go, Next.js, Laravel, WordPress: jalankan release baru di port internal
baru, health check, arahkan Nginx ke port baru (reload graceful), lalu hentikan
release lama setelah `ARVEDEPLOY_DRAIN_TIMEOUT` (default 10 detik). Bila build,
start, atau health check gagal, traffic tetap di release lama. Deploy ditolak
lebih dulu bila disk atau RAM bebas tidak cukup untuk menjalankan release baru.

## 8. Health checks
Setiap project mendefinisikan path, expected status, timeout, interval, dan
jumlah percobaan. Check dilakukan dari VPS ke candidate sebelum traffic switch.
Setelah switch, lakukan smoke test melalui Nginx.

Bila log deploy berisi `open() "/run/nginx.pid" failed (30: Read-only file
system)`, server memakai versi lama yang gagal setelah Nginx di-restart.
Jalankan `sudo arvedeploy update`, lalu deploy ulang.

Worker mencoba health check sampai 30 kali dengan jeda 1 detik. Path `/` hanya
membuktikan aplikasi menjawab (status di bawah 500 dianggap lolos). Pilih path
yang ikut memeriksa database dan skema, supaya release yang butuh kolom baru
tidak diberi traffic: untuk aplikasi ARVES GO pakai `/readyz` (503 selama
database belum terhubung atau masih ada migrasi yang belum jalan) dan isi
`DB_MIGRATE_ON_START=true` di Environment, karena ARVEDEPLOY tidak punya
release command. Jangan pakai `/healthz`: path itu lolos walaupun database
atau skemanya belum siap.

Release lama dihentikan dengan SIGTERM setelah drain. Unit aplikasi memakai
`TimeoutStopSec=20s`: aplikasi yang tidak keluar dalam 20 detik dibunuh
dengan SIGKILL, jadi tidak tertinggal hidup setelah deploy. Log deploy
`stopping the previous process failed` berarti aplikasi tidak keluar setelah
SIGTERM; perbaiki aplikasinya.

## 9. Rollback
- Pilih release sukses sebelumnya.
- Pastikan artifact, env schema, dan runtime masih tersedia.
- Aktifkan kembali release dan health check.
- Catat alasan/aktor rollback.
- Jangan otomatis membalikkan migrasi database. Gunakan migration
  expand/contract, backup, dan prosedur restore terpisah.

## 10. Retention dan disk
- Simpan 2–3 release terakhir per project sebagai default awal.
- Jangan menghapus release aktif atau release yang sedang digunakan rollback.
- Rotate log dan batasi artifact cache.
- Berhenti menerima deployment baru jika free disk di bawah ambang aman.
- Backup penting disimpan di luar VPS.

## 11. Webhook
- Verifikasi signature GitHub atas raw body.
- Cocokkan repository dan branch persis.
- Proses delivery ID secara idempotent.
- Webhook hanya memicu pipeline; jangan menjalankan perintah shell dari payload.

## 12. Pengujian
Full E2E (`scripts/ci/full-e2e.sh`) memasang ARVEDEPLOY lewat `install.sh` di
Ubuntu 24.04, men-deploy Go, static, Next.js, Laravel, dan WordPress dari push
GitHub, lalu men-deploy ulang tiap jenis di bawah beban terus-menerus tanpa
request gagal, termasuk simulasi reboot, rollback, backup, firewall, dan panel.
Yang belum diuji otomatis: HTTPS Let's Encrypt sungguhan, GitHub App asli,
reboot mesin sungguhan, dan workflow build di runner GitHub sungguhan (skripnya
diuji lokal dengan token identitas tiruan).

## 13. Build di GitHub
Di **Ringkasan > Tempat build**, pilih **GitHub, server terima jadi**, klik
**Pasang di GitHub**, lalu **Commit changes**. Project lain dan project lama
tetap build di server sampai diganti sendiri. Kembali ke **Server ini** kapan
saja; hapus berkas workflow-nya supaya menit GitHub tidak terpakai.

### Alur
1. Push membuat deployment yang menunggu (`QUEUED`, tahap `github_build`).
   Bila berkas workflow belum ada di commit itu, deployment langsung gagal
   dengan petunjuknya. Commit dengan `[skip ci]` diabaikan, sama seperti GitHub.
2. Workflow `.github/workflows/arvedeploy-<slug>.yml` checkout commit itu dan
   meminta bahan build ke panel (`POST /api/v1/ci/{id}/start`): helper
   `arvedeploy-build` dan `arvedeploy-toolchain` milik server ini, pengaturan
   build, dan variabel build. Jadi hasilnya sama dengan build di server, dan
   mengubah pengaturan build tidak perlu mengubah workflow (kecuali branch).
3. Panel memilih versi Go/Node.js/PHP (`/plan`) dengan aturan yang sama.
4. Hasilnya dikirim (`/artifact`), dicek SHA-256, isi, dan kelengkapannya,
   lalu deployment masuk antrean biasa: health check dulu, baru pindah traffic.
5. Build gagal dilaporkan (`/failed`) bersama akhir log-nya. Bila tidak ada
   kabar dalam 45 menit, deployment ditandai gagal.

Push yang lebih baru membatalkan yang lebih lama. Deployment yang dihentikan
di panel tidak menerima hasil lagi, walau build di GitHub sempat selesai.

### Deploy manual dan Environment
Tombol **Build di GitHub** membuka halaman workflow; klik **Run workflow**.
Untuk sekadar menerapkan Environment runtime yang baru, pakai **Restart**.

Variabel yang ikut ke build: scope `build`, dan variabel runtime yang memang
publik menurut namanya (`NEXT_PUBLIC_`, `NUXT_PUBLIC_`, `PUBLIC_`,
`EXPO_PUBLIC_`, `VITE_`, `REACT_APP_`, `VUE_APP_`, `GATSBY_`). Variabel runtime
lain tidak pernah dikirim. Build di server tidak menerima variabel Environment;
di sana variabel publik tetap dari berkas seperti `.env.production` di repo.

### Batas
- Panel wajib HTTPS (`sudo arvedeploy panel https DOMAIN`) dan bisa dibuka dari
  internet.
- Bila panel lewat Cloudflare: kiriman maksimal 100 MB pada paket gratis, dan
  `/api/v1/ci/` harus dikecualikan dari Bot Fight Mode atau challenge lain.
- Runner mengikuti CPU server (amd64/arm64) dan Ubuntu 22.04/24.04.
- Repo privat memakai menit GitHub Actions akun pemilik repo.
