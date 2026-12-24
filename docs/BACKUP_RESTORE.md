# Backup, Restore, dan Recovery

Cara cepat:

```bash
arvedeploy backup                               # menanyakan passphrase
arvedeploy restore --verify FILE                # cek arsip tanpa mengubah apa pun
arvedeploy restore FILE                         # pulihkan
```

`arvedeploy backup` dan `arvedeploy restore` menjalankan `backup.sh` dan
`restore.sh` (terpasang di `/usr/local/share/arvedeploy/`, sumbernya di
`scripts/`). Untuk otomatisasi, berikan passphrase lewat
`ARVEDEPLOY_BACKUP_PASSPHRASE` (lihat bagian 5).

## Cakupan backup

Backup berisi:

- `metadata.dump` — `pg_dump -Fc` database control plane `arvedeploy`.
- `etc_arvedeploy/` — seluruh `/etc/arvedeploy`, termasuk environment file dan
  secret control plane.
- `active_releases.txt` — daftar symlink `current` release aktif.
- `apps_state.tar.gz` — state aplikasi di `/var/lib/arvedeploy/apps`: upload
  WordPress, storage dan SQLite Laravel, `APP_KEY`/salt yang dibuat otomatis.
  Kepemilikan file disimpan numerik.
- `mariadb_apps.sql` dan `mariadb_users.sql` — database MariaDB project
  (`arv_*`) beserta user dan grant-nya, bila MariaDB terpasang. Database lain di
  server MariaDB tidak ikut.
- `postgres_apps/` — database PostgreSQL project (`arv_*`, satu `pg_dump -Fc`
  per database) dan `roles.sql` berisi user-nya beserta hash password, sehingga
  `DATABASE_URL` tetap berlaku setelah restore.

Backup **tidak** berisi:

- Artifact/release aplikasi di `/var/lib/arvedeploy/releases`.
- Source build workspace di `/var/lib/arvedeploy/builds`.
- Database aplikasi di server lain (yang diisi sendiri lewat `DB_*`).
- Sertifikat di `/etc/letsencrypt` (dikelola Certbot; backup terpisah).
- Log dan cache.

Konsekuensinya, restore tidak memulihkan kode aplikasi. Release harus masih ada
di disk atau di-deploy ulang dari Git/artifact (push ulang atau tombol Deploy).

## 1. Membuat backup

```bash
arvedeploy backup
```

Perilaku script:

- Membuat `/var/backups/arvedeploy` mode `0700` bila belum ada.
- Menulis arsip `arvedeploy-backup-<UTC timestamp>.tar.gz.enc` mode `0600`.
- Mengenkripsi dengan AES-256-CBC + PBKDF2 via `openssl enc`.
- Menghapus arsip lebih lama dari 7 hari.
- Menghapus direktori kerja sementara saat selesai.

Passphrase tidak disimpan oleh script. Simpan di password manager dan siapkan
prosedur pemulihan bila passphrase hilang; tanpa passphrase arsip tidak dapat
dibuka.

Lokasi dapat diubah:

```bash
sudo ARVEDEPLOY_BACKUP_DIR=/mnt/backup/arvedeploy arvedeploy backup
```

## 2. Verifikasi backup

Cek arsip tanpa mengubah apa pun:

```bash
arvedeploy restore --verify /var/backups/arvedeploy/arvedeploy-backup-<timestamp>.tar.gz.enc
```

Mode `--verify` mendekripsi arsip ke direktori sementara, memastikan
`metadata.dump` bisa dibaca `pg_restore`, lalu menampilkan jumlah tabel, file
konfigurasi, file state aplikasi, serta database MariaDB dan PostgreSQL project. Database dan `/etc/arvedeploy` tidak disentuh. Lakukan ini secara
berkala, karena backup yang tidak pernah dicek belum tentu bisa dipulihkan.

Passphrase minimal 12 karakter. Backup memeriksa hasil `pg_dump` sebelum
mengenkripsi dan menulis arsip secara atomik, sehingga arsip yang terpotong
tidak pernah terlihat seperti arsip valid.

## 3. Restore

Restore menimpa database ARVEDEPLOY, `/etc/arvedeploy`, state aplikasi, serta
database MariaDB dan PostgreSQL project.

```bash
arvedeploy restore /var/backups/arvedeploy/arvedeploy-backup-<timestamp>.tar.gz.enc
```

Perilaku script:

1. Mendekripsi dan memeriksa arsip lebih dulu. Passphrase salah atau arsip
   rusak berhenti di sini tanpa mengubah apa pun.
2. Menghentikan `arvedeploy-worker` dan `arvedeploy-api`.
3. Menjalankan `pg_restore --clean --if-exists --single-transaction`. Bila ada
   langkah yang gagal, seluruh restore database dibatalkan.
