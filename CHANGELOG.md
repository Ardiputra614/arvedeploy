# Changelog

Semua perubahan penting pada ARVEDEPLOY dicatat di sini.
Format mengikuti [Keep a Changelog](https://keepachangelog.com/) dan versi mengikuti SemVer.

## [Unreleased]

### Fixed (2026-12): gangguan satu bagian tidak lagi menjatuhkan yang lain
- Setelah server reboot, semua aplikasi menyala bersamaan lewat
  `arvedeploy-apps.service`, juga bila panel atau databasenya sedang rusak.
  API dan worker tidak lagi gagal menyala karena folder `/run/arvedeploy`.
- Satu situs yang setelan atau sertifikatnya rusak disisihkan (`*.conf.broken`),
  sehingga Nginx, situs lain, dan deploy lain tetap jalan. Situs itu dipasang
  lagi otomatis paling lama semenit setelahnya, tanpa HTTPS bila sertifikatnya
  hilang.
- Nginx, API, dan worker menyala lagi sendiri bila mati, begitu juga aplikasi
  yang berhenti tanpa error. Aplikasi yang terus crash dicoba lagi makin jarang,
  sampai semenit sekali.
- Pemulihan aplikasi berjalan di samping deploy, beberapa project sekaligus.
- Saat memori habis, build dihentikan lebih dulu, lalu aplikasi. Nginx dan
  database paling akhir.
- Log aplikasi dipotong di 50 MB. Saat disk tinggal 1,5 GB, cache build dan
  jurnal lama dibersihkan sendiri.
- Satu aplikasi paling banyak memakai 60 sambungan MariaDB.
- Update yang gagal kembali sendiri ke versi sebelumnya.
- Sandbox aplikasi lebih ketat. Aplikasi yang sedang jalan memakainya setelah
  direstart atau di-deploy sekali.

### Added (2026-12): `arvedeploy health`
- Memeriksa layanan inti, tiap aplikasi, tiap website, sertifikat, disk, dan
  memori satu per satu tanpa mengubah apa pun.

### Added (2026-12): cadangan harian lengkap dengan uji pulih
- `arvedeploy backup setup|status|now|verify|off`. Perintah lama
  `backup drive ...` tetap jalan.
- Database PostgreSQL luar yang alamatnya ada di Environment project (Supabase,
  Aiven) kini ikut tercadang.
- Uji pulih otomatis tiap minggu ke database sementara, dengan pembandingan
  jumlah tabel dan baris.
- Peringatan di panel bila cadangan gagal, tidak lengkap, lebih tua dari 26
  jam, atau uji pulih gagal.
- Sisa disk diperiksa sebelum mencadangkan; jadwal pindah ke 03.20 WIB dengan
  prioritas CPU dan disk paling rendah.

### Fixed (2026-12): setup Cloudflare berhenti padahal isiannya sudah benar
- `arvedeploy panel tunnel` dan `arvedeploy cloudflare add` tidak lagi terjebak
  jawaban DNS lama di server saat alamatnya baru dibuat. Bila pemeriksaan belum
  lolos, perintahnya menyebut bagian mana yang belum.
- Halaman penolakan panel menunjukkan perintah untuk menyelesaikannya.

### Added (2026-12): isian Cloudflare dibuat otomatis
- `arvedeploy panel tunnel DOMAIN` meminta satu token Cloudflare lalu membuat
  Access, alamat di tunnel, dan DNS sendiri, setelah menampilkan rencananya.
  Isian yang sudah ada tidak diubah, dan token tidak disimpan.
- `arvedeploy cloudflare add DOMAIN PORT` melakukan hal yang sama untuk layanan
  lokal lain; `arvedeploy cloudflare remove DOMAIN` menghapus hanya yang
  dibuatnya sendiri.
- Isi tunnel sebelum diubah disimpan di `/etc/arvedeploy/cloudflare-backup/`.

### Added (2026-12): panel di balik Cloudflare Tunnel dan Access
- `arvedeploy panel tunnel DOMAIN` memindahkan panel ke belakang Cloudflare
  Access. Perintahnya menunjukkan isian Cloudflare, memeriksa hasilnya, dan
  menutup port lama setelah login pertama berhasil. Update tidak membukanya
  lagi. Mundur: `arvedeploy panel tunnel off`.
- Panel ikut memeriksa token Access, jadi tetap tertutup bila Access salah
  setel. Webhook dan build dari GitHub tetap masuk.
- `arvedeploy update-key` menyiapkan kunci baca-saja supaya repository
  ARVEDEPLOY bisa privat.
- Aplikasi bisa memuat pintu login ArveGuard dari
  `/etc/nginx/arveguard.d/DOMAIN/`. Situs yang sudah ada memuatnya setelah
  deploy berikutnya. Perlu `sudo arvedeploy update`.

### Fixed (2026-12): jeda saat pindah project di panel
- Project yang diklik langsung tampil. Panel hanya memuat ulang data project
  itu, tidak lagi menunggu data semua project. Refresh berkala juga lebih ringan.
- Variabel environment satu project tidak lagi sempat tampil di project lain,
  dan refresh berkala tidak memindahkan project yang sedang dibuka.
  Perlu `sudo arvedeploy update`.

### Fixed (2026-12): deploy gagal setelah Nginx di-restart
- Pindah traffic, rollback, dan mode maintenance tidak lagi gagal dengan
  `/run/nginx.pid ... Read-only file system`. Helper menjalankan `nginx -t` di
  luar sandbox API dan worker, dan akses tulis layanan itu ke berkas Nginx
  dihapus. Perlu `sudo arvedeploy update`.

### Added (2026-12): build di GitHub, server terima jadi
- Kartu **Tempat build** di halaman project: **Server ini** (bawaan, semua
  project lama) atau **GitHub**. Di mode GitHub, GitHub Actions membangun
  tiap push dengan cara yang sama seperti server, lalu mengirim hasilnya.
  Berkas workflow dibuat panel dan dipasang lewat satu tombol.
- Tidak ada kunci yang disimpan di GitHub: tiap kiriman dibuktikan dengan
  token identitas GitHub yang berlaku sebentar dan hanya untuk project, repo,
  branch, workflow, commit, dan berkas itu.
- Build yang gagal tampil di panel beserta akhir log-nya. Hasil yang tidak
  datang dalam 45 menit ditandai gagal; rilis aktif tetap jalan.
- Butuh panel HTTPS dan `sudo arvedeploy update` (migrasi 015).

### Fixed (2026-12): disk penuh oleh sisa update dan cache build
- `arvedeploy update` tidak lagi meninggalkan folder unduhan sekitar 100 MB
  di `/tmp`. Sisa lama yang berumur lebih dari sehari ikut dibersihkan.
- Batas cache build turun dari 4 GB menjadi 1 GB per project. Deploy pertama
  setelah cache dikosongkan lebih lama. Perlu `sudo arvedeploy update`.

### Added (2026-12): IP asli pengunjung di belakang Cloudflare
- Nginx mengambil IP pengunjung dari `CF-Connecting-IP`, hanya untuk koneksi
  dari rentang IP resmi Cloudflare. Aplikasi, log, dan pembatasan login panel
  tidak lagi melihat IP Cloudflare. Domain tanpa Cloudflare tidak berubah.
  Perlu `sudo arvedeploy update`.

### Added (2026-12): deploy otomatis bisa dimatikan per project
- Centang **Deploy otomatis** di halaman project. Bila mati, push diabaikan
  dan deploy hanya lewat **Deploy ulang**. Project yang sudah ada tetap
  menyala. Perlu `sudo arvedeploy update`.

### Fixed (2026-12): kartu database tampil ganda
- Kartu **Database project** tidak lagi menumpuk di tab Environment.
  Perlu `sudo arvedeploy update`.

### Added (2026-12): backup harian ke Google Drive
- `arvedeploy backup drive connect|now|status|off`: backup terenkripsi
  diunggah otomatis tiap hari (izin `drive.file`, disimpan 30 hari). Perlu
  `sudo arvedeploy update`.

### Added (2026-12): kelola PostgreSQL per project
- Tombol **Buat database** juga muncul di project Go dan Next.js.
- **Kelola PostgreSQL** (pemilik server): cadangkan, unduh, pulihkan, ganti
  password, dan **Pindahkan ke server ini** dari database luar seperti Aiven
  (baris dicocokkan, database lama hanya dibaca, bisa dikembalikan).
- Toolchain baru **PostgreSQL client 18** (`pgclient`) untuk menyalin dari
  server yang lebih baru.
- Menghapus project beserta datanya juga menghapus database PostgreSQL yang
  dipakai lewat `DB_DSN`/`DB_*`, dan cadangan database-nya.
- Perlu `sudo arvedeploy update`.

### Added (2026-12): halaman otomatis saat aplikasi down
- **Halaman "sebentar lagi kembali"**: bila Nginx tidak bisa menghubungi
  aplikasi native (502/503/504 dari Nginx sendiri), pengunjung melihat
  halaman bergambar (SVG inline, terang/gelap, coba lagi otomatis) dengan
  HTTP 503, `Retry-After: 30`, dan `Cache-Control: no-store`. Klien yang
  meminta JSON mendapat JSON. Error yang dikirim aplikasi sendiri tidak
  diganti (`proxy_intercept_errors` tetap mati) agar API tidak rusak.
- **Halaman maintenance** memakai tampilan bergambar yang sama dan memuat
  ulang sendiri setiap menit.
- Aktif per project pada deploy berikutnya setelah `sudo arvedeploy update`.

### Added (2026-12): menu Database
- **Menu Database** (khusus pemilik server): semua database yang dipakai
  project, dibaca dari Environment (`DB_*`, `DB_DSN`, `DATABASE_URL`,
  `DB_URL`), dengan jenis, lokasi (server ini atau luar seperti Aiven),
  ukuran, dan status koneksi. Hanya membaca; password tidak pernah dikirim
  ke browser. Dependensi baru: `github.com/go-sql-driver/mysql`. Perlu
  `sudo arvedeploy update`.

### Changed (2026-12)
- **Database hanya dibuat bila dipilih.** Saat membuat proyek ada pilihan
  Database (Tidak ada / MariaDB / PostgreSQL), dan bisa juga dibuat nanti
  di Environment → Database project. MariaDB tidak lagi dipasang otomatis
  saat "Buat database" diklik; pasang dari menu Toolchain bila perlu.
  Database MariaDB yang sudah ada tetap berjalan seperti sebelumnya.

### Security (2026-12)
- **Panel lewat HTTPS dengan satu perintah.** `arvedeploy panel https DOMAIN`
  membuat sertifikat Let's Encrypt dan membuat port panel hanya menerima TLS,
  dengan HSTS dan cookie `Secure`. `--domain` bersama `--acme-email` saat
  instalasi langsung mengaktifkannya; sebelumnya sertifikat dibuat tapi tidak
  dipakai panel. `arvedeploy info` memberi peringatan selama panel masih http.
- **Login dua langkah** opsional untuk akun password (Pengaturan → Login dua
  langkah), batas percobaan per akun, dan waktu jawaban yang sama untuk email
  yang tidak terdaftar. `arvedeploy 2fa-off` bila autentikator hilang.
- **Aplikasi dipisah di localhost.** Aplikasi, build, dan terminal hanya bisa
  membuka layanan bersama dan port miliknya sendiri. Tambah port dengan
  `arvedeploy loopback allow PORT`; port yang sudah dipakai aplikasi
  dipertahankan otomatis pada update pertama.
- **Konfigurasi Nginx ditulis helper root** dari nilai yang diperiksa; layanan
  panel tidak lagi punya izin menulis atau memuat ulang Nginx.
- Header CSP, `X-Frame-Options`, `nosniff`, dan `Referrer-Policy` di halaman panel.
- Login GitHub pertama dicocokkan dengan ID akun, bukan hanya username.
- Butuh `sudo arvedeploy update` (migrasi 013). Tes baru:
  `sudo bash scripts/ci/security-test.sh`.

### Added (2026-12)
- **Mode maintenance per project.** Tombol *Maintenance* di halaman project
  menampilkan halaman pemeliharaan (503) di semua domain project tanpa
  menghentikan aplikasi atau deploy ulang. Callback pembayaran/webhook
  (path `webhook(s)`, `callback`, `notify`) tetap diteruskan ke aplikasi.
  Butuh `sudo arvedeploy update` (migrasi 012).
- **Log aplikasi per project.** Tab baru *Log aplikasi* (project Go, Node,
  PHP, dan preset lain yang menjalankan proses) menampilkan output
  stdout/stderr rilis yang sedang berjalan, bisa dicari, disaring ke baris
  error saja, dan diperbarui otomatis tiap 5 detik. Rilis lama bisa dipilih
  untuk melihat kenapa deploy gagal. Hanya owner dan admin (izin
  `env:manage`) yang bisa membukanya, dan nilai Environment project yang
  muncul di log disamarkan sebelum dikirim ke browser. Tab *Log* lama kini
  bernama *Log deploy*.
- **Progres deploy langsung di dashboard.** Deploy yang sedang berjalan atau
  antre tampil di daftar project (tahap saat ini dan bilah kecil) dan di
  halaman project (urutan tahap Antre → Persiapan → Clone → Build → Siapkan
  rilis → Health check → Pindah traffic → Verifikasi, pemicu git push atau
  manual, commit beserta judulnya, dan lama berjalan), ter-update sendiri
  tanpa refresh. Setelah selesai, hasilnya (berhasil, atau gagal di tahap
  mana beserta pesannya) tetap terlihat 10 menit. Deploy manual kini
  mencatat commit yang benar-benar di-build. Endpoint baru
  `GET /api/v1/deployments/latest`; migrasi 011 menambah kolom `phase` dan
  `commit_message`. Jalankan `sudo arvedeploy update`.
- **Versi Go, Node.js, dan PHP per proyek.** Go mengikuti baris `toolchain`
  atau `go` di `go.mod`, Node.js mengikuti `.nvmrc`, `.node-version`, atau
  `engines.node` di `package.json`, dan semuanya bisa diatur manual di
  Pengaturan build (PHP lewat versi FrankenPHP). Versi lain diunduh saat
  deploy yang membutuhkannya ke `/opt/arvedeploy-toolchain/versions` dan
  dicek dengan checksum resmi (dl.google.com, nodejs.org, rilis GitHub
  FrankenPHP). Versi bawaan server tetap dipakai bila sudah memenuhi
  permintaan repo, jadi proyek lama berjalan seperti sebelumnya. Log build
  mencatat versi yang dipilih (`arvedeploy: ...`). Jalankan
  `sudo arvedeploy update` agar izin helper baru terpasang.
- **Database PostgreSQL per proyek** di server PostgreSQL yang sudah dipakai
  ARVEDEPLOY. Tiap proyek mendapat database `arv_<key>` dan user sendiri
  dengan password acak (tanpa hak superuser, tidak bisa membuka database
  proyek lain atau database ARVEDEPLOY), lalu `DATABASE_URL` diisi di
  Environment. `DATABASE_URL` yang sudah diisi sendiri tidak pernah ditimpa.
  Hapus proyek dengan opsi data ikut menghapus database PostgreSQL ini,
  tapi tidak menyentuh database yang ditunjuk `DATABASE_URL` milik sendiri.
  Endpoint: `POST /api/v1/projects/{id}/database` dengan
  `{"engine": "mariadb"|"postgres"}`. Perlu `sudo arvedeploy update` agar
  izin sudo helper (`pg-create`, `pg-drop`) dan hak akses database
  ARVEDEPLOY ikut diperbarui. `arvedeploy backup` dan `restore` ikut
  mencadangkan dan memulihkan database PostgreSQL proyek beserta user-nya.

### Added (2026-12)
- **Hapus proyek** dari dashboard (tab Ringkasan, kartu "Hapus proyek"),
  hanya owner server, dengan mengetik nama proyek untuk konfirmasi. Ditolak
  selama ada deploy yang antre atau berjalan. ARVEDEPLOY menutup terminal
  proyek itu, menghentikan semua proses aplikasinya, menghapus config nginx
  tiap domain (nginx di-reload), lalu menghapus rilis, staging, log, dan
  data proyek di database (domain, environment, deployment, akses per
  proyek). Audit log tetap disimpan dan mencatat `project.delete`.
  Data aplikasi (`/var/lib/arvedeploy/apps/<key>`, cache, dan database
  MariaDB proyek) hanya dihapus bila opsi terpisah dicentang. Sertifikat
  HTTPS tidak pernah dihapus. Endpoint: `DELETE /api/v1/projects/{id}`
  dengan `{"confirm_name": "...", "delete_data": false}`.
  Perlu `sudo arvedeploy update` agar izin sudo helper (`purge`, `drop`)
  ikut diperbarui.

### Added (2026-12)
- Tab **Terminal** di halaman proyek (aplikasi native, hanya owner server).
  Shell berjalan sebagai user aplikasi proyek itu (DynamicUser di grup
  proyeknya, sandbox dan batas memori yang sama dengan aplikasinya), di
  folder rilis aktif yang hanya bisa dibaca, dengan environment proyek.
  Tanpa root dan tanpa sudo. Koneksi lewat WebSocket dengan cek origin;
  terminal ditutup setelah 10 menit tanpa ketikan, setelah 30 menit, dan
  saat logout. Setiap sesi tercatat di audit log (`terminal.open`,
  `terminal.close`), tanpa merekam ketikan. Satu terminal terbuka sekaligus
  per server (sesuai docs/SECURITY.md).
  Perlu `sudo arvedeploy update` agar izin sudo helper dan config nginx
  ikut diperbarui.

### Added (2026-12)
- Email Let's Encrypt bisa diisi dari dashboard di **Pengaturan > HTTPS**
  (hanya owner server). API dan worker membacanya setiap kali meminta
  sertifikat, jadi tidak perlu edit file env atau restart. Bila
  `ARVEDEPLOY_ACME_EMAIL` diisi di `/etc/arvedeploy/arvedeploy.env`, nilai itu
  tetap dipakai dan kolom di dashboard hanya menampilkannya.
- Tombol **Buat HTTPS** nonaktif selama email belum diisi, dan tab Domain
  menunjuk ke Pengaturan. Deploy tanpa email tidak menandai domain gagal;
  domain tetap menunggu sampai email diisi.

### Fixed (2026-12)
- Sertifikat yang sudah terbit kini benar-benar dipakai nginx. certbot
  menyimpan `/etc/letsencrypt/live` dan `archive` dengan mode 0700, jadi
  API dan worker (user `arvedeploy`) tidak bisa melihat sertifikatnya dan
  config situs tetap tanpa `listen 443`. Installer dan wrapper certbot kini
  memberi user `arvedeploy` akses lewat saja (ACL `u:arvedeploy:x`, kunci
  privat tetap 0600 root). Bila aksesnya belum ada, Buat HTTPS dan log
  deploy menjelaskan perintah perbaikannya, bukan menandai HTTPS aktif.

### Fixed (2026-12)
- Deploy tidak lagi macet di status STARTING (atau status berjalan lain)
  setelah worker di-restart di tengah deploy, misalnya oleh
  `arvedeploy update`. Saat dihentikan, worker menandai deploy yang sedang
  jalan sebagai Gagal dan melepas antreannya. Bila worker mati paksa, deploy
  yang tertinggal dibereskan saat worker hidup lagi, jadi deploy berikutnya
  untuk proyek yang sama tidak menunggu lease 30 menit.
- Deploy ulang commit yang sama setelah deploy gagal tidak lagi memakai hasil
  build lama bila pengaturan build berubah (preset, package Go, frontend).
  Hasil build kini menyimpan sidik pengaturan build-nya; bila berbeda,
  ARVEDEPLOY membangun ulang dari source. Artifact yang di-upload lewat API
  tetap dipakai apa adanya.

### Added (2026-12)
- **Stop deploy**: tombol Stop di tab Deployment (dan "Stop deploy" di kepala
  proyek) serta `POST /api/v1/deployments/{id}/cancel`. Deploy yang Antre
  langsung Dibatalkan. Deploy yang sedang jalan dihentikan worker dalam
  beberapa detik: build dihentikan, proses kandidat dimatikan, hasil build di
  staging dihapus, dan rilis yang aktif tetap melayani. Setelah pemindahan
  trafik dimulai, deploy diselesaikan agar tidak berhenti setengah jalan.
  Butuh izin yang sama dengan memicu deploy. Helper build kini menghentikan
  unit sandbox systemd-nya saat menerima SIGTERM, jadi build yang dihentikan
  tidak terus berjalan di latar sampai batas waktunya.
- Deteksi package Go memilih program server bila `cmd/` berisi beberapa
  program: yang membuka server HTTP dan membaca `PORT` didahulukan, lalu nama
  seperti `server`, `api`, `web`, `app` atau nama repo. Program khusus
  Windows dan alat bantu (`*check`, `migrate`, `cli`, ...) diturunkan.
  Bila masih tidak bisa dibedakan, tetap muncul catatan untuk memilih sendiri.
- Deteksi Go mengisi Frontend (mis. `web/dist`) bila folder `web/`,
  `frontend/`, `client/` atau `ui/` berisi `package.json` dengan script build
  dan file Go (frontend yang ditanam lewat `go:embed`), dan mengisi health
  check dari path `/healthz` atau `/api/health` yang tertulis di program.
- Bila health check gagal, 25 baris terakhir output aplikasi ditampilkan di
  log deploy (tidak perlu membuka file log di VPS).
- Health check `/` (default semua preset kecuali WordPress) cukup memastikan
  aplikasi menjawab HTTP (status < 500); path khusus harus menjawab 2xx/3xx.
- **Environment dari `.env.example`** (`GET /api/v1/projects/{id}/env/template`)
  dan **Tempel .env**: daftar variabel diisi otomatis, nilai diisi lalu
  disimpan sekaligus.
- **Go monorepo + frontend**: package Go boleh di subfolder (`go build -C`
  ke folder `go.mod` terdekat); opsional frontend (`output_dir`, mis.
  `frontend/dist`) di-build dengan npm dan dikirim sebagai `public/`.
  Deteksi otomatis `backend/` + `frontend/`.
- `${PORT}` di nilai Environment diganti port release (mis.
  `APP_ADDR=127.0.0.1:${PORT}`).
- Pengaturan build project bisa diubah dari halaman project (framework,
  branch, package Go, frontend, health check) dan "Deteksi ulang".
- Go toolchain dinaikkan ke **1.27.5** (checksum diverifikasi); Go < 1.27
  tidak dipakai lagi sehingga `go.mod` dengan `go 1.24`+ bisa di-build.
- Token instalasi GitHub App format baru (~520 karakter) diterima.
- **Deteksi framework otomatis** saat import repository
  (`GET /api/v1/github/detect`): membaca `composer.json`, `package.json`,
  `next.config.*`, `go.mod`, dan struktur folder lewat GitHub API, lalu mengisi
  preset, folder output, package Go, dan health check (`/up` untuk Laravel 11+).
- **Tampilan panel baru**: sidebar dengan daftar project, halaman project
  bertab (Ringkasan dengan riwayat rilis, Deployment, Log, Domain,
  Environment, File), halaman login baru, dan layout ponsel.
- **Restart / Stop / Jalankan** aplikasi dari halaman project
  (`POST /api/v1/projects/{id}/restart|stop|start`, preset native).
- **File manager** untuk data permanen project
  (`/var/lib/arvedeploy/apps/<key>`): lihat, unggah, edit teks, unduh, ganti
  nama, hapus. Dijalankan sebagai root lewat `arvedeploy-api files` dengan
  openat/`O_NOFOLLOW` sehingga symlink tidak bisa keluar dari folder project.
- **Hubungkan GitHub sekali klik** (GitHub App manifest, seperti Dokploy):
  tombol di Settings membuat GitHub App di GitHub, server menyimpan
  kredensialnya lewat helper root `arvedeploy-github` dan me-restart layanan.
  Migration `007_github_manifest.sql`.
- Login GitHub redirect juga di panel `http://IP:PORT`.
- `arvedeploy uninstall [--purge-data]`.
- **Perintah `arvedeploy`** di `/usr/local/bin/arvedeploy`: `help`, `info`,
  `password`, `status`, `logs`, `connect github` / `disconnect github` (wizard
  GitHub App), `panel port|classic|reset-entry`, `domain apps`, `toolchain`,
  `backup`, `restore`, `update`, `version`.
- **Panel di port sendiri dengan kode masuk acak** (seperti aaPanel) untuk
  instalasi baru; `--panel-port PORT|random|classic`; port 80 hanya melayani
  domain aplikasi.
- **Installer menanyakan password owner** dan menampilkan alamat panel, domain,
  email, serta password di akhir instalasi; password bootstrap dihapus dari file
  env setelah akun terbentuk.
- **Next.js (SSR)** (`nextjs-node`, `output: 'standalone'`).
- **Laravel** (FrankenPHP): Composer, Vite, `migrate`, scheduler satu per
  project, queue worker, storage/SQLite/`APP_KEY` persisten.
- **WordPress**: repo lengkap atau hanya `wp-content` (inti diunduh dan
  diverifikasi per file), `wp-config.php` dari env, upload persisten, WP-Cron.
- **Toolchain otomatis**: Go, Node.js, PHP (FrankenPHP + Composer), MariaDB;
  tab Toolchain dan API `/api/v1/toolchains`.
- **Database MariaDB per project** (Environment → Buat database).
- **Backup** mencakup data aplikasi dan database MariaDB project.
- Lock trafik per project (advisory lock PostgreSQL) untuk deploy, rollback,
  restart, dan domain/TLS.
- Firewall nftables `arvedeploy-firewall`: port aplikasi hanya lewat Nginx.

### Changed
- Batas proses aplikasi `MemoryMax=512M`, `TasksMax=256`.
- Data aplikasi dibagi antar release lewat ACL default group project.
- Log build menyimpan bagian awal dan akhir.
- Variabel `ARVEDEPLOY_*` ditolak saat disimpan lewat API (dicadangkan).


### Migration
- `migrations/004_source_build.sql`: kolom `projects.output_dir` dan
  `projects.build_target`, serta tabel `github_connections`.

### Security
- Production menolak runtime `process` kecuali opt-in eksplisit
  `ARVEDEPLOY_ALLOW_PROCESS_RUNTIME=1`; host native wajib `systemd` agar kode
  tenant tidak berjalan sebagai user control plane.
- Build workspace tidak lagi `a+rwx`/`a+r`; diserahkan ke worker dengan mode
  `0750/0640` sehingga tenant lain tidak dapat membaca/menimpa.
- `ARVEDEPLOY_BUILD_DIRECT` hanya berlaku untuk non-root; build root selalu
  melalui sandbox systemd.
- Token file build wajib bukan hardlink dan dimiliki root/worker/invoker.
- Nilai environment aplikasi menolak quote dan backslash untuk mencegah
  injeksi EnvironmentFile systemd.
- State proses tanpa start time tidak dianggap cocok (guard PID reuse).
- Rollback dan log stream mengembalikan 404 seragam agar tidak membocorkan
  keberadaan deployment tenant lain; audit endpoint dibatasi ke owner.
- Installer memvalidasi `--domain` sebagai hostname dan mengutipnya di env file;
  password database menolak karakter yang tidak aman.
- Helper runtime/build mendapat `CapabilityBoundingSet=`, `RestrictNamespaces`,
  `PrivateDevices`, `PrivateIPC`, `RemoveIPC`, `LockPersonality`,
  `RestrictRealtime`, dan `RestrictAddressFamilies`.

### Added
- Installer `--skip-toolchain` untuk VPS offline atau deployment artifact-only:
  tidak mengunduh Go/Node, tetapi source build gagal dengan pesan jelas sampai
  toolchain dipasang manual. Versi pin Go 1.22.12 / Node.js 20.18.1 dan
  `GOTOOLCHAIN=local` didokumentasikan di `docs/INSTALL.md`.
- Deploy dari source GitHub: checkout commit penuh dan build `react-static`
  (`npm ci`/`npm install` + `npm run build`, output `output_dir`) atau
  `go-binary` (`go build -trimpath -buildvcs=false`, `build_target`).
- Koneksi GitHub terenkripsi AES-256-GCM (owner-only) untuk verifikasi token,
  daftar repository, dan daftar branch. Token tidak pernah dikembalikan API
  atau ditulis ke log.
- Helper privileged `arvedeploy-build` dengan allowlist argumen; checkout/build
  berjalan sebagai `arvedeploy-apps` dalam transient systemd unit dengan
  sandbox dan cgroup limit (`MemoryMax=1G`, `CPUQuota=200%`, `TasksMax=256`,
  `RuntimeMaxSec=1200`).
- Webhook `push` selalu rebuild dari source; deploy manual tanpa `commit_sha`
  me-resolve head branch via `git ls-remote`.
- Installer satu command: `curl -fsSL .../install.sh | sudo bash -s -- ...`
  dengan bootstrap clone sementara dan prompt via `/dev/tty`.
- Opsi `--dry-run` untuk preflight tanpa mengubah host.
- Unduhan toolchain terpin (Go 1.22.12, Node.js 20.18.1) ke
  `/opt/arvedeploy-toolchain` dengan verifikasi SHA-256; toolchain dipastikan
  tersedia untuk source build.
- Helper privileged `arvedeploy-runtime` dengan allowlist unit/path/port/env.
- Runtime native berbasis transient systemd unit sebagai user
  `arvedeploy-apps`, dengan `NoNewPrivileges`, `ProtectSystem=strict`,
  `ProtectHome`, `PrivateTmp`, `MemoryMax`, `CPUQuota`, dan `TasksMax`.
- Unit test allowlist Certbot dan helper runtime (positif dan negatif).

### Changed
- Installer tidak lagi menghapus `/etc/nginx/sites-enabled/default` atau vhost
  aplikasi lain; konfigurasi ARVEDEPLOY di-backup sebelum upgrade.
- Installer menolak konflik port 8080 dan domain yang sudah dipakai site lain.
- Certbot wrapper hanya menerima `certonly --webroot` untuk domain/email valid.
- Uninstaller menghentikan hanya unit `arvedeploy-app-*` milik ARVEDEPLOY, lalu
  menghapus helper build/runtime/certbot dan sudoers allowlist.
- Build output source divalidasi dengan kontrak artifact yang sama: menolak
  symlink, special file, path escape, dan output di luar batas ukuran.
- README difokuskan untuk operator produksi; instruksi development/CI dipindah
  ke dokumentasi terpisah.

### Security
- Aplikasi hasil deployment tidak dapat membaca env control plane, DSN,
  master key, webhook secret, atau file internal ARVEDEPLOY.
- Argumen Certbot yang dapat memuat config/hook/plugin/path alternatif ditolak.
- Runtime helper menolak unit di luar prefix `arvedeploy-app-`, release di luar
  `/var/lib/arvedeploy/releases`, port di luar 1024–65535, dan env dengan
  variabel `ARVEDEPLOY_*`.

### Known limitations
- Belum ada zero-downtime universal dan graceful connection draining.
- Source build hanya mendukung `github.com` dengan perintah npm/go tetap; tidak
  ada pnpm/yarn, submodule, Git LFS, private Go module, monorepo tooling, atau
  Docker.
- Kredensial GitHub App (private key/webhook) tetap dikonfigurasi manual; alur
  yang diotomatiskan adalah koneksi token terenkripsi.
- Build berjalan di host yang sama; sandbox systemd/cgroup membatasi tetapi
  bukan isolasi setara VM.
- Next.js, Docker, dan runtime lain masih ditolak.
- Verifikasi host nyata (systemd/cgroup/nginx/Postgres/ACME/GitHub) masih
  diperlukan.
