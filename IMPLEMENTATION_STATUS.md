# ARVEDEPLOY Implementation Status

Tanggal: 2026-12-08


## Update 2026-12-10 — Perintah `arvedeploy`, panel port, login di akhir instalasi

- Perintah `arvedeploy` (help, info, password, status, logs, connect/disconnect github, panel, domain apps, toolchain, backup, restore, update, version).
- Panel di port sendiri dengan kode masuk acak (instalasi baru); `--panel-port`.
- Installer menanyakan password owner, menampilkan alamat/email/password di akhir, dan menghapus password bootstrap dari file env.
- Pengujian: perintah dan reset password diuji lokal (termasuk PostgreSQL sungguhan). Full E2E belum dijalankan untuk perubahan ini karena GitHub Actions tidak aktif di repository saat ini.

## Update 2026-12-09 (malam) — Laravel, WordPress, toolchain, MariaDB, backup data aplikasi (branch `feature/laravel`, `feature/wordpress`)

- **Toolchain otomatis**: Go, Node.js, PHP (FrankenPHP 1.13.1 + Composer 2.11.3, checksum dari API GitHub/getcomposer.org) dan MariaDB (paket Ubuntu). Dipasang saat build membutuhkannya; tab Toolchain di dashboard.
- **Laravel**: composer + Vite di sandbox, migrate sebelum switch, satu scheduler per project, queue worker, storage/SQLite/APP_KEY persisten. Full E2E hijau: redeploy di bawah beban 0 request gagal.
- **WordPress**: repo lengkap atau hanya `wp-content` (inti terbaru diunduh, tiap file diverifikasi ke api.wordpress.org), wp-config dari env, upload persisten, WP-Cron dari launcher.
- **MariaDB per project**: tombol di Environment; database + user acak, kredensial terenkripsi sebagai `DB_*`.
- **Backup** kini mencakup state aplikasi dan database MariaDB project.
- Bug ditemukan E2E: constraint preset di PostgreSQL, `frankenphp php-cli` salah membaca opsi `-d` (Composer), state aplikasi tidak bisa ditulis release berikutnya (DynamicUser berbeda), log build kehilangan bagian akhir, SHA-1 arsip WordPress 7.2 tidak cocok (diganti verifikasi per file).

## Update 2026-12-09 (sore) — Next.js server, lock trafik, firewall port app (branch `feature/nextjs`)

- **Next.js server (`nextjs-node`)** didukung: `npm ci --include=dev`, `next build` dengan `output: 'standalone'`, dirakit di dalam sandbox build, launcher tetap `start` yang bind ke `127.0.0.1`. Deploy tanpa downtime, rollback, dan restart setelah reboot sama seperti Go. Full E2E: SSR per request, redeploy v2 di bawah beban tanpa request gagal.
- Bug ditemukan oleh Full E2E dan diperbaiki:
  1. `cp -R` meneruskan bit setgid direktori sumber ke `mkdir`; `RestrictSUIDSGID` menolaknya (EPERM), sehingga perakitan Next.js gagal.
  2. Race rollback vs restart worker: worker mengarahkan Nginx kembali ke release lama setelah rollback menghentikannya (upstream refused). Diperbaiki dengan lock per project (advisory lock PostgreSQL, pool koneksi terpisah) di deploy, rollback, restart, dan re-apply domain/TLS. Ada test regresi.
- **Port app hanya lewat Nginx**: `arvedeploy-firewall.service` (nftables, tabel `inet arvedeploy`) menolak koneksi masuk ke 30000-39999 kecuali loopback. Diuji di Full E2E dari network namespace terpisah.

## Update 2026-12-09 — Full E2E di host sungguhan (CI)

Job CI baru `Full E2E` menginstal ARVEDEPLOY dengan `scripts/install.sh` di Ubuntu 24.04 (systemd, Nginx, PostgreSQL sungguhan), lalu menjalankan alur produk lengkap:

- webhook push bertanda tangan (dan penolakan tanda tangan salah) → satu push men-deploy project Go dan static dari GitHub sungguhan (branch `e2e-fixture`);
- traffic lewat Nginx dengan domain otomatis `<slug>.<apps domain>`;
- deploy ulang v1 → v2 di bawah beban terus-menerus: **630 request, 0 gagal**;
- simulasi reboot (unit aplikasi dihentikan) → worker menyalakan ulang dan traffic pulih;
- rollback ke v1, batas antrean per project (202, 202, 202, 429), backup + verify, `nginx -t`.

Bug produksi yang ditemukan dan diperbaiki oleh test ini (semuanya membuat deploy gagal di server sungguhan):