4. Menyalin isi `etc_arvedeploy/` ke `/etc/arvedeploy/`.
5. Bila ada: menghentikan proses aplikasi, mengganti isi
   `/var/lib/arvedeploy/apps` dengan state dari arsip, dan memuat database
   MariaDB project (MariaDB dipasang dulu bila belum ada). Database PostgreSQL
   project dibuat ulang dari arsip bersama user dan hak aksesnya.
6. Menyalakan kembali API dan worker, juga ketika langkah sebelumnya gagal.

Setelah worker menyala, release aktif setiap project (Go, Next.js, Laravel,
WordPress) dijalankan ulang dan Nginx diarahkan ulang secara otomatis. Bila
backup berasal dari versi yang lebih lama, jalankan `arvedeploy update` agar
migration baru diterapkan.

Variabel opsional: `ARVEDEPLOY_DB_NAME` (default `arvedeploy`),
`ARVEDEPLOY_ETC_DIR` (default `/etc/arvedeploy`), `ARVEDEPLOY_BACKUP_DIR`,
`ARVEDEPLOY_BACKUP_RETENTION_DAYS` (default 7).

Alur backup → verify → passphrase salah → restore (termasuk state aplikasi dan
kepemilikan file) diuji oleh `scripts/ci/backup-restore-e2e.sh` dengan PostgreSQL
sungguhan.

Setelah restore:

```bash
arvedeploy status
sudo nginx -t
```

Login dan cek daftar project, membership, domain, serta satu deployment.
Jika API gagal start, periksa `journalctl -u arvedeploy-api` dan pastikan
environment file serta master key berasal dari backup yang sama dengan database.

## 4. Recovery skenario umum

### Database rusak, konfigurasi masih baik

1. Backup konfigurasi saat ini bila masih bisa dibaca.
2. Restore arsip terbaru yang tervalidasi.
3. Jalankan migration installer bila versi binary lebih baru.
4. Health check dan login.

### Konfigurasi hilang, database masih baik

1. Jalankan ulang installer untuk membuat ulang `/etc/arvedeploy` dan unit.
2. Jangan menjalankan `pg_restore` bila database masih sehat.
3. Jika master key berubah, token GitHub dan env var terenkripsi lama tidak
   dapat didekripsi; restore master key dari backup atau hubungkan ulang GitHub
   dan masukkan ulang env var.

### Release aplikasi hilang

1. Pastikan metadata project masih ada.
2. Deploy ulang commit yang sama dari Git atau upload artifact.
3. Jangan mengandalkan backup metadata untuk memulihkan kode aplikasi.

### Passphrase hilang

Arsip tidak dapat dipulihkan. Gunakan backup database eksternal bila tersedia,
atau mulai dari metadata baru dan deploy ulang aplikasi.

## 5. Retensi dan otomatisasi

- Retensi default 7 hari. Sesuaikan dengan kebijakan dan kapasitas disk.
- **Otomatis ke Google Drive:** `sudo arvedeploy backup drive connect`
  menyimpan passphrase di `/etc/arvedeploy/backup.env` dan token di
  `/etc/arvedeploy/drive.json` (keduanya root 0600), lalu menyalakan
  `arvedeploy-backup.timer` (tiap hari sekitar 02.30 WIB). Log:
  `arvedeploy logs backup`. Di Drive disimpan 30 hari, minimal 7 file.
  Simpan passphrase juga di luar server.
- Tanpa Google Drive, jadwalkan sendiri, misalnya dengan cron. Simpan passphrase di file
  root-only, bukan di crontab:

  ```bash
  sudo install -m 0600 /dev/null /root/.arvedeploy-backup-pass
  sudo nano /root/.arvedeploy-backup-pass      # isi passphrase, satu baris
  # /etc/cron.d/arvedeploy-backup
  15 2 * * * root ARVEDEPLOY_BACKUP_PASSPHRASE="$(cat /root/.arvedeploy-backup-pass)" /usr/local/bin/arvedeploy backup >> /var/log/arvedeploy-backup.log 2>&1
  ```
- Salin arsip ke storage eksternal; backup di host yang sama tidak melindungi
  dari kehilangan disk.
- Uji restore minimal sekali sebelum produksi dan setelah perubahan skema.
- Jangan menaruh passphrase di unit file, shell history, atau repository.

## 6. Yang belum diuji

- Restore ke server baru dengan data produksi nyata.
- Restore setelah migration destruktif.
- Rotasi master key dan dampaknya pada secret terenkripsi.

Uji restore di server staging sebelum mengandalkan backup untuk produksi.
