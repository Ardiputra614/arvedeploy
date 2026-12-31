# ARVEDEPLOY

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.22-00ADD8?style=for-the-badge&logo=go" />
  <img src="https://img.shields.io/badge/React-18-61DAFB?style=for-the-badge&logo=react" />
  <img src="https://img.shields.io/badge/TypeScript-5-3178C6?style=for-the-badge&logo=typescript" />
  <img src="https://img.shields.io/badge/PostgreSQL-16-4169E1?style=for-the-badge&logo=postgresql" />
  <img src="https://img.shields.io/badge/Nginx-009639?style=for-the-badge&logo=nginx" />
  <img src="https://img.shields.io/badge/License-MIT-green?style=for-the-badge" />
</p>

ARVEDEPLOY adalah panel deployment self-hosted untuk VPS, seperti Vercel versi ringan di server sendiri: banyak project dalam satu VPS, deploy otomatis setiap push ke GitHub, tanpa downtime, dengan rollback, domain dan HTTPS otomatis, environment variable terenkripsi, dan RBAC.

---

## ✅ Yang Didukung

| Jenis project | Cara jalan | Catatan |
|---|---|---|
| React / Vite (static) | Disajikan langsung oleh Nginx | Output `dist` (bisa diubah) |
| Go | Binary di unit systemd terisolasi | `build_target` bila main package bukan di root |
| Next.js (SSR) | Node.js di unit terisolasi | Wajib `output: 'standalone'` |
| Laravel | FrankenPHP (PHP 8) | Composer, Vite, `migrate`, scheduler, queue worker otomatis |
| WordPress | FrankenPHP (PHP 8) | Repo lengkap atau hanya `wp-content`; inti WordPress diunduh dan diverifikasi |

