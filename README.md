# ARVEDEPLOY

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.22-00ADD8?style=for-the-badge&logo=go" />
  <img src="https://img.shields.io/badge/React-18-61DAFB?style=for-the-badge&logo=react" />
  <img src="https://img.shields.io/badge/TypeScript-5-3178C6?style=for-the-badge&logo=typescript" />
  <img src="https://img.shields.io/badge/PostgreSQL-16-4169E1?style=for-the-badge&logo=postgresql" />
  <img src="https://img.shields.io/badge/Nginx-009639?style=for-the-badge&logo=nginx" />
  <img src="https://img.shields.io/badge/License-MIT-green?style=for-the-badge" />
</p>

ARVEDEPLOY adalah control plane deployment self-hosted untuk VPS kecil hingga menengah. Jalankan aplikasi Anda seperti Vercel, tetapi di server sendiri — dengan Nginx, PostgreSQL, RBAC, enkripsi environment variable, TLS otomatis, dan rollback.

Dokumen ini untuk **operator yang menjalankan ARVEDEPLOY di produksi**. Instruksi pengembangan tidak dicakup di sini.

---

## ✅ Yang Didukung

| Runtime | Status | Keterangan |
|---|---|---|
| React/Vite static | Didukung | Build artifact statis, disajikan Nginx |
| Go binary (native) | Didukung | Dijalankan sebagai systemd unit terisolasi |
| Next.js (server/SSR) | Didukung | `output: 'standalone'`, Node.js di unit terisolasi |
| Laravel (PHP) | Didukung | FrankenPHP; migrate, scheduler, queue worker, Vite otomatis |
| WordPress (PHP) | Didukung | Repo lengkap atau hanya `wp-content`; inti diunduh dan diverifikasi |
| Docker, runtime lain | Tidak didukung | Ditolak eksplisit oleh backend |

Toolchain (Go, Node.js, PHP, MariaDB) dipasang otomatis saat dibutuhkan dan terlihat di tab **Toolchain**. Project Laravel/WordPress bisa mendapat database MariaDB sendiri dengan satu klik. Panduan lengkap: [`docs/GITHUB_APP.md`](docs/GITHUB_APP.md).

Dua alur deployment tersedia: **build langsung dari repository GitHub** dan **upload artifact** (tar.gz tervalidasi). Build dari source berjalan di sandbox systemd terpisah sebagai user `arvedeploy-apps`, bukan sebagai worker atau root.

---

## 🖥 Kebutuhan Server

- Ubuntu Server LTS 64-bit (x86_64 atau arm64).
- Minimal **1 vCPU / 2 GB RAM / 40 GB SSD**.
- Akses root/sudo dan koneksi internet.
- PostgreSQL dan Nginx boleh sudah berjalan; installer tidak menghapus konfigurasi aplikasi lain.
- Untuk TLS otomatis: DNS A/AAAA domain sudah mengarah ke IP server dan port 80 terbuka.

Port yang dipakai: `80`/`443` (Nginx), `8080` (API, loopback), `30000–39999` (aplikasi native, loopback).

---

## 🚀 Instalasi Satu Command

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/ARVEDEPLOY/main/scripts/install.sh \
  | sudo bash -s -- \
      --domain panel.example.com \
      --admin-email you@example.com \
      --acme-email you@example.com
```

Installer akan:

1. Memeriksa OS, arsitektur, disk, port 8080, dan konflik domain/Nginx.
2. Memasang Nginx, PostgreSQL, certbot, serta toolchain Go/Node untuk source build.
3. Membuat role dan database **terpisah** untuk ARVEDEPLOY.
4. Menjalankan migrasi skema.
5. Build backend dan dashboard bila binary belum tersedia.
6. Memasang systemd unit API/worker, helper runtime, dan helper build terbatas.
7. Menulis konfigurasi Nginx khusus `arvedeploy.conf` tanpa menghapus default site atau vhost lain.
8. Menerbitkan TLS otomatis bila `--acme-email` diisi.
9. Me-restart hanya service milik ARVEDEPLOY.

Toolchain Go 1.22.12 / Node.js 20.18.1 disediakan untuk source build: installer memakai versi sistem yang memenuhi syarat, atau mengunduh toolchain terpin ke `/opt/arvedeploy-toolchain` dengan verifikasi SHA-256. Toolchain sistem yang dipakai aplikasi lain tidak diubah. Build memakai `GOTOOLCHAIN=local`, jadi versi yang lebih baru harus dipasang eksplisit.

Untuk VPS offline atau deployment yang hanya mengunggah artifact (build di CI eksternal), tambahkan `--skip-toolchain`. Installer tidak mengunduh Go/Node; deployment artifact tetap berjalan, tetapi source build akan gagal sampai toolchain dipasang manual.

### Cek dulu tanpa mengubah server

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/ARVEDEPLOY/main/scripts/install.sh \
  | bash -s -- --dry-run --domain panel.example.com
```

