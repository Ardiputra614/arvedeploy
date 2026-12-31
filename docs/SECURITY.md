# Security Policy & Threat Model

## 1. Prinsip
Least privilege, secure defaults, defense in depth, secret minimization, immutable releases, auditable operations.

## 2. Aset yang dilindungi
- Credential GitHub (token koneksi dan deployment token).
- Secret aplikasi dan environment variables.
- Database metadata dan data project.
- Host OS, Docker daemon, Nginx, private key TLS.
- Workspace dan terminal session pengguna.

## 3. Ancaman utama
- Developer mencoba keluar dari project scope.
- Artifact atau output build berisi path traversal, malware, symlink, atau
  binary berbahaya.
- Kode repository mencoba keluar dari sandbox build atau membaca secret
  control plane.
- Webhook palsu/replay.
- Secret bocor melalui log, command line, environment, atau terminal.
- Container escape / kernel exploit.
- SSRF dari webhook/artifact fetcher.
- Nginx config injection melalui hostname/path.
- Disk/RAM exhaustion melalui deployment, build, atau terminal.

## 4. Kontrol control plane
- Password hashing dengan algoritma modern yang terkonfigurasi kuat.
- Login dua langkah opsional (TOTP, RFC 6238) untuk akun password. Secret
  dienkripsi dengan master key, tiap kode hanya berlaku sekali, dan
  mengaktifkan atau mematikannya butuh password. `arvedeploy 2fa-off` (root)
  untuk autentikator yang hilang. Akun GitHub memakai 2FA GitHub.
- RBAC server-side dan project-scoped authorization.
- Session cookie HttpOnly, Secure pada HTTPS, SameSite sesuai alur.
- CSRF protection untuk aksi berbasis cookie.
- Rate limit login (per IP; per akun 30 password salah atau 5 kode salah per 15
  menit), terminal session, webhook, dan artifact intake. Email yang tidak
  terdaftar dijawab dengan pesan dan lama proses yang sama.
- Header panel: CSP (skrip hanya dari panel sendiri), `X-Frame-Options`,
  `nosniff`, dan HSTS saat HTTPS aktif.
- Audit log untuk aksi sensitif; jangan catat secret.

## 4.1 Akses panel dan akun owner
- Panel di port sendiri dengan kode masuk acak 8 karakter. Sebelum kode dibuka,
  setiap URL panel (termasuk API) menjawab 404, sehingga panel tidak terlihat
  dari pemindaian. Kode membuka cookie HttpOnly berisi secret 48 karakter
  (berlaku 30 hari); `arvedeploy panel reset-entry` membuat kode dan secret
  baru sekaligus mengeluarkan browser lama. Konfigurasi yang memuat secret
  disimpan mode 0640/0600.
- `arvedeploy panel https DOMAIN` membuat port panel hanya menerima TLS. Permintaan
  `http://` dialihkan tanpa menyentuh panel, kecuali webhook GitHub, dan cookie
  diberi tanda `Secure`.
- Webhook GitHub dikecualikan dari kode masuk dan diverifikasi HMAC SHA-256.
- Di balik Cloudflare Tunnel (`arvedeploy panel tunnel DOMAIN`) panel hanya
  mendengar di `127.0.0.1`. Untuk setiap permintaan Nginx bertanya ke API
  (`auth_request`) apakah token `Cf-Access-Jwt-Assertion` sah: tanda tangan
  RS256 dari kunci tim, penerbit, audience aplikasi, dan masa berlaku. Bila
  aplikasi Access terhapus atau salah setel, atau API mati, panel menolak semua
  orang. Pengecualiannya hanya `/api/v1/webhooks/` dan `/api/v1/ci/`, yang
  diverifikasi lewat tanda tangan GitHub. Port publik dan aturan `ufw`-nya
  dihapus setelah satu login lewat Access benar-benar sampai ke panel.
- Token API Cloudflare untuk `arvedeploy panel tunnel` dan `arvedeploy cloudflare`
  dibaca tersembunyi dan diteruskan lewat pipe, jadi tidak ada di riwayat
  perintah, daftar proses, log, atau file. Login Access dibuat sebelum alamatnya
  hidup. Semua yang menghalangi (DNS terpakai, alamat tunnel terpakai, aplikasi
  Access yang terbuka) diperiksa sebelum ada yang diubah. Yang dibuat dicatat
  tanpa rahasia di `/etc/arvedeploy/cloudflare.json` (root, 0600), dan hanya itu
  yang bisa dihapus lagi.
