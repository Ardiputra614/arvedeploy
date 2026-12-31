# Login GitHub, GitHub App, dan Auto Deploy

Panduan ini menghubungkan ARVEDEPLOY dengan GitHub supaya:

- pengguna bisa **masuk dengan GitHub** (redirect biasa atau kode perangkat di `github.com/login/device`);
- daftar repository diambil lewat **GitHub App**, tanpa Personal Access Token;
- setiap **push ke branch project memicu deploy otomatis**, dan versi lama tetap melayani traffic sampai versi baru lolos health check.

## Cara cepat: tombol "Hubungkan GitHub" (disarankan)

Seperti Dokploy/Coolify, GitHub App dibuat dengan satu klik dari panel:

1. Login panel sebagai owner, buka **Settings → Hubungkan GitHub**. Centang **Buat di organisasi GitHub** bila app untuk organisasi.
2. GitHub membuka form app yang sudah terisi (Callback URL, Webhook URL, izin *Contents/Metadata: Read*, event *Push*). Klik **Create GitHub App**.
3. GitHub mengembalikan Anda ke panel. Server menyimpan App ID, slug, private key, Client ID/secret, dan webhook secret di `/etc/arvedeploy/` (lewat helper root `arvedeploy-github`), lalu API dan worker di-restart otomatis (beberapa detik).
4. Panel langsung membuka halaman instalasi: pilih repository yang boleh di-deploy.

Akun GitHub yang membuat app otomatis diizinkan **Masuk dengan GitHub**. Alamat yang dipakai GitHub adalah alamat panel saat tombol diklik (misalnya `http://IP:PORT`) atau `ARVEDEPLOY_PUBLIC_URL` bila diisi; jika port atau domain panel berubah, perbarui URL di pengaturan app di GitHub. Untuk mengganti app: `arvedeploy disconnect github`, lalu klik tombolnya lagi.

## Cara manual lewat terminal

```bash
arvedeploy connect github
```

