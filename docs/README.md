# ARVEDEPLOY

**Self-hosted deployment platform untuk VPS kecil hingga menengah.** ARVEDEPLOY dirancang untuk mengelola deployment aplikasi melalui GitHub, dengan dashboard web, domain/SSL, health check, dan rollback. Terminal per project ditunda ke fase lanjutan.

> Folder ini berisi spesifikasi, arsitektur, dan panduan. Untuk memasang dan memakai ARVEDEPLOY, mulai dari [README utama](../README.md) dan [INSTALLATION.md](../INSTALLATION.md).

## Tujuan
- Deploy beberapa aplikasi dari repository dan branch GitHub yang dipilih per project.
- Mendukung React/Vite static, Go, Next.js (SSR), Laravel, dan WordPress. Go + React embedded dan Docker masih roadmap.
- Build dari source di VPS (sandbox systemd) setiap push ke GitHub, atau upload artefak dari CI luar.
- Mempertahankan versi aktif ketika deployment baru gagal.
- Menggunakan resource VPS seringan mungkin: native by default, build di CI, dan tanpa service tambahan seperti Redis.

## Arsitektur ringkas
- **Native Linux:** Nginx, PostgreSQL metadata, ARVEDEPLOY API/worker, dashboard statis, systemd.
- **Docker opsional:** hanya untuk runtime yang perlu isolasi; tidak wajib di MVP.
- **GitHub Actions:** build dan publish artefak immutable.
- **Let's Encrypt:** SSL otomatis jika domain mengarah ke VPS dan port 80/443 dapat dijangkau.

## Target awal
Ubuntu Server LTS 64-bit; baseline uji 1 vCPU, RAM 2 GB, SSD 40 GB. Kapasitas project tidak ditetapkan sebagai angka tetap; batas nyata ditentukan oleh RAM, CPU, disk, dan kebutuhan runtime gabungan.

## Quick start (setelah release tersedia)
Installer resmi nantinya akan dipublikasikan pada URL release/repository. Jangan menjalankan perintah remote installer sebelum memeriksa sumber dan versi file.

```bash
# Unduh dari release yang telah diverifikasi
# Periksa checksum/signature sesuai catatan release
chmod 0755 install.sh
sudo ./install.sh
```

Installer harus interaktif atau menerima opsi eksplisit, aman dijalankan ulang, membuat backup konfigurasi sebelum perubahan, dan tidak menghapus data aplikasi ketika upgrade/uninstall.

## Dokumen
- [PRD](PRD.md) — kebutuhan produk dan MVP.
- [SPEC](SPEC.md) — spesifikasi teknis.
- [ARCHITECTURE](ARCHITECTURE.md) — komponen dan alur sistem.
- [INSTALL](INSTALL.md) — desain installer.
- [UPGRADE](UPGRADE.md) — upgrade, verifikasi, dan rollback control plane.
- [BACKUP_RESTORE](BACKUP_RESTORE.md) — backup terenkripsi, restore, dan recovery.
- [DEPLOYMENT](DEPLOYMENT.md) — pipeline dan strategi rilis aplikasi.
- [SECURITY](SECURITY.md) — model ancaman dan kontrol keamanan.
- [AGENT](AGENT.md) — panduan kerja coding agent.
- [ROADMAP](ROADMAP.md) — tahapan implementasi.
- [CONTRIBUTING](CONTRIBUTING.md) — kontribusi dan standar kualitas.

## Prinsip non-negosiasi
1. Jangan menjalankan script repository aplikasi langsung sebagai root di VPS.
2. Jangan pernah mengekspos Docker socket ke project atau developer.
3. Jangan mengalihkan trafik ke release baru sebelum health check lulus.
4. Jangan menyimpan token, password, private key, atau `.env` di Git.
5. Jangan mengalihkan trafik sebelum release kandidat lolos health check; tolak deploy bila resource tidak cukup untuk kandidat.
6. Backup database dan file aplikasi harus diuji proses restore-nya.

## Riwayat perubahan
- **2026-12:** Next.js, Laravel, WordPress, toolchain otomatis, MariaDB per project, panel di port sendiri dengan kode masuk, perintah `arvedeploy`. Lihat [CHANGELOG](../CHANGELOG.md).
- **v1.2:** Node runtime (Next.js) dan Go + React embedded direncanakan masuk MVP; implementasi saat ini masih menolak keduanya sampai runtime dan benchmark tersedia.
- **v1.1 (ringan):** terminal, Next.js, dan Docker wajib dipindah ke fase lanjutan. Ditambahkan env vars, dashboard, monitoring, notifikasi, status deployment, dan backup.
- **v1.0:** set dokumen awal.

## Status
Dokumen ini menjadi dasar implementasi. Sebelum disebut siap produksi, semua acceptance criteria, security test, upgrade/rollback test, dan uji pada VPS sasaran harus lulus.