- `arvedeploy update-key` membuat kunci SSH di `/etc/arvedeploy/update_key`
  (root, 0600) untuk dipasang sebagai deploy key baca-saja. Host key GitHub
  diambil lewat HTTPS dari API GitHub dan selalu diperiksa.
- Situs aplikasi memuat `/etc/nginx/arveguard.d/<hostname>/*.conf` di dalam
  `location /`. Hostname sudah divalidasi, `/etc/nginx` hanya bisa ditulis root,
  dan jalur callback saat maintenance serta situs statis tidak memuatnya.
- Kiriman build dari GitHub Actions (`/api/v1/ci/`) juga dikecualikan dari kode
  masuk. Tiap request membawa token identitas (OIDC) yang ditandatangani GitHub
  (RS256, kunci publik dari `token.actions.githubusercontent.com`) dengan
  audience `arvedeploy:<project id>`. Panel mencocokkan repository, branch,
  event (`push`/`workflow_dispatch`), berkas workflow, dan commit. Token untuk
  mengirim hasil terikat ke SHA-256 berkasnya, jadi tidak bisa dipakai untuk
  berkas lain. Tidak ada rahasia yang disimpan di GitHub; mematikan akses cukup
  dengan memilih build di server.
- Siapa pun yang bisa push ke branch project bisa men-deploy dan membaca
  variabel scope `build`. Itu sama dengan build di server: kode yang di-deploy
  memang sudah bisa membaca Environment aplikasinya.
- Port 80 tanpa domain aplikasi tidak menjawab (`return 444`).
- Password owner diketik saat instalasi atau dibuat acak, ditampilkan hanya di
  terminal (tidak di log installer), lalu dihapus dari file env setelah akun
  terbentuk. `arvedeploy password` mengganti password lewat hash yang dibuat
  dari stdin (tidak pernah di argumen proses) dan mengakhiri semua sesi akun.
- Login GitHub hanya untuk username di `ARVEDEPLOY_GITHUB_ALLOWED_LOGINS`
  (kosong = tidak ada yang diizinkan). Isinya `username:ID`, dan yang dicocokkan
  adalah ID-nya, karena username bisa berpindah pemilik. Username tanpa ID masih
  diterima, kecuali username itu sudah dipakai akun lain di panel.

## 5. Secret management
- Enkripsi secret saat tersimpan dengan key encryption terpisah.
- Master key disimpan di `/etc/arvedeploy/arvedeploy.env` dengan mode `0640`, owner `root:arvedeploy`; hanya service control plane yang dapat membacanya.
- Token GitHub dengan scope minimum dan masa berlaku singkat.
- Token koneksi GitHub disimpan hanya sebagai ciphertext AES-256-GCM di
  `github_connections`; API hanya mengembalikan account dan timestamp.
- Token didekripsi sesaat sebelum checkout dan diteruskan ke git lewat
  environment config, bukan argumen proses atau URL. File token mode `0600`
  berada di bawah `/var/lib/arvedeploy/builds`, dihapus setelah checkout, dan
  tidak pernah ditulis ke log atau audit metadata.
- Redaksi log dan error response.
- Rotasi credential dan prosedur revoke.
- Jangan commit `.env`, token, private key, dump DB, atau file konfigurasi produksi.

## 6. Artifact security
- Verifikasi checksum dan asal pipeline.
- Batas ukuran, file count, decompression ratio, dan waktu ekstraksi.
- Tolak path traversal, symlink escape, hardlink, device node, dan file tidak diizinkan.
- Ekstrak non-root di staging.
- Jangan menjalankan hook/script artifact sebagai root.
- Artifact tidak boleh mengubah konfigurasi Nginx atau systemd secara langsung.
- Output source build menjalani validasi yang sama sebelum dipaketkan; symlink,
  special file, dan output di luar workspace ditolak. Batas ukuran dan jumlah
  file berlaku pada staging dan archive.