1. Installer tidak menyalakan PostgreSQL/Nginx yang sudah terpasang tapi berhenti.
2. Installer gagal `nginx -t` karena situs default bawaan Ubuntu memakai `default_server`.
3. Migration dijalankan sebagai `postgres`, sehingga API (role `arvedeploy`) gagal start: "permission denied for table users". Instalasi lama diperbaiki kepemilikannya otomatis.
4. Git checkout ditolak "dubious ownership" (exit 128) karena git berjalan sebagai root di workspace milik worker.
5. Binary Go kehilangan bit executable di langkah izin akhir helper build.
6. `nginx -t`, `groupadd`, dan certbot gagal karena mewarisi `ProtectSystem=strict` unit worker/API lewat sudo; worker tidak pernah bisa memindahkan traffic.
7. `/var/cache/arvedeploy` tidak dibuat dan tidak bisa ditulis, sehingga aplikasi native tidak bisa start.
8. Aplikasi native tidak bisa masuk ke folder release-nya (`<project>/releases` tidak bisa dilewati).
9. Situs static mengembalikan error karena Nginx tidak bisa melewati `<project>/releases`.
10. (dari perubahan sebelumnya) folder cache Go tidak bisa ditulis oleh user build dinamis.

Belum tercakup: penerbitan sertifikat Let's Encrypt sungguhan (butuh DNS publik), GitHub App dengan GitHub sungguhan, reboot mesin yang sesungguhnya (disimulasikan dengan menghentikan unit dan restart worker), dan benchmark 1 vCPU/2 GB.

## Update 2026-12-08 — GitHub login, GitHub App, auto deploy (branch `feature/vercel-lite`)

Selesai dan teruji (unit + API + PostgreSQL integration, CI hijau):

- **Login dengan GitHub**: device flow (`github.com/login/device`) dan redirect OAuth. Akun dicocokkan dengan ID numerik GitHub; akun baru hanya untuk `ARVEDEPLOY_GITHUB_ALLOWED_LOGINS` (peran owner). State OAuth sekali pakai, terikat ke browser lewat cookie (anti login-CSRF). Device code dienkripsi at rest dan tidak pernah dikirim ke browser.
- **GitHub App**: install/setup (state terikat user), sync, unlink, event `installation.deleted`. Repo dan branch dibaca dengan installation token berumur pendek (di-cache sampai 5 menit sebelum kedaluwarsa). Build clone memakai installation token milik project.
- **Auto deploy multi-project**: webhook `POST /api/v1/webhooks/github` men-deploy semua project dengan repo+branch yang sama, dedup delivery per project, dan menandai deployment lama yang masih antre sebagai `SUPERSEDED`.
- **Zero-downtime native**: versi lama tetap hidup selama `ARVEDEPLOY_DRAIN_TIMEOUT` (default 10s) setelah Nginx dipindah; rollback juga di-drain.
- **Reboot recovery (P0 baru ditemukan)**: unit `systemd-run` bersifat transient sehingga aplikasi Go mati setelah reboot. Worker kini menyalakan ulang release aktif saat start dan setiap 2 menit, lalu menerapkan ulang Nginx.
- **HTTPS otomatis**: setelah deploy sukses, domain `pending` diterbitkan sertifikatnya bila `ARVEDEPLOY_SSL_MODE=auto`; kegagalan tidak menggagalkan deploy.
- **URL otomatis**: `ARVEDEPLOY_APPS_DOMAIN` memberi setiap project `<slug>.<apps domain>`.
- **Dashboard**: login GitHub, import repository ala Vercel, kartu project dengan URL/status/commit terbaru, refresh otomatis saat build berjalan, log per deployment, tombol HTTPS/hapus domain, pengaturan GitHub App.
- **Bug lama diperbaiki**: setelah refresh halaman, semua aksi dashboard gagal "invalid csrf token" karena token CSRF hanya di memori. `/api/v1/me` kini mengembalikan token CSRF sesi.
- Migration `005_github_app.sql` (idempotent).

Belum diverifikasi (butuh host nyata):

- Alur GitHub App end-to-end dengan GitHub sungguhan (hanya diuji dengan server GitHub palsu).
- Drain/zero-downtime dan reboot recovery di host systemd dengan traffic nyata.
- Penerbitan sertifikat otomatis oleh worker di host (sudoers sudah mengizinkan wrapper certbot untuk user `arvedeploy`).

Panduan setup: `docs/GITHUB_APP.md`.

## Current Phase

Final security hardening (P0/P1) selesai di tingkat implementasi dan unit/integration test. **Host E2E dan benchmark belum dijalankan.** Status: staging-ready dengan syarat, belum production-ready.

## Completed

### Security foundation
- Config production fail-closed: `ARVEDEPLOY_ENV`, master key 64 hex, DSN, webhook secret, runtime mode aman.
- Bootstrap admin hanya via env; tidak ada default credential.
- RBAC server-side dan project scoping.
- Session server-side (PostgreSQL), token hash, CSRF.
- Enkripsi env var dan token GitHub (AES-256-GCM).
- Webhook signature atas raw body + idempotensi delivery ID.
- Audit log tanpa secret.

