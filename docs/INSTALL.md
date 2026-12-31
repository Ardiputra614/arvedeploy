# Installation & Installer Design

## 1. Status
Dokumen ini menjelaskan perilaku `scripts/install.sh`. Installer membangun backend dan dashboard dari source bila binary belum tersedia, dan aman dijalankan ulang untuk update. Langkah singkat ada di [INSTALLATION.md](../INSTALLATION.md).

## 2. Target
- Ubuntu Server LTS 64-bit yang masuk daftar dukungan release.
- Baseline: 1 vCPU, RAM 2 GB, SSD 40 GB.
- Akses root/sudo dan koneksi internet.
- DNS domain diarahkan ke IP VPS untuk SSL otomatis.

## 3. Alamat panel
- **Instalasi baru (default):** panel di port sendiri yang dipilih acak, dengan kode masuk 8 karakter: `http://IP:PORT/kode`. Tanpa kode, semua URL panel menjawab 404. Port 80 hanya melayani domain aplikasi. Diatur oleh `arvedeploy-panel` / `arvedeploy panel ...`; pengaturan disimpan di `/etc/arvedeploy/panel.env` (0600).
- **Upgrade dari versi lama:** panel tetap di port 80 sampai operator menjalankan `arvedeploy panel port random`.
- `--panel-port PORT|random|classic` memilih saat instalasi; `classic` = panel di port 80 tanpa kode masuk.
- Webhook GitHub (`/api/v1/webhooks/`) tidak memerlukan kode masuk karena diverifikasi signature.
- `--domain` menjadi origin canonical (cookie, OAuth callback, webhook URL). Login GitHub lewat redirect web membutuhkan origin HTTPS; tanpa HTTPS gunakan device flow.
- Bila `ufw` aktif, port panel dibuka otomatis; firewall cloud/security group harus dibuka manual.

## 4. SSL otomatis
- Pasang Certbot/plugin Nginx atau ACME client yang dipilih dan dipin.
- Minta hostname dashboard hanya setelah validasi DNS A/AAAA dan port 80.
- Buat konfigurasi Nginx HTTP challenge, terbitkan sertifikat, lalu aktifkan HTTPS.
- Redirect domain HTTP ke HTTPS setelah sertifikat valid.
- Uji renewal timer dan konfigurasi `nginx -t`.
- Jika domain belum tersedia, selesaikan instalasi dalam mode IP/HTTP dan tampilkan instruksi mengaktifkan domain/SSL nanti.
- Jangan mencoba menerbitkan sertifikat Let's Encrypt untuk alamat IP biasa.

## 5. Tahapan installer
1. Parse opsi dan tampilkan ringkasan perubahan.
2. Cek root, OS, arsitektur, CPU, RAM, disk, DNS, port, dan koneksi.
3. Cek apakah instalasi lama ada; backup konfigurasi sebelum upgrade.
4. Buat user/group sistem `arvedeploy` tanpa shell login.
5. Buat direktori dengan ownership dan permission minimum.
6. Instal Nginx, PostgreSQL, dan utilitas yang dibutuhkan. Docker Engine hanya dipasang jika preset yang membutuhkannya dipilih.
7. Konfigurasi PostgreSQL lokal, role database, dan password acak.
8. Pasang binary/dashboard release yang checksum/signature-nya diverifikasi.
9. Buat environment file mode 0600 dan secret acak.
10. Jalankan migration dengan backup metadata terlebih dahulu.
11. Buat systemd unit API/worker, helper runtime (`arvedeploy-runtime`), helper build (`arvedeploy-build`), helper Certbot, sudoers allowlist, direktori build, dan Nginx site khusus ARVEDEPLOY.
12. Aktifkan firewall hanya untuk port yang diperlukan; jangan mengubah SSH tanpa persetujuan.
13. Konfigurasikan domain/SSL bila DNS valid.
14. Start service dan jalankan health check.
15. Hapus password bootstrap dari file env setelah akun owner terbentuk, lalu cetak ringkasan: alamat panel (IP dan domain), email owner, password (hanya di terminal, tidak di log installer), dan perintah `arvedeploy` berikutnya.

## 6. Instalasi satu command