`--dry-run` menampilkan status Nginx/PostgreSQL, port terpakai, instalasi lama, dan rencana perubahan, lalu keluar tanpa menyentuh host.

### Opsi installer

| Opsi | Default | Keterangan |
|---|---|---|
| `--domain HOSTNAME` | — | Domain dashboard |
| `--admin-email EMAIL` | — | Wajib saat instalasi pertama |
| `--admin-password PASS` | dibuat otomatis | Minimal 12 karakter |
| `--acme-email EMAIL` | — | Mengaktifkan TLS otomatis |
| `--access both\|domain\|ip` | `both` | Mode akses dashboard |
| `--ssl auto\|manual\|off` | `auto` | Mode TLS |
| `--release-version VER` | `0.1.0` | Versi yang dipasang |
| `--non-interactive` | mati | Tanpa prompt |
| `--yes` | mati | Konfirmasi non-destruktif |
| `--dry-run` | mati | Preflight saja |
| `--skip-toolchain` | mati | Jangan unduh Go/Node; pakai toolchain yang ada atau artifact-only |

Source dapat diarahkan lewat `ARVEDEPLOY_REPO_URL` dan `ARVEDEPLOY_INSTALL_REF`.

---

## ⌨️ Perintah `arve`

Semua pengelolaan server lewat satu perintah (otomatis memakai `sudo`):

```bash
arve help                      # daftar perintah
arve info                      # alamat panel, domain, email owner
arve password                  # reset password owner (Enter = dibuat otomatis)
arve status                    # status layanan, health, versi
arve logs api -f               # log API live (api | worker | nginx | install)
arve connect github            # wizard GitHub App: login GitHub, akses repo, auto deploy
arve disconnect github
arve panel port 8888           # panel di port lain (atau: random | classic | reset-entry)
arve domain apps sslip         # alamat otomatis <project>.<IP>.sslip.io (atau domain sendiri / off)
arve toolchain                 # Go, Node.js, PHP, MariaDB
arve toolchain install php
arve backup                    # backup terenkripsi
arve restore FILE
arve update                    # pasang versi terbaru dari GitHub
```

`arve connect github` menampilkan isian yang perlu dimasukkan saat membuat GitHub App (URL webhook, secret, permission), lalu menanyakan App ID, slug, file private key `.pem`, Client ID/secret, dan username GitHub yang boleh login. Semua bisa juga lewat opsi: `arve connect github --app-id 123 --slug nama-app --key /root/app.pem --client-id Iv1.xxx --client-secret xxx --allow usernamekamu`. Kalau panel belum memakai HTTPS, login GitHub memakai kode perangkat (github.com/login/device).

## 🔐 Setelah Instalasi

### Alamat panel (seperti aaPanel)

Instalasi baru menaruh panel di **port sendiri dengan jalur masuk acak**, dan alamatnya dicetak di akhir instalasi:

```
Panel:  http://103.10.20.30:24817/k3m9x2qa
```

- Buka alamat lengkap itu sekali per browser. Tanpa jalur masuk, panel menjawab 404 seolah tidak ada.
- Port 80 hanya melayani domain aplikasi; IP tanpa domain tidak menampilkan apa pun.
- Webhook GitHub tetap jalan tanpa jalur masuk (diverifikasi lewat signature).
- Izinkan port panel di firewall cloud/security group. Bila `ufw` aktif, installer membukanya otomatis.

Perintah:

```bash
sudo arvedeploy-panel info            # tampilkan alamat panel
sudo arvedeploy-panel enable 8888     # pindah ke port tertentu (atau tanpa angka: acak)
sudo arvedeploy-panel reset-entry     # jalur masuk baru; link lama tidak berlaku
sudo arvedeploy-panel disable         # mode lama: panel di port 80
```

Saat install bisa langsung memilih: `--panel-port 8888`, `--panel-port random`, atau `--panel-port classic`. Instalasi lama yang di-upgrade tetap di port 80 sampai kamu menjalankan `arvedeploy-panel enable`. Setelah pindah port, perbarui URL webhook/callback di GitHub App ke alamat baru (`http://IP:PORT`).