Wizard menampilkan semua isian untuk membuat GitHub App (dengan URL panel Anda yang sudah terisi), lalu menanyakan App ID, slug, file private key `.pem`, Client ID/secret, dan username GitHub yang boleh login. Kunci disimpan di `/etc/arvedeploy/github-app.pem` (0640), pengaturan ditulis ke file env, layanan di-restart, dan status login GitHub dicek. Setelah itu langsung ke [bagian 3](#3-hubungkan-akun-atau-organisasi). Login dengan kode perangkat (`github.com/login/device`) hanya tersedia bila **Enable Device Flow** dicentang di pengaturan app.

Bagian 1–2 di bawah menjelaskan hal yang sama secara manual. Contoh memakai panel `https://panel.example.com`; ganti dengan alamat panel Anda (`arvedeploy info`). Panel HTTP (misalnya `http://IP:PORT`) juga bisa memakai login redirect biasa; isi Callback URL dengan alamat itu, misalnya `http://IP:PORT/api/v1/auth/github/callback`.

## 1. Buat GitHub App

Buka GitHub → **Settings → Developer settings → GitHub Apps → New GitHub App** (untuk organisasi: Organization settings → Developer settings).

| Kolom | Isi |
|---|---|
| GitHub App name | bebas, misalnya `arvedeploy-namaanda` |
| Homepage URL | `https://panel.example.com` |
| Callback URL | `https://panel.example.com/api/v1/auth/github/callback` |
| Request user authorization (OAuth) during installation | **jangan dicentang** (kalau dicentang, GitHub mematikan Setup URL) |
| Enable Device Flow | **centang** (untuk login dengan kode perangkat) |
| Setup URL | `https://panel.example.com/api/v1/github/app/setup` |
| Redirect on update | centang |
| Webhook → Active | centang |
| Webhook URL | `https://panel.example.com/api/v1/webhooks/github` |
| Webhook secret | nilai `ARVEDEPLOY_WEBHOOK_SECRET` dari `/etc/arvedeploy/arvedeploy.env` |

**Repository permissions:**

- Contents: **Read-only**
- Metadata: **Read-only** (wajib, otomatis)

Account permissions tidak diperlukan.

**Subscribe to events:** centang **Push**. Event `installation` selalu dikirim GitHub dan dipakai ARVEDEPLOY untuk memutus instalasi yang dihapus.

**Where can this GitHub App be installed?** Pilih *Only on this account* bila hanya dipakai sendiri. Pilih *Any account* bila ingin memasangnya di organisasi lain.

Setelah tersimpan, catat:

1. **App ID** dan **Client ID** (di halaman General).
2. **Slug** app: bagian terakhir URL publik `https://github.com/apps/<slug>`.
3. Klik **Generate a new client secret** dan simpan nilainya (hanya ditampilkan sekali).
4. Klik **Generate a private key**. File `.pem` akan terunduh.

## 2. Pasang kunci dan konfigurasi di server

Salin private key ke server. Jangan pernah di-commit ke Git atau dikirim lewat chat.

```bash
sudo install -m 0640 -o root -g arvedeploy github-app.private-key.pem /etc/arvedeploy/github-app.pem
```

Tambahkan ke `/etc/arvedeploy/arvedeploy.env` (baris contoh sudah ada sebagai komentar pada instalasi baru):

```bash
ARVEDEPLOY_PUBLIC_URL=https://panel.example.com
ARVEDEPLOY_GITHUB_APP_ID=123456
ARVEDEPLOY_GITHUB_APP_SLUG=arvedeploy-namaanda
ARVEDEPLOY_GITHUB_APP_PRIVATE_KEY_FILE=/etc/arvedeploy/github-app.pem
ARVEDEPLOY_GITHUB_CLIENT_ID=Iv23liXXXXXXXXXXXX
ARVEDEPLOY_GITHUB_CLIENT_SECRET=xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
# Username GitHub yang boleh membuat akun lewat login GitHub (dipisah koma).
# Akun baru mendapat peran owner. Akun lain ditolak.
# Tulis username:ID; ID ada di https://api.github.com/users/<username>.
# "arvedeploy connect github" dan "arvedeploy update" mengisi ID-nya otomatis.
ARVEDEPLOY_GITHUB_ALLOWED_LOGINS=username-github-anda:12345678
```

Catatan:

- `ARVEDEPLOY_GITHUB_APP_ID`, `_SLUG`, dan `_PRIVATE_KEY_FILE` harus diisi bersamaan. Server menolak start bila hanya sebagian yang diisi.
- Tanpa `ARVEDEPLOY_GITHUB_CLIENT_SECRET`, hanya login kode perangkat yang aktif.
- `ARVEDEPLOY_PUBLIC_URL` adalah alamat panel tanpa kode masuk (`https://panel.example.com` atau `http://IP:PORT`) dan harus sama persis dengan awal Callback URL. Boleh dikosongkan bila `ARVEDEPLOY_CANONICAL_DOMAIN` sudah benar (default `https://<canonical domain>`).
- Akun dicocokkan dengan **ID numerik GitHub**, bukan username atau email. Mengganti username GitHub tidak memutus akses, dan email tidak pernah dipakai untuk menggabungkan akun.

- Setelah `arvedeploy panel https DOMAIN`, login dan webhook dengan alamat `http://` lama tetap jalan. Supaya semuanya lewat https, ganti Homepage, Callback, Setup, dan Webhook URL di pengaturan GitHub App menjadi `https://DOMAIN:PORT/...`, ubah `ARVEDEPLOY_PUBLIC_URL` ke `https://DOMAIN:PORT`, lalu restart layanan.

Lalu restart layanan:

```bash
sudo systemctl restart arvedeploy-api arvedeploy-worker
arvedeploy status
```

Untuk melepas GitHub App: `arvedeploy disconnect github` (login dengan password tetap berfungsi).

## 3. Hubungkan akun atau organisasi

1. Masuk ke dashboard (email/password bootstrap atau **Masuk dengan GitHub**).
2. Buka **Settings → GitHub App → Hubungkan akun/organisasi GitHub**.
3. Pilih akun atau organisasi dan repository yang boleh diakses, lalu klik **Install**.
4. GitHub mengarahkan kembali ke dashboard dan instalasi tercatat.

Bila app sudah terpasang sebelumnya langsung dari GitHub, klik **Sinkronkan instalasi yang sudah ada**.

## 4. Deploy project pertama

1. **Projects → Project baru**.
2. Cari repository, klik **Import**.
3. Pilih branch produksi dan framework:
   - **Static (React/Vite/HTML)**: `npm ci && npm run build`, folder output default `dist`.
   - **Next.js (server)**: untuk SSR, API routes, Server Actions, dan middleware. Wajib `output: 'standalone'` di `next.config.js`. Build: `npm ci` (termasuk devDependencies) lalu `npm run build`; aplikasi dijalankan dengan `node server.js` di port internal, health check default `/`. Situs Next.js yang seluruhnya static cukup memakai **Static** dengan `output: 'export'` dan folder output `out`.
   - **Go server**: `go build`. Server harus membaca port dari env `PORT` dan menjawab health check (default `/healthz`) dengan HTTP 200.
   - **Laravel (PHP)**: lihat [bagian 7](#7-laravel-php).
   - **WordPress (PHP)**: lihat [bagian 8](#8-wordpress-php).
4. Klik **Deploy**. Deployment pertama langsung berjalan, dan log terlihat di menu **Logs**.

Sesudah itu, setiap `git push` ke branch tersebut otomatis membangun dan men-deploy commit terbaru.
Bila ingin deploy manual saja, hilangkan centang **Deploy otomatis** di halaman project, lalu pakai **Deploy ulang** saat mau men-deploy.

- Satu repository + branch boleh dipakai beberapa project (misalnya monorepo frontend dan backend). Satu push men-deploy semuanya.
- Bila beberapa push datang berturut-turut sebelum build mulai, hanya commit terbaru yang dibangun. Deployment lama ditandai `SUPERSEDED`.
- Delivery GitHub yang dikirim ulang tidak membuat deployment ganda.

## 5. URL otomatis per project (opsional)

Agar setiap project langsung punya URL seperti `nama-project.apps.example.com`:

1. Buat DNS wildcard: `*.apps.example.com` → A record ke IP server.
2. Jalankan `arvedeploy domain apps apps.example.com` (menulis `ARVEDEPLOY_APPS_DOMAIN` dan me-restart layanan).

Tanpa domain sendiri: `arvedeploy domain apps sslip` memakai `<IP-dengan-strip>.sslip.io`, layanan DNS publik yang mengarahkan nama itu ke IP server. Project `blog` lalu bisa dibuka di `http://blog.103-10-20-30.sslip.io`. Matikan dengan `arvedeploy domain apps off`.

Project baru otomatis mendapat domain `<slug>.apps.example.com`. Dengan `ARVEDEPLOY_SSL_MODE=auto` dan email Let's Encrypt terisi (`ARVEDEPLOY_ACME_EMAIL` atau dashboard **Pengaturan > HTTPS**), sertifikat HTTPS diminta otomatis setelah deploy pertama berhasil. Bila penerbitan sertifikat gagal, deploy tetap dianggap sukses: situs tetap bisa diakses lewat HTTP, dan HTTPS bisa dicoba ulang dari menu **Domains**.

Project Go **wajib** punya minimal satu domain sebelum bisa menerima traffic. `ARVEDEPLOY_APPS_DOMAIN` adalah cara termudah memenuhinya.

## 6. Cara kerja deploy tanpa downtime

Untuk project **Go server**, **Next.js (server)**, **Laravel**, dan **WordPress**:

1. Build berjalan terpisah; versi aktif tidak disentuh.
2. Versi baru dijalankan di port baru, lalu health check dijalankan.
3. Bila sehat, Nginx diarahkan ke port baru dengan reload yang graceful.
4. Versi lama tetap hidup selama `ARVEDEPLOY_DRAIN_TIMEOUT` (default `10s`) agar request yang sedang berjalan selesai, lalu dihentikan dengan SIGTERM.
5. Bila build, start, atau health check gagal, traffic tetap di versi lama.

Untuk project **Static**, symlink `current` diganti secara atomik ke folder release baru.

Setelah server reboot atau worker restart, worker menyalakan lagi release aktif setiap project Go, Next.js, Laravel, dan WordPress lalu mengarahkan ulang Nginx. Pengecekan ini juga berjalan setiap 2 menit.

Deploy, rollback, restart setelah reboot, dan perubahan domain/HTTPS untuk project yang sama dijalankan bergantian (lock per project di PostgreSQL), jadi rollback yang bertepatan dengan restart worker tidak saling menimpa konfigurasi Nginx.

### Port aplikasi hanya lewat Nginx

Setiap proses aplikasi mendapat port di rentang `30000-39999`. Installer memasang `arvedeploy-firewall.service` (tabel nftables `inet arvedeploy`) yang menolak koneksi masuk ke rentang itu kecuali dari loopback. Jadi aplikasi Go yang listen di `":"+PORT` (semua interface) tetap tidak bisa diakses langsung dari internet; trafik hanya masuk lewat Nginx (domain + HTTPS). Aturan ini tidak mengubah ufw atau aturan firewall lain. Cek dengan:

```bash
systemctl status arvedeploy-firewall
sudo nft list table inet arvedeploy
```

Tetap disarankan aplikasi listen di `127.0.0.1:$PORT`.

Batasan yang perlu diketahui:

- `next build` butuh RAM besar. Batas memori build default 1 GB (`ARVEDEPLOY_BUILD_MEMORY_MAX`); di server 2 GB, aktifkan swap bila build Next.js gagal karena kehabisan memori.
- Cache build (modul dan hasil compile Go, npm, pnpm, Composer) disimpan per project di `/var/lib/arvedeploy/builds/<project>/.build-cache` dan dipakai lagi di deploy berikutnya. Bila lebih dari 1 GB (`ARVEDEPLOY_BUILD_CACHE_MAX_MB`, dalam MB), cache dikosongkan di awal build. `ARVEDEPLOY_BUILD_CACHE=0` mematikannya. Cache ikut terhapus saat project dihapus beserta datanya.
- Folder release Next.js read-only: cache ISR/`revalidate` dan optimasi gambar tidak disimpan ke disk antar restart.

- Aplikasi harus aman dijalankan dua instance sekaligus selama beberapa detik (misalnya tidak memegang file lock eksklusif).
- Migration database aplikasi tidak dijalankan otomatis dan tidak di-rollback otomatis.
- Zero-downtime belum diuji dengan beban traffic nyata pada host produksi. Lihat `IMPLEMENTATION_STATUS.md`.

## 7. Laravel (PHP)

Pilih **Laravel (PHP)** saat membuat project. Health check yang disarankan: `/up` (Laravel 11+).

Saat deploy, ARVEDEPLOY:

1. Memasang PHP bila belum ada (FrankenPHP + Composer, versi tetap dan diverifikasi checksum; lihat tab **Toolchain**).
2. Menjalankan `composer install --no-dev --optimize-autoloader`, lalu `npm ci`/`npm install` dan `npm run build` bila ada `package.json` (Vite).
3. Menjalankan release baru di port baru: `php artisan migrate --force`, `php artisan optimize`, lalu FrankenPHP di `127.0.0.1`.
4. Memindahkan traffic setelah health check lulus (tanpa downtime), lalu menghentikan release lama setelah drain.

Yang berjalan otomatis per project:

- **Scheduler** (`php artisan schedule:work`): hanya satu yang aktif per project, termasuk saat dua release berjalan bersamaan.
- **Queue worker** (`php artisan queue:work`), kecuali `QUEUE_CONNECTION=sync`.

Data yang ditulis Laravel (`storage/`, sesi, cache file, log, database SQLite) disimpan di `/var/lib/arvedeploy/apps/<project>/laravel` dan tetap ada antar deploy. Folder release read-only. `APP_KEY` dibuat sekali dan disimpan di sana bila tidak kamu isi sendiri di Environment.

Konfigurasi lewat tab **Environment** (bukan file `.env`, yang tidak ikut ke release):

| Variabel | Default | Keterangan |
|---|---|---|
| `DB_CONNECTION`, `DB_HOST`, `DB_PORT`, `DB_DATABASE`, `DB_USERNAME`, `DB_PASSWORD` | SQLite persisten | Isi untuk MySQL/MariaDB/PostgreSQL. |
| `APP_KEY` | dibuat otomatis | |
| `APP_ENV` / `APP_DEBUG` | `production` / `false` | |
| `LOG_CHANNEL` | `stderr` | Log masuk ke log deploy/aplikasi. |
| `ARV_LARAVEL_MIGRATE` | `1` | `0` untuk mematikan migrate otomatis. |
| `ARV_LARAVEL_SCHEDULER` | `1` | `0` untuk mematikan scheduler. |
| `ARV_LARAVEL_QUEUE` | `1` | `0` untuk mematikan queue worker. |
| `ARV_LARAVEL_OPTIMIZE` | `1` | `0` untuk melewati `php artisan optimize`. |

Nama yang diawali `ARVEDEPLOY_` dicadangkan untuk ARVEDEPLOY dan ditolak.

Batasan:

- Migration berjalan saat release lama masih melayani traffic, dan tidak di-rollback otomatis saat rollback. Buat migration yang kompatibel dengan versi lama (tambah kolom nullable, jangan langsung hapus kolom).
- `php artisan storage:link` belum didukung (release read-only); sajikan file upload lewat route atau disk S3.
- SQLite cocok untuk trafik kecil; untuk produksi gunakan MySQL/MariaDB/PostgreSQL.

## 8. WordPress (PHP)

Pilih **WordPress (PHP)**. Repo boleh berisi:

- **Hanya `wp-content`** (tema, plugin, mu-plugin): saat deploy, inti WordPress versi stabil terbaru diunduh dari wordpress.org dan diverifikasi dengan SHA-1 resmi, lalu `wp-content` dari repo ditimpakan di atasnya. Update inti WordPress = deploy ulang.
- **WordPress lengkap** (`wp-load.php` di root): dipakai apa adanya.

Bila repo tidak punya `wp-config.php`, ARVEDEPLOY membuatnya dari Environment: `DB_DATABASE`/`DB_USERNAME`/`DB_PASSWORD`/`DB_HOST`/`DB_PORT` (nama `DB_NAME`/`DB_USER` juga diterima), `WP_TABLE_PREFIX`, `WP_HOME`, `WP_SITEURL`, `WP_DEBUG`, dan salt/key (dibuat otomatis sekali per project bila tidak diisi).

Langkah:

1. Buat project WordPress (health check default `/arvedeploy-health.php`).
2. Environment → **Database project** → **Buat database** (lihat di bawah), lalu deploy ulang.
3. Buka domain project dan selesaikan instalasi WordPress.

Perilaku:

- Upload media disimpan di `/var/lib/arvedeploy/apps/<project>/wordpress/uploads`, tetap ada antar deploy, dan disajikan sebagai file biasa (PHP di folder upload tidak dieksekusi).
- Instal/update plugin, tema, dan inti dari wp-admin dimatikan (`DISALLOW_FILE_MODS`): kode datang dari Git.
- WP-Cron dijalankan launcher setiap menit (satu per project), bukan dari kunjungan halaman. `ARV_WP_CRON=0` untuk mematikan.
- `wp-config.php`, launcher, dan file konfigurasi build tidak bisa diakses dari web.

## 9. Database per project (MariaDB atau PostgreSQL)

Database hanya dibuat bila kamu memilihnya: di kolom **Database** saat membuat
proyek, atau nanti di Environment → **Database project**. Proyek tanpa pilihan
ini tidak mendapat database apa pun.

- **MariaDB (MySQL):** server MariaDB tidak lagi dipasang otomatis. Pasang dulu
  dari menu **Toolchain** (listen hanya di localhost). Kredensial disimpan
  terenkripsi sebagai `DB_CONNECTION=mysql`, `DB_HOST`, `DB_PORT`,
  `DB_DATABASE`, `DB_USERNAME`, `DB_PASSWORD`. Menekan tombol lagi tidak mereset
  password yang sedang dipakai. Database MariaDB yang sudah ada tetap berjalan.
- **PostgreSQL:** dibuat di server PostgreSQL yang dipakai ARVEDEPLOY sendiri.
  Kredensial disimpan terenkripsi sebagai satu variabel `DATABASE_URL`
  (`postgres://arv_<project>:...@127.0.0.1:5432/arv_<project>?sslmode=disable`).
  Bila proyek sudah punya `DATABASE_URL` sendiri, ARVEDEPLOY tidak menimpanya;
  hapus dulu variabel itu bila ingin memakai database dari ARVEDEPLOY.
- Setiap project mendapat database dan user sendiri (`arv_<project>`) dengan
  password acak. User itu tidak punya hak superuser dan tidak bisa membuka
  database project lain maupun database ARVEDEPLOY.
- Deploy ulang agar aplikasi memakai variabel barunya.
- **Hapus proyek** dengan opsi data dicentang ikut menghapus database ini. Database
  yang ditunjuk `DATABASE_URL` milikmu sendiri tidak pernah dihapus.

Untuk database di server lain, isi sendiri variabel `DB_*` atau `DATABASE_URL` di Environment.

Backup: `arvedeploy backup` ikut mencadangkan database MariaDB dan PostgreSQL project (`arv_*`) beserta user-nya, dan state aplikasi (upload, storage, SQLite, key) di `/var/lib/arvedeploy/apps`. `arvedeploy restore FILE` memulihkan semuanya (MariaDB dipasang dulu bila belum ada). Database lain di server MariaDB yang sama tidak disentuh. SQLite disalin saat aplikasi berjalan; untuk data penting gunakan MariaDB.

## 10. Toolchain

Tab **Toolchain** menampilkan Go, Node.js, PHP, dan MariaDB: versi, asal (`arvedeploy` = unduhan ARVEDEPLOY, `system` = sudah ada di server), dan status. Toolchain yang belum ada dipasang otomatis saat deploy pertama yang membutuhkannya; owner juga bisa memasang atau memasang ulang dari tab ini. Semua disimpan di `/opt/arvedeploy-toolchain` tanpa mengubah paket sistem. Dari terminal:

```bash
arvedeploy toolchain
arvedeploy toolchain install php
```

### Versi per proyek

Setiap proyek bisa memakai versi Go, Node.js, dan PHP sendiri. Saat build,
ARVEDEPLOY memilih versi begini:

| Runtime | Otomatis | Manual (Pengaturan build) |
|---|---|---|
| Go | baris `toolchain` atau `go` di `go.mod`, hanya bila lebih baru dari versi server | versi tepat, mis. `1.22.5` |
| Node.js | `.nvmrc` / `.node-version` (angka, `lts/*`, `lts/iron`, `node`), lalu `engines.node` di `package.json` | `18`, `20.11`, atau `22.11.0` (minimal 16) |
| PHP | tidak ada; bawaan server | versi FrankenPHP, mis. `1.12.2` (versi PHP ikut FrankenPHP) |

Versi bawaan server dipakai selama memenuhi permintaan repo, jadi proyek lama
tanpa pengaturan tidak berubah. Versi lain diunduh saat deploy pertama yang
membutuhkannya ke `/opt/arvedeploy-toolchain/versions/<nama>-<versi>` dan
dicek dengan checksum resmi: `.sha256` dari dl.google.com untuk Go,
`SHASUMS256.txt` dari nodejs.org untuk Node.js, dan digest aset rilis GitHub
untuk FrankenPHP. Versi yang tidak ada atau checksum yang tidak cocok
menggagalkan build dengan pesan jelas. Baris `arvedeploy: ...` di log build
menyebut versi yang dipilih dan alasannya. Tab **Toolchain** menampilkan
versi lain yang sudah terpasang.

## Troubleshooting

| Gejala | Penyebab umum |
|---|---|
| Tombol "Masuk dengan GitHub" tidak muncul | `ARVEDEPLOY_GITHUB_CLIENT_ID` belum diisi, atau web login butuh client secret dan public URL |
| "GitHub did not start the device login" | **Enable Device Flow** belum dicentang di pengaturan app |
| Login GitHub: "akun belum diizinkan" | Username belum ada di `ARVEDEPLOY_GITHUB_ALLOWED_LOGINS` |
| `login_error=invalid_state` | Login dibuka di tab atau browser lain, atau lebih dari 10 menit; ulangi |
| Push tidak memicu deploy | Webhook URL/secret salah (lihat *Recent Deliveries* di GitHub App), atau branch project tidak sama dengan branch yang di-push |
| Build gagal "installation ... is no longer linked" | App dicopot dari akun tersebut; pasang lagi lalu sinkronkan |
| Panel menjawab 404 | Buka alamat lengkap dengan kode masuk (`arvedeploy info`) |
| Webhook gagal setelah `arvedeploy panel tunnel` | Aplikasi Access untuk path `api/v1/webhooks/*` harus Bypass untuk Everyone; cek dengan menjalankan perintah itu lagi |
| Webhook berhenti setelah panel pindah port | Perbarui Webhook URL (dan Callback/Setup URL) di pengaturan GitHub App ke alamat baru |
| Lupa password owner | `arvedeploy password` |