## 7. Terminal per proyek
Tab Terminal di halaman proyek membuka shell untuk satu proyek native.
- Hanya owner server (role owner, scope global). Admin dan owner per proyek tidak bisa.
- Shell dibuka lewat helper root `arvedeploy-runtime shell` sebagai unit systemd sementara `arvedeploy-term-*`, dengan identitas dan sandbox yang sama dengan aplikasinya: `DynamicUser` di grup proyek, `NoNewPrivileges`, tanpa capability, `ProtectSystem=strict`, `PrivateDevices`, `MemoryMax=512M`, `TasksMax=256`, `RuntimeMaxSec=1h`. Tanpa root dan tanpa sudo.
- Working directory adalah release aktif dan hanya bisa dibaca; yang bisa ditulis hanya `/var/lib/arvedeploy/apps/<key>` (HOME) dan cache proyek. Environment proyek ditulis ke file 0600 per sesi dan dihapus saat sesi selesai.
- Koneksi WebSocket memakai cookie sesi dan wajib Origin yang sama dengan alamat panel (cookie juga `SameSite=Lax`).
- Idle timeout 10 menit, batas sesi 30 menit, ditutup saat logout atau saat sesi login berakhir (dicek tiap 30 detik), satu terminal sekaligus per server.
- Audit log mencatat `terminal.open` dan `terminal.close` (proyek, release, alasan, durasi). Ketikan tidak direkam.
- Akses jaringan sama dengan aplikasinya, termasuk batas localhost di 7.1; belum ada allowlist egress.

## 7.1 Isolasi runtime native
- Artifact tidak pernah dieksekusi oleh worker sebagai `arvedeploy` atau root.
- Setiap release berjalan sebagai transient systemd unit dengan
  `DynamicUser=yes`, sehingga setiap aplikasi mendapat UID transient sendiri.
- Identitas bersama hanya **group per project** `arvedeploy-app-<key>`; tidak ada
  lagi user/group bersama `arvedeploy-apps` untuk runtime. Aplikasi A tidak
  dapat membaca release aplikasi B.
- Release code bersifat **read-only** (`ReadOnlyPaths`). Writable state dan cache
  berada di `/var/lib/arvedeploy/apps/<key>` dan
  `/var/cache/arvedeploy/apps/<key>` (owner `root:<group project>`, mode
  `0770`) lewat `ReadWritePaths`, terpisah dari release.
- Sandbox: `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`,
  `ProtectKernelTunables`, `ProtectKernelModules`, `ProtectControlGroups`,
  `RestrictSUIDSGID`, `CapabilityBoundingSet=`, `RestrictNamespaces`,
  `PrivateDevices`, `PrivateIPC`, `RemoveIPC`, `LockPersonality`,
  `RestrictRealtime`, `RestrictAddressFamilies`, `ProtectProc=invisible`.
- Resource limit: `MemoryMax=512M`, `CPUQuota=80%`, `TasksMax=256`,
  `Restart=always`.
- Setiap release berjalan sebagai UID berbeda; data yang harus dipakai release
  berikutnya dibagi lewat ACL default untuk group project (bukan setgid, yang
  ditolak `RestrictSUIDSGID`), dengan `UMask=0007`.
- Port aplikasi (`30000–39999`) hanya menerima koneksi dari loopback:
  `arvedeploy-firewall.service` (nftables, tabel `inet arvedeploy`) menolak
  koneksi masuk baru dari luar tanpa mengubah ufw atau aturan lain.
- Lewat loopback, proses `DynamicUser` (aplikasi, build, terminal; UID
  61184–65519) hanya bisa membuka port 53, 80, 443, 3306, 5432, 6379, port yang
  ditambah dengan `arvedeploy loopback allow PORT`, dan port yang proses
  pendengarnya memakai UID yang sama. API panel, SSH, dan aplikasi project lain
  ditolak. Aturannya berlaku per UID, jadi service `DynamicUser` lain di server
  itu ikut dibatasi. Unix socket tidak dibatasi.
- Deploy, rollback, restart, dan re-apply domain/TLS memakai advisory lock
  PostgreSQL per project agar tidak saling menimpa konfigurasi Nginx.
- Environment aplikasi ditulis mode `0600` di luar release directory; user
  aplikasi tidak dapat membacanya. Variabel `ARVEDEPLOY_*` ditolak. `HOME`
  dihapus dari `EnvironmentFile` agar tidak menimpa state dir helper.
- Aset static (`react-static`) sengaja world-readable karena disajikan Nginx;
  release native tetap privat per project.
- Laravel/WordPress: release read-only; `wp-config.php`, launcher, dan file
  konfigurasi build menjawab 404; upload WordPress disajikan sebagai file biasa
  (tidak dieksekusi); instal/ubah plugin dari wp-admin dimatikan.