Installer dapat dijalankan langsung dari GitHub tanpa clone:

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/arvedeploy/main/scripts/install.sh | sudo bash
```

Installer menanyakan email dan password owner lewat terminal. Tanpa pertanyaan:

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/arvedeploy/main/scripts/install.sh \
  | sudo bash -s -- --non-interactive --yes \
      --admin-email admin@example.com --admin-password 'password-minimal-12'
```

Saat dijalankan lewat pipe, installer mendeteksi bahwa source belum ada, meng-clone
branch `main` secara shallow ke direktori sementara, lalu menjalankan ulang dirinya
dari salinan tersebut. Prompt tetap membaca `/dev/tty`, sehingga `curl | sudo bash`
tidak menggantung menunggu stdin.

Preflight tanpa perubahan (tidak perlu root):

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/arvedeploy/main/scripts/install.sh \
  | bash -s -- --dry-run
```

`--dry-run` menampilkan OS, disk, status Nginx/PostgreSQL, port yang terpakai,
keberadaan instalasi lama, dan file konfigurasi yang akan ditulis, lalu keluar
tanpa menyentuh host.

Toolchain lain (PHP lewat FrankenPHP + Composer, dan MariaDB) tidak dipasang saat instalasi; `arvedeploy-toolchain` memasangnya otomatis saat build atau database pertama membutuhkannya, atau manual lewat `arvedeploy toolchain install NAME`.

Installer memastikan toolchain source build selalu tersedia. Jika `Go 1.27+`
atau `Node.js 18+` tidak memenuhi syarat, installer mengunduh toolchain resmi
yang dipin (`Go 1.27.5`, `Node.js 20.18.1`) ke `/opt/arvedeploy-toolchain`,
memverifikasi SHA-256, dan memakainya untuk build backend, dashboard, dan
deployment dari source. Toolchain sistem yang dipakai aplikasi lain tidak
diubah.

Jika VPS offline atau hanya memakai artifact upload (build di CI eksternal),
gunakan `--skip-toolchain`. Installer tidak mengunduh Go/Node; source build
akan gagal sampai toolchain dipasang manual, tetapi deployment artifact tetap
berjalan. Backend/dashboard tetap dibangun bila binary/dist belum ada dan
toolchain sistem tersedia.

Versi pin berada di `scripts/install.sh` (`GO_VERSION_PIN`,
`NODE_VERSION_PIN`). Repo yang membutuhkan versi lebih baru harus menaikkan
pin atau memasang toolchain yang cocok; build memakai `GOTOOLCHAIN=local`
sehingga tidak mengunduh toolchain otomatis saat build.

Source alternatif dapat diatur lewat environment:

```bash
ARVEDEPLOY_REPO_URL=https://github.com/org/fork.git ARVEDEPLOY_INSTALL_REF=release \
  sudo -E bash scripts/install.sh --domain deploy.example.com --admin-email admin@example.com