### Per-application isolation (P0)
- `DynamicUser=yes` + group per project `arvedeploy-app-<key>`.
- Release `ReadOnlyPaths`; state/cache per project `0770` di luar release.
- Parent release traversable tetapi tidak listable.
- Static release disiapkan agar dapat dibaca Nginx (`0755`/`0644`), native release privat.
- Unit test positif/negatif untuk argumen helper dan unit systemd.

### Immutable release (P0)
- Materialisasi atomik via temp dir + rename.
- `current` symlink atomik untuk static.
- Tidak ada `ReadWritePaths=<release>`.
- Retention tidak menghapus release aktif/rollback.

### Nginx/Certbot privilege (P0)
- Worker hanya menulis `/etc/nginx/arvedeploy.d`.
- Include snippet `/etc/nginx/conf.d/arvedeploy-sites.conf`.
- Site marker `Managed by ARVEDEPLOY`.
- Certbot wrapper allowlist; certbot menulis sebagai root.
- `nginx -t` sebelum reload; rollback config.

### PostgreSQL (P0)
- Migration 001–004 dari kosong dan upgrade.
- Integration test: tenant scoping, session, GitHub connection, job lease/recovery, atomic active release, database failure.
- FK nullable disimpan `NULL`; SELECT `COALESCE`.
- Recovery lease selalu commit.
- Migration 004 mencatat versi 4.

### Deployment engine
- `react-static` dan `go-binary` didukung (source build + artifact upload).
- Preset lain ditolak eksplisit di API create project dan validator manifest
  (`RuntimePreset.Supported()`), bukan baru saat deploy.
- Upload artifact membatasi total body (`MaxBytesReader`), manifest 64 KiB,
  memori multipart 8 MiB, dan membersihkan temp file.
- Checkout commit SHA, validasi HEAD, build sandbox, manifest + SHA-256, validasi artifact, health check, traffic switch, rollback.
- Build gagal tidak merusak release aktif.
- Job queue durable dengan lease dan recovery.

### Installer/uninstaller
- `--dry-run`, `--skip-toolchain`, idempotent, backup config.
- Tidak menghapus default site/vhost lain.
- Sudoers divalidasi `visudo -cf`.
- Uninstaller aman: hanya konfigurasi ARVEDEPLOY; data/DB dipertahankan kecuali `--purge-data`.

### CI
- Build/test Go, vet, gofmt, shell syntax, installer dry-run, dashboard tsc/build.
- Job `postgres-integration` dengan PostgreSQL 16.

## Partial / known gaps

- **Host E2E**: sebagian otomatis di CI (job `Host E2E`): helper build dan runtime dijalankan dengan systemd sungguhan dan isolasinya dibuktikan; backup/restore diuji dengan PostgreSQL sungguhan. Nginx reload, certbot, dan reboot belum.
- **Benchmark**: belum dijalankan pada 1 vCPU/2 GB.
- **Zero-downtime**: belum dibuktikan dengan traffic nyata.
- **Build isolation**: selesai (2026-12-09). Build berjalan sebagai DynamicUser (UID unik per project, bukan `arvedeploy-apps`), workspace lain, release, state aplikasi, dan `/etc/arvedeploy` disembunyikan, dan proses lain tidak terlihat. Dibuktikan di CI.
- **Queue bound**: selesai (2026-12-09). `ARVEDEPLOY_MAX_QUEUED_JOBS` (default 20) dan `ARVEDEPLOY_MAX_QUEUED_PER_PROJECT` (default 3); trigger manual mendapat 429, push webhook mendapat 503 (bisa di-redeliver dari GitHub).
- **`BuildConcurrency`/`ApplyConcurrency`**: belum menjadi gate; hanya dilaporkan.
- **Cert expiry**: worker mungkin tidak dapat membaca `/etc/letsencrypt/live` (`0700 root`).
- **Static assets**: world-readable karena disajikan Nginx (bukan secret).
- **Backup/restore**: selesai (2026-12-09). Diuji end-to-end di CI; ada mode `--verify`, restore database atomik, dan layanan selalu dinyalakan kembali.
- **GitHub App**: selesai (2026-12-08), lihat `docs/GITHUB_APP.md`; belum diuji dengan GitHub sungguhan.

## Not implemented / unsupported

- Preset `go-container`, `go-react-embedded`.
- Terminal sandbox.
- GitHub App private key/webhook App otomatis.
- Submodule, Git LFS, pnpm/yarn, private Go module.
- Zero-downtime universal.
- Multi-instance control plane (rate limiter in-memory).
- Per-build OS identity isolation.

## Verification snapshot

- `go test ./...` ✅
- `go vet ./...` ✅
- `go build ./...` ✅
- `gofmt` ✅
- `tsc --noEmit` ✅
- `npm run build` ✅
- Shell syntax ✅
- Installer dry-run (default + skip-toolchain) ✅
- PostgreSQL 14 integration (7 test) ✅
- Host E2E ❌
- Benchmark ❌