1. Buka `https://panel.example.com`.
2. Login dengan akun owner yang dibuat installer. Ganti password setelah login pertama.
3. Hubungkan GitHub (khusus owner): **Settings → GitHub**, tempel Personal Access Token dengan scope `repo` (atau token GitHub App installation). Token diverifikasi, dienkripsi AES-256-GCM dengan master key, dan tidak pernah ditampilkan kembali.
4. Buat **Project**, lalu **Environment** (mis. `production`).
5. Isi `repo_full_name`, branch, dan runtime (`react-static` atau `go-binary`). Untuk static isi `output_dir` bila output bukan `dist`; untuk Go isi `build_target` bila main package bukan root (mis. `cmd/api`).
6. Tambahkan environment variable (terenkripsi AES-256-GCM).
7. Deploy: commit branch akan di-checkout dan di-build, atau upload artifact manual. Pantau health check dan log build/deploy real-time.
8. Rollback tersedia dari dashboard bila release baru gagal.

Password owner yang dibuat otomatis hanya ditampilkan sekali di terminal installer dan tidak ditulis ke log. Token GitHub juga tidak pernah ditulis ke log atau response API.

### Deploy dari source

- Webhook `push` pada branch project selalu memicu build ulang dari commit tersebut; artifact staging lama tidak dipakai.
- Deploy manual tanpa `commit_sha` akan me-resolve head branch lewat `git ls-remote`.
- `react-static`: `npm ci` (atau `npm install` bila tanpa lockfile) lalu `npm run build`; output diambil dari `output_dir` (default `dist`) dan wajib berisi `index.html`.
- `go-binary`: `go build -trimpath -buildvcs=false` pada `build_target` (default `.`); binary dijalankan sebagai `app`.
- Hanya `github.com` yang didukung. Submodule, Git LFS, pnpm/yarn, dan private Go module belum didukung.
- Upload artifact manual tetap tersedia untuk build yang dilakukan di CI eksternal.

---

## 🛡 Isolasi dan Keamanan

- Setiap aplikasi native berjalan sebagai **`DynamicUser`** (UID transient per aplikasi) dengan **group per project** `arvedeploy-app-<key>`. Tidak ada lagi user/group bersama antar aplikasi.
- Setiap aplikasi dijalankan sebagai transient systemd unit dengan:
  - `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`;
  - `ProtectKernelTunables`, `ProtectKernelModules`, `ProtectControlGroups`;
  - `CapabilityBoundingSet=`, `RestrictNamespaces`, `PrivateDevices`, `PrivateIPC`;
  - `MemoryMax=256M`, `CPUQuota=80%`, `TasksMax=64`;
  - `Restart=on-failure` dan `RestartSec=3`.
- Release code bersifat **read-only** (`ReadOnlyPaths`). Writable state dan cache berada di `/var/lib/arvedeploy/apps/<key>` dan `/var/cache/arvedeploy/apps/<key>` (owner `root:<group project>`, mode `0770`), terpisah dari release.
- Satu aplikasi tidak dapat membaca release project lain: release `0750`/`0640`, hanya group project-nya yang dapat masuk. Aset static bersifat publik karena disajikan Nginx.
- Environment aplikasi ditulis ke file mode `0600` di luar release; aplikasi tidak dapat membaca kredensial control plane (`/etc/arvedeploy/arvedeploy.env`, DSN, master key, webhook secret).
- Helper privileged `arvedeploy-runtime` hanya menerima unit dan path tervalidasi di bawah `/var/lib/arvedeploy/releases`.
- Worker hanya menulis site Nginx di `/etc/nginx/arvedeploy.d`; tidak ada akses tulis ke seluruh `/etc/nginx` atau `/etc/letsencrypt`. Certbot menulis sertifikat sebagai root lewat wrapper terbatas.
- Helper privileged `arvedeploy-build` melakukan checkout dan build sebagai `arvedeploy-apps` dalam transient systemd unit dengan `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `ReadWritePaths` hanya workspace, `MemoryMax=1G`, `CPUQuota=200%`, `TasksMax=256`, dan `RuntimeMaxSec=1200`. Perintah build bersifat tetap per preset, bukan shell bebas.
- Token GitHub disimpan terenkripsi dan diteruskan ke git lewat environment config, bukan argumen proses; file token mode `0600` dihapus setelah checkout dan tidak pernah dilog.
- Certbot dijalankan lewat wrapper allowlist: hanya `certonly --webroot` untuk domain/email valid; opsi config, hook, plugin, path alternatif, dan wildcard ditolak.
- Installer tidak menghapus site Nginx lain, tidak mengubah konfigurasi PostgreSQL global, dan menolak konflik domain/port.
- Secret tidak ditulis ke log installer maupun log aplikasi.

---

## 🔧 Operasional

### Status dan log service

```bash
sudo systemctl status arvedeploy-api arvedeploy-worker
sudo journalctl -u arvedeploy-api -f
sudo journalctl -u arvedeploy-worker -f
```

### Aplikasi native

```bash
systemctl list-units 'arvedeploy-app-*'
sudo journalctl -u 'arvedeploy-app-<project>-<release>' -f
```

Log aplikasi juga tersedia di `/var/lib/arvedeploy/releases/<project>/logs/`.

### Backup terenkripsi

```bash
sudo ARVEDEPLOY_BACKUP_PASSPHRASE='passphrase-kuat' bash scripts/backup.sh
```

Backup mencakup metadata PostgreSQL, `/etc/arvedeploy`, dan daftar release aktif. Retensi default 7 hari; lokasi dapat diubah lewat `ARVEDEPLOY_BACKUP_DIR`.

### Restore

```bash
sudo ARVEDEPLOY_BACKUP_PASSPHRASE='passphrase-kuat' \
  bash scripts/restore.sh /var/backups/arvedeploy/arvedeploy-backup-<timestamp>.tar.gz.enc
