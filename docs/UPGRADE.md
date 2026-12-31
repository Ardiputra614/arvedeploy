# Update dan Rollback

Cara memperbarui ARVEDEPLOY di VPS dengan aman. Semua perintah dijalankan di
server oleh operator dengan akses sudo.

## Prinsip

- Menjalankan ulang installer adalah jalur update yang didukung (idempotent).
- Database, project, env var, domain, data aplikasi, dan release tidak dihapus.
- Aplikasi yang sedang berjalan tetap berjalan; hanya panel/API dan worker yang
  restart beberapa detik.
- Konfigurasi lama di-backup sebelum ditimpa; migration dijalankan ulang secara
  idempotent.

## 1. Update biasa

```bash
arvedeploy backup        # disarankan sebelum update
arvedeploy update        # unduh versi terbaru dari GitHub dan jalankan installer
arvedeploy status
```

`arvedeploy update BRANCH` memasang dari branch lain (misalnya untuk staging).

Repository ARVEDEPLOY mau dijadikan privat? Jalankan `arvedeploy update-key`
dulu, pasang kunci yang ditampilkan sebagai deploy key (tanpa akses tulis),
lalu jalankan sekali lagi untuk memastikan. Setelah itu `arvedeploy update`
mengunduh lewat kunci tersebut.

## 2. Server yang dipasang sebelum perintah `arvedeploy` ada

Perintah `arvedeploy` belum ada di server lama, jadi update pertama dilakukan
manual. Riwayat repository pernah ditulis ulang, sehingga `git pull` di clone
lama bisa gagal ("unrelated histories"); gunakan salah satu cara ini:

```bash
# Ada clone repository di server
cd ~/arvedeploy                 # sesuaikan lokasinya
git fetch origin
git reset --hard origin/main
sudo ./scripts/install.sh --yes
```

```bash
# Tidak ada clone (dulu memasang lewat satu baris curl)
rm -rf /tmp/arvedeploy
git clone https://github.com/Ardiputra614/arvedeploy.git /tmp/arvedeploy
sudo bash /tmp/arvedeploy/scripts/install.sh --yes
```

Pada update dari versi lama:

- Panel tetap di port 80 seperti sebelumnya. Untuk panel di port sendiri dengan
  kode masuk: `arvedeploy panel port random`.
- Ringkasan akhir menampilkan **password awal** owner sekali, lalu password itu
  dihapus dari `/etc/arvedeploy/arvedeploy.env`. Kalau sudah diganti atau lupa:
  `arvedeploy password`.
- Setelah memindahkan panel ke port lain, perbarui URL webhook (dan callback)
  di pengaturan GitHub App ke alamat baru (`arvedeploy info`).

Pada update pertama ke versi dengan pembatasan localhost (Desember 2026):

- Aplikasi tidak lagi bisa membuka sembarang port di `127.0.0.1`. Installer
  membaca Environment aplikasi yang terpasang dan tetap membuka port layanan
  lokal yang dipakai dan sedang berjalan. Cek dengan `arvedeploy loopback`.
- Bila sebuah aplikasi mendapat "connection refused" ke layanan lokal lain:
  `arvedeploy loopback allow PORT`.

## 3. Cek dulu tanpa mengubah server

```bash
curl -fsSL https://raw.githubusercontent.com/Ardiputra614/arvedeploy/main/scripts/install.sh \
  | bash -s -- --dry-run
```

## 4. Verifikasi setelah update

```bash
arvedeploy status
arvedeploy health
arvedeploy version
sudo nginx -t
sudo -u postgres psql -d arvedeploy -c 'SELECT version FROM schema_migrations ORDER BY version;'
```

Lalu di panel: login, deploy satu project, pastikan traffic pindah, dan coba
rollback.

## 5. Rollback aplikasi

Dari dashboard (tombol **Rollback**) atau API
`POST /api/v1/deployments/{id}/rollback`. Rollback mengaktifkan kembali release
yang sudah ada setelah health check lulus. Migration database Laravel tidak
di-rollback otomatis.

## 6. Rollback ARVEDEPLOY sendiri

Bila versi baru tidak menyala, installer memasang lagi versi sebelumnya sendiri.
Website tidak tersentuh. Bila layanan tetap tidak pulih:

1. Lihat penyebabnya: `arvedeploy logs install`, `arvedeploy logs api`.
2. Pasang versi sebelumnya: `arvedeploy update <branch-atau-tag-sebelumnya>`.
3. Bila data rusak, pulihkan dari backup: `arvedeploy restore FILE`
   (lihat [BACKUP_RESTORE.md](BACKUP_RESTORE.md)).
4. Cek `arvedeploy status`, login, dan satu deployment.