- Database MariaDB per project: user `arv_<key>` hanya punya akses ke
  database-nya sendiri dari localhost; password acak, dikirim lewat stdin,
  disimpan terenkripsi sebagai env var. MariaDB listen hanya di localhost.
- Aplikasi tidak mendapat akses ke Docker socket, DSN database, master key,
  webhook secret, atau file control plane.

## 7.2 Privilege escalation
- Sudoers hanya mengizinkan `arvedeploy-api nginx-site`, wrapper Certbot, helper runtime, helper build, `arvedeploy-toolchain`
  (status/ensure/install), `arvedeploy-db create`, dan `arvedeploy-github
  apply` dengan argumen yang divalidasi.
- `/opt/arvedeploy/arvedeploy-api files` (file manager) hanya bekerja di
  `/var/lib/arvedeploy/apps/<key>` dengan key tervalidasi. Setiap komponen
  path dibuka dengan `openat(O_NOFOLLOW)`, jadi symlink buatan aplikasi tidak
  bisa membawa operasi keluar folder; file maksimal 50 MB, upload ditulis ke
  file sementara lalu di-rename (ukuran harus sama dengan `Content-Length`).
  Endpoint butuh izin `project:update` dan dicatat di audit log.
- Cadangkan, pulihkan, ganti password, dan pindah database PostgreSQL hanya
  untuk pemilik server, berjalan sebagai user `arvedeploy` dengan kredensial
  database project (bukan superuser). Password dikirim ke `pg_dump`/`psql`
  lewat environment proses, bukan argumen. Skrip `pg_dump` hanya dijalankan
  `psql` bila memakai `\restrict` (CVE-2025-8714). File cadangan bermode 0600
  di `/var/lib/arvedeploy/db-backups` dan tidak terenkripsi.
- Backup ke Google Drive berjalan sebagai root lewat timer, di luar sudoers
  user `arvedeploy`. Yang diunggah hanya arsip terenkripsi; izinnya
  `drive.file` (hanya file buatan ARVEDEPLOY).
- Alamat database luar dibaca dari env terenkripsi saat cadangan berjalan; kata
  sandinya diberikan ke `pg_dump` lewat environment, bukan argumen, dan disensor
  dari pesan galat. Uji pulih memuat dump sebagai user sementara tanpa hak
  istimewa, sehingga isi dump tidak bisa bertindak sebagai superuser.
- `arvedeploy-github apply` hanya menyimpan GitHub App yang baru dibuat dari
  tombol "Hubungkan GitHub": semua nilai dicek ketat (tanpa kutip/spasi/baris
  baru), private key diverifikasi dengan `openssl`, dan helper menolak bila
  app sudah terpasang (mengganti app hanya lewat `arvedeploy disconnect
  github` sebagai root). State manifest sekali pakai, terikat ke user, berlaku
  satu jam.
- `arvedeploy-certbot` hanya menerima `certonly --webroot` untuk domain/email
  valid; `--config`, hook, plugin, path alternatif, CSR, dan wildcard ditolak.
- `arvedeploy-runtime` hanya menerima unit `arvedeploy-app-*`, release di bawah
  `/var/lib/arvedeploy/releases`, entrypoint relatif yang executable, port
  1024–65535, env file mode `0600/0640`, dan log di bawah releases root. Helper
  menurunkan project dari path release, membuat group `arvedeploy-app-<key>`,
  dan menetapkan permission release/state/cache sendiri.
- `arvedeploy-build` hanya menerima `resolve`, `checkout`, `run`, dan
  `cleanup`; URL wajib `https://github.com/<owner>/<repo>.git`, SHA 40 hex,
  workspace di bawah `/var/lib/arvedeploy/builds`, output dir/build target
  relatif dan aman, serta preset yang didukung (React/Vite, Go, Next.js,
  Laravel, WordPress) dengan perintah tetap. Tidak ada shell bebas.
- Build berjalan sebagai `DynamicUser` sementara (UID baru per build) dalam
  transient systemd unit dengan `NoNewPrivileges`, `ProtectSystem=strict`,
  `ProtectHome`, `PrivateTmp`, `RestrictSUIDSGID`, `ReadWritePaths` hanya
  workspace, direktori state ARVEDEPLOY disembunyikan, dan cgroup limit.