- **Zero-downtime untuk semua jenis.** Go, Next.js, Laravel, dan WordPress: release baru dinyalakan di port baru, health check, traffic dipindah, release lama dihentikan setelah request berjalan selesai. Static: link release diganti atomik.
- **Toolchain otomatis.** Go, Node.js, dan PHP (FrankenPHP + Composer) dipasang saat pertama dibutuhkan, versi tetap dan diverifikasi checksum. Tiap proyek bisa memakai versi Go/Node/PHP sendiri (dari `go.mod`, `.nvmrc`, `package.json`, atau Pengaturan build), diunduh dan dicek checksum resmi saat dibutuhkan. MariaDB dipasang hanya bila kamu memilihnya di menu Toolchain. Terlihat di tab **Toolchain** atau `arvedeploy toolchain`.
- **Database per project, bila dipilih.** MariaDB (variabel `DB_*`) atau PostgreSQL (variabel `DATABASE_URL`), dipilih saat membuat proyek atau di Environment → **Database project**. Tiap proyek punya user database sendiri yang tidak bisa membuka database proyek lain.
- **Menu Database (pemilik server).** Melihat database yang dipakai tiap proyek, di server ini maupun di luar (mis. Aiven), beserta ukuran dan status koneksinya. Hanya membaca.
- **Kelola PostgreSQL per proyek (pemilik server).** Cadangkan, pulihkan, ganti password, dan pindahkan database dari layanan luar (mis. Aiven) ke server ini. Lihat [Kelola PostgreSQL](#kelola-postgresql).
- Docker dan runtime lain belum didukung.

---

## 🖥 Kebutuhan Server

- Ubuntu Server 22.04 / 24.04 LTS 64-bit (x86_64 atau arm64).
- Minimal **1 vCPU / 2 GB RAM / 40 GB SSD**. Aktifkan swap bila membangun Next.js atau Laravel di RAM 2 GB.
- Akses root/sudo dan internet.
- PostgreSQL dan Nginx boleh sudah ada; konfigurasi aplikasi lain tidak dihapus.

Port: panel di port sendiri (acak, dicetak saat instalasi), `80`/`443` untuk domain aplikasi, `8080` API (hanya lokal), `30000–39999` proses aplikasi (diblokir dari luar oleh firewall ARVEDEPLOY).

---

## 🚀 Instalasi

```bash
git clone https://github.com/Ardiputra614/arvedeploy.git
cd arvedeploy
sudo ./scripts/install.sh
```

Atau satu baris:

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/arvedeploy/main/scripts/install.sh | sudo bash
```

Installer menanyakan **email** dan **password** owner (Enter = password dibuat otomatis), lalu memasang Nginx, PostgreSQL, layanan ARVEDEPLOY, firewall port aplikasi, dan perintah `arvedeploy`. Di akhir terminal menampilkan:

```
==================================================================
 ARVEDEPLOY is ready
==================================================================
Panel    : http://103.10.20.30:24817/k3m9x2qa
Domain   : http://panel.domainmu.com:24817/k3m9x2qa
Email    : kamu@email.com
Password : ********
------------------------------------------------------------------
Show the address again : arvedeploy info
Reset the password     : arvedeploy password
Connect GitHub         : arvedeploy connect github
All commands           : arvedeploy help
==================================================================
```

Catat password itu: setelah akun dibuat, password tidak disimpan lagi di server. Kalau lupa: `arvedeploy password`.

### Opsi installer

| Opsi | Default | Keterangan |
|---|---|---|
| `--admin-email EMAIL` | ditanyakan | Wajib di instalasi pertama non-interaktif |
| `--admin-password PASS` | ditanyakan / dibuat | Minimal 12 karakter |
| `--panel-port PORT\|random\|classic` | `random` (instalasi baru) | Port panel; `classic` = panel di port 80 |
| `--domain HOSTNAME` | — | Domain panel (opsional). Dengan `--acme-email`, panel langsung memakai HTTPS |
| `--acme-email EMAIL` | — | Email Let's Encrypt untuk HTTPS (bisa diisi nanti di Pengaturan > HTTPS) |
| `--ssl auto\|manual\|off` | `auto` | Mode TLS |
| `--access both\|domain\|ip` | `both` | Mode akses panel |
| `--skip-toolchain` | mati | Jangan unduh Go/Node saat instalasi |
| `--non-interactive` | mati | Tanpa pertanyaan |
| `--yes` | mati | Lewati konfirmasi |
| `--dry-run` | mati | Hanya cek, tanpa mengubah server |

Detail installer: [docs/INSTALL.md](docs/INSTALL.md).

---

## 🔐 Alamat Panel (seperti aaPanel)

Panel berjalan di **port sendiri dengan kode masuk acak**, misalnya `http://IP:24817/k3m9x2qa`.

- Buka alamat lengkap itu sekali per browser. Tanpa kode, panel menjawab 404 seolah tidak ada.
- Port 80 hanya melayani domain aplikasi; IP tanpa domain tidak menampilkan apa pun.
- Webhook GitHub tetap diterima tanpa kode masuk (diverifikasi lewat signature).
- Izinkan port panel di firewall cloud/security group. Bila `ufw` aktif, installer membukanya otomatis.

```bash
arvedeploy info                  # tampilkan alamat panel lagi
arvedeploy panel port 8888       # pindah ke port 8888 (atau: random)
arvedeploy panel reset-entry     # kode masuk baru; link lama tidak berlaku
arvedeploy panel classic         # panel di port 80 tanpa kode masuk
arvedeploy panel tunnel DOMAIN   # panel hanya lewat Cloudflare Tunnel dan Access
```

### Panel lewat HTTPS

Tanpa HTTPS, password dan isi terminal lewat jaringan tanpa enkripsi. Arahkan sebuah subdomain (A record, tanpa proxy) ke IP server, lalu:

```bash
arvedeploy panel https panel.domainmu.com   # sertifikat Let's Encrypt, panel pindah ke https
arvedeploy password                         # ganti password yang pernah lewat http
```

Port panel tetap sama dan hanya menerima HTTPS; alamat `http://` lama dialihkan otomatis. Webhook GitHub lama tetap diterima. Kembali ke http: `arvedeploy panel https off`.

### Panel lewat Cloudflare Tunnel dan Access

Panel tidak punya port yang terbuka sama sekali; yang bisa membukanya hanya akun yang lolos Cloudflare Access.

```bash
arvedeploy panel tunnel panel.domainmu.com
```

Perintah ini meminta satu token Cloudflare, lalu membuat sendiri login Access, alamat di tunnel, dan DNS-nya. Yang akan dibuat ditampilkan dulu dan baru dikerjakan setelah kamu menjawab `y`. Alamat, aplikasi, dan DNS lain tidak diubah. Port lama baru ditutup setelah kamu berhasil login lewat alamat baru, dan `arvedeploy update` tidak membukanya lagi. Webhook GitHub App ikut dipindahkan. Perintahnya aman dijalankan ulang.

`cloudflared` harus sudah berjalan di server yang sama memakai token (tunnel yang dikelola dari Zero Trust). Untuk tunnel yang diatur lewat `config.yml`, atau bila token dilewati dengan Enter, perintah ini menampilkan isian yang harus dibuat sendiri.

Izin token, sudah terisi lewat tautan yang ditampilkan perintahnya:

| Bagian | Izin | |
|---|---|---|
| Account | Cloudflare Tunnel | Edit |
| Account | Access: Apps and Policies | Edit |
| Zone | Zone | Read |
| Zone | DNS | Edit |

Token diketik tersembunyi, tidak disimpan, dan boleh dihapus setelah selesai. Isi **TTL** dengan hari ini sampai besok supaya mati sendiri.

Mundur, misalnya saat Cloudflare bermasalah (lewat SSH): `arvedeploy panel tunnel off`. Panel langsung kembali ke alamat lama; menghapus isian Cloudflare-nya memakai token lagi dan boleh dilewati.

Layanan lain di server ini bisa memakai cara yang sama:

```bash
arvedeploy cloudflare add link.domainmu.com 889   # halaman login di depan port lokal 889
arvedeploy cloudflare                             # yang dibuat lewat perintah ini
arvedeploy cloudflare remove link.domainmu.com    # hapus hanya yang dibuat sendiri
```

### Login dua langkah

**Pengaturan → Login dua langkah** membuat login dengan password juga meminta kode 6 angka dari aplikasi autentikator. Kehilangan aplikasinya: `arvedeploy 2fa-off` di server. Akun yang masuk lewat GitHub memakai two-factor authentication GitHub.

---

## ⌨️ Perintah `arvedeploy`

Semua pengelolaan server lewat satu perintah (otomatis memakai `sudo`):

```bash
arvedeploy help                      # daftar perintah
arvedeploy info                      # alamat panel, domain, email owner
arvedeploy password                  # reset password owner (Enter = dibuat otomatis)
arvedeploy status                    # status layanan, health check, versi
arvedeploy health                    # periksa tiap bagian dan tiap website, tanpa mengubah apa pun
arvedeploy logs api -f               # log live: api | worker | nginx | install
arvedeploy connect github            # hubungkan GitHub App (login GitHub, repo, auto deploy)
arvedeploy disconnect github
arvedeploy 2fa-off                   # matikan login dua langkah (autentikator hilang)
arvedeploy panel https panel.domainmu.com   # panel hanya lewat HTTPS (atau: off)
arvedeploy panel port 8888           # atau: random | classic | reset-entry
arvedeploy panel tunnel panel.domainmu.com  # panel di balik Cloudflare Access (atau: off)
arvedeploy cloudflare add link.domainmu.com 889   # layanan lokal lain di balik login Cloudflare
arvedeploy loopback                  # port lokal yang boleh dipakai aplikasi (allow | deny PORT)
arvedeploy domain apps sslip         # alamat otomatis <project>.<IP>.sslip.io
arvedeploy domain apps apps.domainmu.com
arvedeploy toolchain                 # Go, Node.js, PHP, MariaDB
arvedeploy toolchain install php
arvedeploy backup                    # backup terenkripsi
arvedeploy backup setup              # backup harian otomatis ke Google Drive
arvedeploy backup status             # apakah cadangan aman?
arvedeploy restore FILE
arvedeploy update                    # pasang versi terbaru dari GitHub
```

---

## 🐙 Menghubungkan GitHub

Paling mudah: login panel, buka **Settings → Hubungkan GitHub**, klik **Create GitHub App** di GitHub, lalu pilih repository. App ID, private key, dan secret disimpan otomatis; tidak perlu terminal. Lihat [docs/GITHUB_APP.md](docs/GITHUB_APP.md).

Alternatif lewat terminal:

```bash
arvedeploy connect github
```

Wizard menampilkan isian untuk membuat GitHub App di `github.com/settings/apps/new` (URL webhook, webhook secret, permission, Device Flow), lalu menanyakan App ID, slug, file private key `.pem`, Client ID/secret, dan username GitHub yang boleh login. Setelah itu:

1. Pasang app ke repository: `https://github.com/apps/<slug>/installations/new`.
2. Login panel dengan tombol **Masuk dengan GitHub** (redirect biasa, juga di panel `http://IP:PORT`).
3. Buat project dari repository. Setiap push ke branch project akan build dan deploy otomatis (bisa dimatikan per project, lihat **Deploy otomatis** di bawah).

Non-interaktif: `arvedeploy connect github --app-id 123 --slug nama-app --key /root/app.pem --client-id Iv1.xxx --client-secret xxx --allow usernamekamu`. Panduan lengkap: [docs/GITHUB_APP.md](docs/GITHUB_APP.md).

---

## 🚢 Deploy Project

1. **Project baru** → pilih repository dan branch. Framework **terdeteksi otomatis** (Laravel, WordPress, Next.js, Vite/React/Vue, CRA, Astro, Go) dan folder output, package Go, serta health check langsung diisi; tinggal ubah bila perlu.
2. **Environment**: isi variabel (terenkripsi AES-256-GCM). **Ambil dari .env.example** mengisi daftar nama variabel dari repo (root atau folder backend) — tinggal isi nilainya; alamat seperti `127.0.0.1:8090` otomatis jadi `127.0.0.1:${PORT}`. **Tempel .env** untuk memasukkan banyak variabel sekaligus. **Database project** (Go, Next.js, Laravel, WordPress): pilih MariaDB atau PostgreSQL lalu **Buat database**; `DATABASE_URL` yang sudah kamu isi sendiri tidak ditimpa.
3. **Domain**: tambahkan domain sendiri (HTTPS otomatis), atau aktifkan alamat otomatis dengan `arvedeploy domain apps sslip` tanpa membeli domain.
4. Push ke GitHub → build → health check → traffic pindah tanpa downtime. Progres deploy (tahap, pemicu, commit) muncul langsung di daftar project dan halaman project tanpa refresh, dan log build bisa dipantau secara real-time.
5. **Rollback** ke release sebelumnya kapan saja dari dashboard.
6. **Restart / Stop / Jalankan** aplikasi dari halaman project (Next.js, Go, Laravel, WordPress). Restart memuat ulang Environment; aplikasi berhenti beberapa detik. Deploy ulang tetap tanpa downtime.
7. **Maintenance** dari halaman project: pengunjung semua domain project itu melihat halaman pemeliharaan (HTTP 503 dengan `Retry-After`), sementara aplikasi tetap jalan dan deploy tetap bisa dilakukan. **Matikan maintenance** mengembalikan situs tanpa deploy ulang. Project lain tidak terpengaruh.
   - **Callback pembayaran/webhook tetap diteruskan** ke aplikasi: URL yang punya bagian path `webhook`, `webhooks`, `callback`, atau `notify` (mis. `/api/tripay/notify`, `/api/v1/webhooks/midtrans`). URL lain (termasuk callback berbentuk query seperti `?wc-api=` di WooCommerce) ikut mendapat halaman pemeliharaan.
   - Callback hanya terproses bila aplikasi jalan; bila di-**Stop**, gateway menerima error dan mengulang sesuai aturannya sendiri.
   - Halaman ini bergambar (ilustrasi SVG di dalam halaman, tanpa file luar), ikut mode terang/gelap, nyaman di HP, dan memuat ulang sendiri setiap menit. Klien API yang mengirim `Accept: application/json` mendapat JSON singkat.
   - **Halaman "sebentar lagi kembali" otomatis**: bila aplikasi Next.js, Go, Laravel, atau WordPress tidak bisa dihubungi Nginx (sedang di-Stop, restart, crash, atau belum siap), pengunjung melihat halaman bergambar yang sama gayanya dengan HTTP 503 + `Retry-After: 30`, bukan error 502/504 bawaan Nginx. Halaman mencoba lagi sendiri setiap 20 detik dan tidak di-cache (`Cache-Control: no-store`). Error yang dikirim aplikasi sendiri (mis. 500 atau JSON error dari API) **tidak** diganti, jadi pesan error API tetap sampai ke klien. Situs statis tidak terpengaruh. Path `/__arvedeploy/` dipakai Nginx untuk halaman ini.
   - Setelah `sudo arvedeploy update`, halaman otomatis ini aktif per project pada **deploy berikutnya** (atau saat maintenance dinyalakan/dimatikan), karena saat itulah konfigurasi Nginx project ditulis ulang.
8. **Deploy otomatis** (centang di halaman project, khusus owner dan admin): bawaannya menyala. Bila dimatikan, push ke branch project tidak men-deploy apa pun; klik **Deploy ulang** untuk men-deploy commit terbaru branch itu. Deploy yang sudah antre atau berjalan tidak dibatalkan, dan project lain yang memakai repo yang sama tidak terpengaruh.
9. **Tempat build** (kartu di Ringkasan project): bawaannya **Server ini**. Pilih **GitHub** supaya GitHub Actions yang build dan server hanya menerima hasilnya. Klik **Pasang di GitHub**, lalu **Commit changes**; build pertama langsung jalan. Panel harus sudah HTTPS. Di mode ini tombol **Deploy ulang** diganti **Build di GitHub** (klik **Run workflow** di sana). Repo privat memakai jatah menit GitHub Actions. Detail: [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#13-build-di-github).
9. Tab **File**: kelola data permanen aplikasi (upload WordPress, `storage/` Laravel, SQLite) — lihat, unggah, edit teks, unduh, ganti nama, hapus (maks. 50 MB per file). Kode aplikasi tetap lewat Git.

Ringkas per jenis:

- **React/Vite**: `npm ci` / `npm install` lalu `npm run build`; output `dist` wajib berisi `index.html`.
- **Go**: `go build -trimpath` pada package Go (default `.`), Go 1.27. Module boleh di subfolder (monorepo, mis. `./backend/cmd/server`). Opsional **Frontend** (mis. `frontend/dist`): `npm run build` di `frontend/` lalu hasilnya ikut sebagai folder `public/` di samping aplikasi. Aplikasi yang tidak membaca `PORT` bisa diberi `NAMA_VAR=127.0.0.1:${PORT}` di Environment.
- **Next.js**: `next build` dengan `output: 'standalone'`; server dijalankan di `127.0.0.1`.
- **Laravel**: `composer install --no-dev`, build Vite bila ada `package.json`, `php artisan migrate --force` sebelum traffic dipindah; scheduler (satu per project) dan queue worker berjalan otomatis; `storage/`, SQLite, dan `APP_KEY` disimpan permanen di luar release.
- **WordPress**: `wp-config.php` dibuat dari Environment; upload media permanen di luar release; instal/update plugin dari wp-admin dimatikan (lewat Git); WP-Cron dijalankan tiap menit.

Upload artifact manual (tar.gz) tetap tersedia untuk build di CI luar. Detail: [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) dan [docs/GITHUB_APP.md](docs/GITHUB_APP.md).

---

## ☁️ Di belakang Cloudflare

Cloudflare dipasang **di depan** server, bukan di dalam ARVEDEPLOY. Installer memasang `/etc/nginx/conf.d/arvedeploy-cloudflare.conf`: untuk koneksi yang datang dari [rentang IP Cloudflare](https://www.cloudflare.com/ips/), Nginx mengambil IP pengunjung dari `CF-Connecting-IP`, sehingga aplikasi, log, dan pembatasan login panel melihat IP asli. Koneksi dari alamat lain tidak berubah, jadi domain tanpa Cloudflare tidak terpengaruh. Server yang sudah terpasang cukup `arvedeploy update`; semua domain langsung ikut tanpa deploy ulang.

1. Tambahkan domain ke Cloudflare, lalu ganti nameserver di tempat beli domain.
2. **DNS**: A record ke IP server, **DNS only** (awan abu-abu) dulu.
3. Tambahkan domain ke project di ARVEDEPLOY dan tunggu sertifikat Let's Encrypt terbit.
4. **SSL/TLS**: pilih **Full (strict)**. Jangan **Flexible**: Cloudflare akan menghubungi server lewat HTTP, dialihkan ke HTTPS, lalu berputar tanpa henti.
5. Ubah record menjadi **Proxied** (awan oranye).
6. Biarkan **Always Use HTTPS** mati (server sudah mengalihkan sendiri), supaya pengecekan Let's Encrypt lewat HTTP tetap sampai.
7. Bila memakai **Under Attack**, **Bot Fight Mode**, atau aturan WAF yang memberi challenge, kecualikan `/.well-known/acme-challenge/` (perpanjangan SSL) dan path callback/webhook pembayaran; robot tidak bisa menjawab challenge.

Catatan:

- Aplikasi membaca IP pengunjung dari `X-Real-IP` (atau `X-Forwarded-For` dengan `127.0.0.1` sebagai proxy tepercaya). Jangan percaya `CF-Connecting-IP` langsung di aplikasi: pengunjung yang tidak lewat Cloudflare bisa mengisinya sendiri.
- Panel dengan port acak tidak bisa di-proxy Cloudflare; biarkan domain panel **DNS only**.
- Daftar IP disimpan di `deploy/nginx/cloudflare-realip.conf` dan diperbarui lewat `arvedeploy update`.
- Bila `nginx -t` gagal dengan file ini (mis. server sudah punya `real_ip_header` sendiri), installer tidak memasangnya dan menulis peringatan di log.

---

## 🛡 Isolasi dan Keamanan

- Panel tersembunyi di balik port dan kode masuk acak; password owner tidak disimpan sebagai teks setelah instalasi.
- Setiap aplikasi berjalan sebagai **`DynamicUser`** di unit systemd sendiri dengan `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `PrivateDevices`, `RestrictSUIDSGID`, tanpa capability, dibatasi `MemoryMax=512M`, `CPUQuota=80%`, `TasksMax=256`.
- Release read-only. Data aplikasi di `/var/lib/arvedeploy/apps/<project>` (berbagi antar release lewat ACL grup project).
- Port aplikasi `30000–39999` hanya bisa diakses lewat Nginx (firewall nftables `arvedeploy-firewall`).
- Aplikasi, build, dan terminal tidak bisa membuka API panel, SSH, atau aplikasi project lain lewat `localhost`; yang terbuka hanya DNS, Nginx, PostgreSQL, MariaDB, Redis, dan port miliknya sendiri. Butuh layanan lokal lain (mis. Meilisearch)? `arvedeploy loopback allow 7700`.
- Layanan panel tidak bisa menulis konfigurasi Nginx. Helper root menyusunnya dari nilai yang sudah diperiksa.
- Login aplikasi bisa dijaga ArveGuard: konfigurasi tiap aplikasi (bukan situs statis) memuat `/etc/nginx/arveguard.d/DOMAIN/*.conf`, folder yang hanya bisa ditulis root. Tanpa folder itu tidak ada yang berubah.
- Login dibatasi per IP dan per akun, dengan login dua langkah opsional.
- Build berjalan di sandbox systemd terpisah sebagai user sementara per build (`MemoryMax=1G`, `CPUQuota=200%`, batas waktu 20 menit), dengan perintah tetap per jenis project.
- Deploy, rollback, dan restart memakai lock per project, sehingga tidak saling menimpa konfigurasi Nginx.
- Unduhan toolchain dan inti WordPress diverifikasi checksum.
- Secret (env var, token GitHub, password database) dienkripsi dan tidak ditulis ke log.
- Tab **Terminal** di halaman proyek hanya untuk owner server. Shell-nya berjalan sebagai user aplikasi proyek itu dengan sandbox yang sama (tanpa root/sudo), tutup otomatis setelah 10 menit diam, 30 menit, atau saat logout, dan setiap sesi masuk audit log.
- **Hapus proyek** hanya untuk owner server, dengan mengetik nama proyek, dan tidak bisa saat deploy berjalan. Data aplikasi dan database proyek hanya dihapus bila opsi terpisahnya dicentang; sertifikat HTTPS tidak dihapus; audit log tetap disimpan.

Detail: [docs/SECURITY.md](docs/SECURITY.md).

### Bila satu bagian rusak

| Yang rusak | Yang ikut berhenti |
|---|---|
| Satu aplikasi crash, macet, atau boros memori/CPU | Hanya website itu |
| Setelan Nginx atau sertifikat satu website | Hanya website itu |
| Panel, worker, atau database panel | Panel dan deploy; semua website tetap jalan |
| Update ARVEDEPLOY gagal | Tidak ada; versi sebelumnya dipasang lagi |
| Server reboot | Semua, sampai menyala lagi; aplikasi menyala sendiri |

`arvedeploy health` menunjukkan bagian mana yang bermasalah. Yang tetap dipakai bersama di satu server: mesinnya, jaringannya, Nginx, dan database lokal. Detail: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

---

## 🔧 Operasional

### Status dan log

```bash
arvedeploy status
arvedeploy health
arvedeploy logs api -f
arvedeploy logs worker -f
systemctl list-units 'arvedeploy-app-*'      # proses aplikasi
```

Log aplikasi juga ada di `/var/lib/arvedeploy/releases/<project>/logs/`.

### Melihat database

Menu **Database** menghubungi tiap database dengan user dan password yang ada di
Environment proyeknya, lalu menampilkan ukuran dan statusnya. Database di luar
server dikenali dari alamatnya. Perubahan di Environment baru dipakai aplikasi
setelah deploy atau Restart. Halaman ini tidak membackup database; untuk itu
lihat bagian di bawah (database di server lain tidak ikut).

### Kelola PostgreSQL

Di **Environment → Kelola PostgreSQL** (khusus pemilik server) sebuah proyek:

- **Cadangkan sekarang**: `pg_dump` database yang dipakai aplikasi. Disimpan 7
  cadangan terbaru per proyek di `/var/lib/arvedeploy/db-backups`, bisa
  diunduh atau dihapus.
- **Pulihkan**: hanya database di server ini, dari cadangan yang dibuat di
  sini. Aplikasi dihentikan sebentar, isi sekarang dicadangkan dulu, lalu
  `pg_restore` berjalan dalam satu transaksi (gagal = tidak ada yang berubah).
  Tabel yang dibuat setelah cadangan itu tidak dihapus.
- **Ganti password**: password acak baru, variabel Environment diperbarui,
  aplikasi dijalankan ulang.
- **Pindahkan ke server ini**: untuk proyek yang memakai database luar.
  Aplikasi dihentikan, data disalin, jumlah baris tiap tabel dicocokkan,
  Environment diarahkan ke database lokal, lalu aplikasi dijalankan dan dicek.
  Kalau ada yang gagal, aplikasi tetap memakai database lama. Database lama
  hanya dibaca, jadi tetap bisa dipakai lewat **Kembali ke database lama**
  (data yang masuk sesudah pindah tidak ikut kembali).

Kalau database luar memakai PostgreSQL yang lebih baru dari server ini, pasang
dulu **PostgreSQL client 18** dari menu Toolchain
(`sudo arvedeploy toolchain install pgclient`); yang dipasang hanya program
klien dari apt.postgresql.org, server PostgreSQL tidak diubah. Aplikasi yang
hanya membaca `DB_DSN` atau `DB_*` ikut dialihkan, karena yang diubah adalah
variabel yang sebelumnya menunjuk database luar.

### Backup dan restore

```bash
arvedeploy backup                     # menanyakan passphrase (min 12 karakter)
arvedeploy restore /var/backups/arvedeploy/arvedeploy-backup-<waktu>.tar.gz.enc
```

Backup mencakup database ARVEDEPLOY, konfigurasi, data aplikasi (upload, storage, SQLite), serta database MariaDB dan PostgreSQL project yang ada di server ini. Simpan salinannya di luar server. Detail: [docs/BACKUP_RESTORE.md](docs/BACKUP_RESTORE.md).

#### Backup harian ke Google Drive

```bash
sudo arvedeploy backup setup    # sekali: pasang, cadangkan, dan uji pulih
sudo arvedeploy backup status   # AMAN atau PERHATIAN, dengan alasannya
sudo arvedeploy backup now      # cadangkan dan unggah sekarang
sudo arvedeploy backup verify   # uji pulih sekarang
sudo arvedeploy backup off      # matikan
```

`setup` hanya bertanya kata sandi cadangan (tekan Enter supaya dibuatkan), lalu
Client ID dan Client secret Google sekali saja. **Simpan kata sandi itu di luar
server**: tanpa itu file di Drive tidak bisa dibuka.

Tiap hari sekitar pukul 03.20 WIB satu arsip terenkripsi diunggah ke folder
**ARVEDEPLOY Backup** (disimpan 30 hari, minimal 7 file). Isinya semua yang
dicakup `arvedeploy backup` **ditambah database PostgreSQL luar** yang
alamatnya ada di Environment project (Supabase, Aiven, dan sejenisnya; di
Supabase hanya schema `public`). Alamat dan kata sandinya dibaca dari
Environment yang terenkripsi, tidak perlu diisi lagi.

Seminggu sekali cadangan diuji: semua database PostgreSQL di dalamnya
dipulihkan ke database sementara di server ini, jumlah tabel dan barisnya
dibandingkan, lalu database sementaranya dihapus. Database asli tidak disentuh.
Bila cadangan gagal, tidak lengkap, lebih tua dari 26 jam, atau uji pulih
gagal, pemilik melihat peringatan di panel.

Tidak ikut: gambar di R2/Cloudinary, ARVE Agent, ArveGuard, pengaturan
Nginx/Cloudflared, database lokal yang bukan milik project, dan database
MariaDB di server lain. ARVEDEPLOY hanya bisa melihat file Drive yang
dibuatnya sendiri (izin `drive.file`).

### Update ARVEDEPLOY

```bash
arvedeploy update
```

Data, project, dan aplikasi yang berjalan tidak tersentuh; hanya panel/API yang restart sebentar. Server yang dipasang sebelum perintah `arvedeploy` ada: lihat [docs/UPGRADE.md](docs/UPGRADE.md).

### Uninstall

```bash
arvedeploy uninstall                 # hapus layanan; data dipertahankan
arvedeploy uninstall --purge-data    # hapus juga data, database arvedeploy, dan toolchain
# dari folder repo juga bisa: sudo ./scripts/uninstall.sh [--purge-data]
```

---

## ⚠️ Batasan

- Migration Laravel berjalan saat release lama masih melayani dan tidak di-rollback otomatis; buat migration yang kompatibel ke belakang.
- `php artisan storage:link` belum didukung (release read-only).
- Source build hanya dari `github.com`; pnpm/yarn, submodule, Git LFS, private Go module, dan Docker belum didukung.
- Build berjalan di server yang sama dengan aplikasi; sandbox membatasi dampaknya, tetapi bukan isolasi setingkat VM.
- Satu instance ARVEDEPLOY per server.
- Di panel HTTP (tanpa domain/SSL), password dan login GitHub lewat koneksi tidak terenkripsi; untuk produksi jalankan `arvedeploy panel https DOMAIN`.

---

## 📚 Dokumentasi

| Dokumen | Isi |
|---|---|
| [INSTALLATION.md](INSTALLATION.md) | Langkah instalasi dan verifikasi |
| [docs/INSTALL.md](docs/INSTALL.md) | Detail installer, opsi, preflight, uninstall |
| [docs/UPGRADE.md](docs/UPGRADE.md) | Update dan rollback ARVEDEPLOY |
| [docs/GITHUB_APP.md](docs/GITHUB_APP.md) | GitHub App, login, auto deploy, Next.js, Laravel, WordPress, database, toolchain |
| [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) | Deploy aplikasi, domain, env, rollback |
| [docs/BACKUP_RESTORE.md](docs/BACKUP_RESTORE.md) | Backup terenkripsi dan restore |
| [docs/SECURITY.md](docs/SECURITY.md) | Model keamanan dan hardening |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Arsitektur dan alur data |
| [docs/SPEC.md](docs/SPEC.md) | API dan skema database |
| [CHANGELOG.md](CHANGELOG.md) | Riwayat perubahan |

---

## 📄 Lisensi

MIT License — lihat [LICENSE](LICENSE).