```

Restore menghentikan API/worker sementara, memulihkan database dan konfigurasi, lalu menyalakan kembali service.

### Upgrade

Jalankan ulang command installer yang sama. Installer idempotent, mem-backup konfigurasi ARVEDEPLOY sebelum menimpa, dan tidak menyentuh data atau site aplikasi lain.

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/ARVEDEPLOY/main/scripts/install.sh \
  | sudo bash -s -- --domain panel.example.com
```

### Uninstall

```bash
# Service dan binary dihapus; database, release, dan backup dipertahankan
sudo bash scripts/uninstall.sh

# Hapus seluruh data (butuh konfirmasi ketik DELETE_ALL_DATA)
sudo bash scripts/uninstall.sh --purge-data
```

Uninstall menghentikan hanya unit `arvedeploy-*`; aplikasi dan service lain tidak disentuh.

---

## ⚠️ Batasan Produksi

- **Bukan zero-downtime universal.** Aplikasi yang butuh migrasi database atau startup lama harus ditangani di level aplikasi.
- Hanya `react-static` dan `go-binary` yang didukung. Runtime lain ditolak.
- Source build hanya mendukung `github.com` dengan perintah npm/go tetap; monorepo, submodule, Git LFS, pnpm/yarn, private Go module, dan Docker belum didukung.
- Build berjalan di host yang sama dengan control plane. Sandbox systemd dan cgroup membatasi dampak, tetapi build masih memakai user bersama `arvedeploy-apps`; worker memproses job secara serial dan workspace di-`chown` ke worker setelah build. Ini bukan isolasi sekuat VM/per-build untuk kode yang tidak dipercaya.
- Queue job belum memiliki batas jumlah `pending` eksplisit; `ARVEDEPLOY_BUILD_CONCURRENCY` saat ini bersifat informatif, bukan gate (worker serial).
- Worker mungkin tidak dapat membaca expiry sertifikat di `/etc/letsencrypt/live` (biasanya `0700 root`); status expiry dapat gagal (fail-closed).
- Satu instance ARVEDEPLOY per server; rate limiter masih in-memory.
- PostgreSQL wajib di produksi; mode in-memory hanya untuk development.
- Jalur host nyata (systemd/cgroup, sudo boundary, checkout/build GitHub asli, certbot, installer di host bersih, reboot) belum diuji end-to-end. Uji staging wajib sebelum produksi.
- PostgreSQL integration test sudah dijalankan terhadap PostgreSQL 14 sementara; host E2E dan benchmark 1 vCPU/2 GB belum.
- Selalu uji deployment dan rollback di environment staging sebelum produksi.

---

## 📚 Dokumentasi

| Dokumen | Isi |
|---|---|
| [INSTALLATION.md](INSTALLATION.md) | Panduan instalasi operasional dan verifikasi |
| [INSTALL.md](docs/INSTALL.md) | Desain installer, opsi, preflight, uninstall |
| [UPGRADE.md](docs/UPGRADE.md) | Upgrade, verifikasi, dan rollback control plane |
| [GITHUB_APP.md](docs/GITHUB_APP.md) | Login GitHub, GitHub App, auto deploy, URL otomatis, zero-downtime |
| [BACKUP_RESTORE.md](docs/BACKUP_RESTORE.md) | Backup terenkripsi, restore, dan recovery |
| [DEPLOYMENT.md](docs/DEPLOYMENT.md) | Deploy aplikasi, domain, env, rollback |
| [ARCHITECTURE.md](docs/ARCHITECTURE.md) | Arsitektur, data flow, model keamanan |
| [SECURITY.md](docs/SECURITY.md) | Threat model dan hardening |
| [SPEC.md](docs/SPEC.md) | Spesifikasi API dan skema database |
| [ROADMAP.md](docs/ROADMAP.md) | Rencana fitur |

---

## 📄 Lisensi

MIT License — lihat [LICENSE](LICENSE).

---

<p align="center">
  Dibangun untuk operator yang ingin kontrol penuh atas deployment di VPS sendiri.
</p>