- `arvedeploy-toolchain` hanya memasang Go, Node.js, PHP (versi tetap,
  diverifikasi SHA-256) dan MariaDB (paket Ubuntu bertanda tangan); inti
  WordPress diverifikasi per file ke checksum api.wordpress.org.
- `arvedeploy-api nginx-site` adalah satu-satunya jalan API dan worker mengubah
  Nginx. Helper root ini menerima satu permintaan JSON (project, hostname, port,
  jenis, TLS, maintenance), memeriksa setiap nilai, menyusun sendiri isi
  konfigurasi di `/etc/nginx/arvedeploy.d` (milik root), lalu menjalankan
  `nginx -t` dan reload, dengan rollback bila gagal. `nginx -t` berjalan sebagai
  unit systemd singkat tersendiri (`arvedeploy-nginx-check-*`), di luar sandbox
  API dan worker, karena Nginx perlu membuka berkas PID-nya. Perintahnya tetap
  dan ditulis di helper; user `arvedeploy` tidak bisa menjalankan `systemd-run`
  atau `nginx` sendiri. Unit API dan worker tidak lagi punya akses tulis ke
  `/run/nginx.pid`, `/var/log/nginx`, dan `/var/lib/nginx`.
- API dan worker tidak punya akses tulis ke `/etc/nginx`, `/etc/letsencrypt`, `/var/lib/letsencrypt`,
  `/var/www/certbot`, atau `/var/log/letsencrypt`. Certbot berjalan sebagai root
  lewat wrapper terbatas.
- Tidak ada akses sudo generik (`ALL=(ALL) NOPASSWD: ALL`).

## 8. Host hardening
- Service account non-root.
- systemd sandboxing (NoNewPrivileges, ProtectSystem, ProtectHome, PrivateTmp, capability bounding) setelah kompatibilitas diuji.
- PostgreSQL bind lokal/private.
- Firewall hanya membuka ingress perlu.
- SSH hardening tidak boleh mengunci operator keluar.
- Patch OS dan dependency terjadwal.
- Backup terenkripsi dan offsite.

## 9. Network & SSRF
- Jangan fetch URL arbitrary dari project tanpa validasi.
- Block loopback, link-local, private metadata endpoints, dan internal control-plane ranges untuk fetcher.
- Revalidate DNS dan redirect target.
- Webhook signature diverifikasi atas raw body.

## 10. Incident response
1. Isolasi project/session atau credential yang terdampak.
2. Revoke token dan rotasi secret.
3. Simpan audit/log yang relevan tanpa mengubah bukti.
4. Periksa host, container, artifact, dan akses jaringan.
5. Restore dari backup bersih jika integritas host diragukan.
6. Dokumentasikan dampak, root cause, dan mitigasi.

## 11. Security reporting
Laporkan kerentanan secara privat kepada maintainer sebelum publikasi detail. Jangan sertakan secret pengguna dalam laporan. Tetapkan alamat security contact sebelum repository dibuka untuk publik.

## 12. Runtime mode dan isolasi build (2026-12-06)

- Production **wajib** `ARVEDEPLOY_RUNTIME_MODE=systemd`. Mode `process`
  menjalankan kode tenant sebagai user control plane sehingga dapat membaca
  master key, DSN, webhook secret, dan token GitHub. Mode `process` hanya
  diizinkan bila operator menyetel `ARVEDEPLOY_ALLOW_PROCESS_RUNTIME=1`
  (dipakai deployment container yang memang menjalankan proses di dalam
  container).
- Build workspace tidak pernah world-readable/writable. Setelah build, helper
  menyerahkan workspace ke worker (`SUDO_UID`) dengan mode `0750`/`0640`.
- Token file wajib bukan symlink, bukan hardlink, mode `0600/0640`, dan
  dimiliki root/worker/invoker.
- Nilai environment aplikasi menolak `'`, `"`, dan `\` agar tidak dapat
  menggabungkan baris pada `EnvironmentFile=` systemd.
- Unit aplikasi dan build memakai `CapabilityBoundingSet=`,
  `RestrictNamespaces`, `PrivateDevices`, `PrivateIPC`, `RemoveIPC`,
  `LockPersonality`, `RestrictRealtime`, dan `RestrictAddressFamilies`.
- Rollback dan log stream mengembalikan 404 seragam untuk deployment di luar
  tenant; audit endpoint hanya untuk owner.
