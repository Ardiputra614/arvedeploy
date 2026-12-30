# Installation

Panduan langkah demi langkah memasang ARVEDEPLOY di VPS. Detail installer,
semua opsi, dan perilaku idempotensi ada di [docs/INSTALL.md](docs/INSTALL.md).

## Prasyarat

- Ubuntu Server 22.04/24.04 LTS 64-bit (x86_64 atau arm64).
- Minimal 1 vCPU, RAM 2 GB, disk 40 GB. Aktifkan swap bila membangun Next.js
  atau Laravel di RAM 2 GB.
- Akses root/sudo dan internet.
- Untuk domain dan HTTPS: DNS A/AAAA mengarah ke VPS dan port 80/443 terbuka.

## 1. Cek dulu tanpa mengubah server (opsional)

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/arvedeploy/main/scripts/install.sh \
  | bash -s -- --dry-run
```

`--dry-run` hanya membaca kondisi server dan mencetak rencana, tanpa membuat
user, database, layanan, atau konfigurasi Nginx.

## 2. Instalasi

```bash
git clone https://github.com/Ardiputra614/arvedeploy.git
cd arvedeploy
sudo ./scripts/install.sh
```

atau satu baris:

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/arvedeploy/main/scripts/install.sh | sudo bash
```

Installer menanyakan email dan password owner (Enter = password dibuat
otomatis). Untuk instalasi tanpa pertanyaan:

```bash
sudo ./scripts/install.sh --non-interactive --yes \
  --admin-email kamu@email.com --admin-password 'password-minimal-12'
```

Opsi yang sering dipakai:

| Opsi | Keterangan |
|---|---|
| `--admin-email EMAIL` | Akun owner pertama. |
| `--admin-password PASS` | Minimal 12 karakter; tanpa ini ditanyakan atau dibuat acak. |
| `--panel-port PORT\|random\|classic` | Port panel. Default instalasi baru: port acak dengan kode masuk. |
| `--domain HOST` | Domain panel (opsional). |
| `--acme-email EMAIL` | Email Let's Encrypt untuk HTTPS. Bisa juga diisi nanti di dashboard: **Pengaturan > HTTPS**. |
| `--ssl auto\|manual\|off` | Penerbitan sertifikat. |
| `--skip-toolchain` | Jangan unduh Go/Node saat instalasi (dipasang otomatis saat build butuh). |
| `--non-interactive` | Tanpa pertanyaan; nilai wajib lewat opsi. |
| `--yes` | Lewati konfirmasi. |

Installer akan:

1. Memeriksa OS, arsitektur, disk, RAM, port, DNS, dan instalasi lama.
2. Memasang Nginx, PostgreSQL, Certbot, nftables, dan utilitas dasar.
3. Membuat database ARVEDEPLOY dan menjalankan migration secara idempotent.
4. Memasang API, worker, dashboard, helper (`arvedeploy-runtime`,
   `arvedeploy-build`, `arvedeploy-toolchain`, `arvedeploy-db`,
   `arvedeploy-panel`, `arvedeploy-certbot`) dan allowlist sudoers.
5. Memasang perintah `arvedeploy`.
6. Membuat `/etc/arvedeploy/arvedeploy.env` dengan secret acak.
7. Menyiapkan panel di port sendiri dengan kode masuk acak, firewall port
   aplikasi, `nginx -t`, reload, lalu menyalakan layanan.
8. Menampilkan alamat panel, email, dan password di akhir, lalu menghapus
   password dari file env.

Installer tidak menghapus database, release, atau vhost milik aplikasi lain.

## 3. Setelah instalasi

```bash
arvedeploy status          # semua layanan aktif dan health check OK
arvedeploy info            # alamat panel
arvedeploy connect github  # hubungkan GitHub App
```

Lalu di panel:

1. Login sebagai owner (atau dengan GitHub setelah terhubung).
2. Buat project dari repository: React/Vite, Go, Next.js, Laravel, atau WordPress.
3. Tambahkan domain (HTTPS otomatis) atau `arvedeploy domain apps sslip`.
4. Push ke branch project, pantau deploy, lalu coba rollback.

Memakai Cloudflare di depan server? Ikuti urutan DNS dan SSL di
[README, Di belakang Cloudflare](README.md#%EF%B8%8F-di-belakang-cloudflare).

## 4. Update, backup, uninstall

- Update: `arvedeploy update`. Lihat [docs/UPGRADE.md](docs/UPGRADE.md).
- Backup/restore: `arvedeploy backup`, `arvedeploy restore FILE`. Lihat
  [docs/BACKUP_RESTORE.md](docs/BACKUP_RESTORE.md).
- Uninstall: `arvedeploy uninstall` mempertahankan database, release, data
  aplikasi, backup, dan toolchain; `arvedeploy uninstall --purge-data` ikut
  menghapus data, database `arvedeploy`, dan toolchain Go/Node.js/PHP. MariaDB
  dan server PostgreSQL tidak dihapus.