```

## 7. Opsi CLI
```text
--domain deploy.example.com
--access both|domain|ip
--ssl auto|manual|off
--release-version VERSION
--admin-email EMAIL
--admin-password PASS
--panel-port PORT|random|classic
--acme-email EMAIL
--non-interactive
--skip-docker
--yes
--dry-run
--skip-toolchain
```
Nilai default: `--access both`, `--ssl auto`. Opsi `--yes` tidak boleh melewati pemeriksaan keselamatan atau menghapus data. Installer menolak port 8080 yang sudah dipakai service lain dan domain yang sudah diklaim vhost Nginx lain (selain `arvedeploy.conf`).

## 8. Idempotency dan failure handling
- Aman dijalankan ulang; jangan membuat database/user duplikat.
- Gunakan file lock installer.
- Simpan log installer dengan permission terbatas dan redaksi secret.
- Backup config sebelum modifikasi.
- Jika langkah gagal, hentikan proses dan tampilkan langkah pemulihan.
- Jangan menghapus database, release, atau konfigurasi lama saat rollback installer.
- Jangan menonaktifkan firewall/SSH security secara otomatis.

## 9. Upgrade
- `arvedeploy update [BRANCH]`: clone versi terbaru ke direktori sementara lalu menjalankan installer dengan `--yes`.
- Pengaturan panel (`panel.env`), file env, database, dan data aplikasi dipertahankan; migration dijalankan ulang secara idempotent.
- Backup dulu (`arvedeploy backup`). Prosedur lengkap: [UPGRADE.md](UPGRADE.md).

## 10. Uninstall
Perintah: `arvedeploy uninstall` atau `arvedeploy uninstall --purge-data` (sama dengan `sudo ./scripts/uninstall.sh [--purge-data]` dari folder repo; diminta mengetik `UNINSTALL`).

Toolchain Go/Node.js/PHP di `/opt/arvedeploy-toolchain` dipertahankan kecuali `--purge-data`. `--purge-data` juga menghapus database PostgreSQL `arvedeploy` (akun, project, secret). MariaDB (paket dan database `arv_*`) dan server PostgreSQL sendiri tidak dihapus karena bisa dipakai hal lain di server.

`uninstall.sh` default hanya menghapus service, binary, helper, sudoers allowlist, dan konfigurasi Nginx milik ARVEDEPLOY (dashboard vhost, include snippet, dan site `proj_*.conf` di `/etc/nginx/arvedeploy.d`). Data PostgreSQL, backup, release aplikasi, state/cache, dan konfigurasi `/etc/arvedeploy` dipertahankan kecuali operator secara eksplisit memilih `--purge-data` dan mengonfirmasi daftar path yang akan dihapus. Uninstaller menjalankan `nginx -t` sebelum reload dan tidak menghapus default site atau vhost lain.

## 11. Port default
- Panel: port acak (atau pilihan operator) di Nginx, dengan kode masuk.
- TCP 80/443: Nginx untuk domain aplikasi.
- API `127.0.0.1:8080`: hanya lokal, di belakang Nginx.
- Aplikasi `30000–39999`: hanya loopback; `arvedeploy-firewall.service` (nftables) menolak koneksi masuk dari luar.
- PostgreSQL dan MariaDB: localhost only.
- SSH: tidak diubah.

## 12. Validasi pasca-instalasi
- `arvedeploy status`: API, worker, Nginx, PostgreSQL, firewall aktif dan health check OK.
- `arvedeploy health`: tiap bagian dan tiap website, satu per satu.
- `arvedeploy info` menampilkan alamat panel; membuka alamat itu menampilkan login, sementara alamat tanpa kode menjawab 404.
- `/etc/arvedeploy/arvedeploy.env` tidak lagi berisi `ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD`.
- `systemctl is-active arvedeploy-api` dan worker.
- `nginx -t` dan status Nginx.
- PostgreSQL menerima koneksi lokal dengan role aplikasi.
- `/healthz` API sukses.
- Dashboard dapat diakses via IP dan domain yang dikonfigurasi.
- TLS valid hanya jika sertifikat benar-benar terbit.
- Tidak ada port database/API internal yang terbuka publik.
- `arvedeploy-runtime` dan `arvedeploy-build` terpasang di `/usr/local/sbin`
  dan hanya dapat dijalankan oleh user `arvedeploy` lewat sudo dengan argumen
  tervalidasi.
- `/var/lib/arvedeploy/builds` ada dan hanya dapat diakses ARVEDEPLOY; setiap
  build berjalan sebagai `DynamicUser` sementara.
- `/etc/nginx/arvedeploy.d` ada, dimiliki `root:arvedeploy`, mode `0750`,
  dan `/etc/nginx/conf.d/arvedeploy-sites.conf` meng-include
  `/etc/nginx/arvedeploy.d/*.conf`.
- Toolchain `go` dan `npm` dapat dieksekusi dari PATH helper build
  (`/opt/arvedeploy-toolchain/{go,node}/bin` atau toolchain sistem yang
  memenuhi syarat).
- Deploy pertama (React/Vite, Go, Next.js, Laravel, atau WordPress)
  menghasilkan unit `arvedeploy-app-*` dengan `DynamicUser=yes`,
  `SupplementaryGroups=arvedeploy-app-<key>`, `ReadOnlyPaths` untuk release,
  dan batas cgroup aktif.
- Aplikasi tidak dapat membaca `/etc/arvedeploy/arvedeploy.env` atau release
  project lain.
- Build dari source tidak dapat menulis di luar workspace build dan tidak dapat
  membaca environment control plane.
- `--domain` divalidasi sebagai hostname sebelum perubahan apa pun; nilai tidak
  valid ditolak bahkan pada `--dry-run`.
- `ARVEDEPLOY_RUNTIME_MODE=systemd` disetel installer. Jangan mengubah ke
  `process` pada host native; bila terpaksa (container), set
  `ARVEDEPLOY_ALLOW_PROCESS_RUNTIME=1` dan pahami risikonya.
