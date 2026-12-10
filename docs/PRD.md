# Product Requirements Document — ARVEDEPLOY

## 1. Ringkasan
ARVEDEPLOY adalah platform deployment self-hosted yang dipasang pada VPS milik pengguna. Platform menghubungkan GitHub, membangun atau menerima artefak aplikasi, mengatur runtime, Nginx, domain, SSL, health check, dan rollback melalui dashboard.

> Status implementasi: React/Vite static, Go, Next.js (SSR), Laravel, dan
> WordPress didukung dengan deploy tanpa downtime. Go + React embedded dan
> Docker masih target roadmap dan ditolak eksplisit oleh API.

## 2. Masalah
Deployment manual sering membutuhkan SSH, konfigurasi Nginx, pengelolaan proses, sertifikat TLS, dan prosedur rollback yang berbeda-beda. VPS kecil juga mudah kehabisan resource jika semua build dilakukan di server atau setiap project menjalankan banyak service pendukung.

## 3. Sasaran
- Deployment berbasis push ke branch yang dipilih.
- Satu dashboard untuk beberapa project.
- Mendukung Go, React SPA, Next.js, Laravel, WordPress, dan (rencana) Go + React embedded.
- Deployment gagal tidak merusak versi aktif.
- Pengelolaan domain dan SSL otomatis.
- Tetap ringan pada VPS 1 vCPU / 2 GB RAM.

## 4. Bukan sasaran MVP
- Kubernetes atau orchestrator cluster.
- Build source code secara default di VPS.
- Shell host penuh untuk developer.
- Terminal sandbox per project (ditunda ke fase lanjutan).
- Docker container per project (fase lanjutan).
- Multi-region dan high availability cluster.
- Billing SaaS publik, marketplace template, atau autoscaling lintas server.
- Jaminan isolasi sekelas VM untuk kode tidak tepercaya hanya dengan Docker.

## 5. Pengguna dan peran
| Peran | Hak utama |
|---|---|
| Owner | Mengelola server, project, domain, anggota, credential, backup, dan konfigurasi global |
| Admin | Mengelola project yang diberikan dan deployment sesuai izin |
| Developer | Melihat project yang ditugaskan dan memicu deployment bila diizinkan |
| Viewer | Melihat status, log yang diizinkan, dan riwayat deployment |

Semua pemeriksaan izin dilakukan di backend. Menyembunyikan tombol di dashboard bukan kontrol keamanan.

## 6. Use cases
1. Owner menghubungkan GitHub App atau credential repository terbatas.
2. Owner membuat project, memilih repository dan branch.
3. Owner memilih preset runtime/build.
4. Push ke branch terpilih memicu pipeline.
5. GitHub Actions membangun artefak dan mengirimnya ke endpoint penerimaan yang terautentikasi.
6. Worker memvalidasi artefak, membuat release baru, menjalankan health check, lalu mengalihkan trafik.
7. Jika check gagal, release lama tetap aktif dan deployment baru ditandai gagal.

## 7. Persyaratan fungsional
### Project & GitHub
- Buat, edit, arsipkan project.
- Repository dan branch dapat dipilih independen untuk tiap project.
- Webhook harus memverifikasi signature dan memproses event secara idempotent.
- Credential disimpan terenkripsi; token tidak pernah ditampilkan kembali secara utuh.

### Build & deployment
- Mendukung artifact manifest, checksum, ukuran, commit SHA, dan versi runtime.
- Deployment per project memiliki lock; antrean global default satu pekerjaan.
- Release immutable dan diberi ID unik.
- Health check wajib sebelum traffic switch.
- Simpan 2–3 release sebelumnya sesuai batas disk.
- Rollback ke release sebelumnya tersedia selama artefak dan konfigurasi masih valid.

### Domain & SSL
- Dashboard dapat diakses melalui IP dan domain (mode both).
- Domain project dapat dipetakan ke project tertentu.
- Let's Encrypt otomatis jika DNS A/AAAA benar dan port 80/443 dapat dijangkau.
- IP-only menggunakan HTTP; jangan mengklaim sertifikat publik otomatis untuk IP kecuali provider sertifikat mendukungnya.
- Renewal sertifikat otomatis dan dipantau.

### Runtime
- React SPA disajikan statis oleh Nginx.
- Go dijalankan native via systemd atau container terpilih.
- Next.js memakai Node runtime native via systemd dengan batas memori dan CPU. Diterima hanya jika lolos admission control.
- Go + React embedded dapat dijalankan sebagai satu binary bila aset benar-benar ter-embed.
- PostgreSQL aplikasi bukan otomatis database metadata ARVEDEPLOY; keduanya harus dipisahkan secara logis dan kredensialnya.

### Terminal project (fase lanjutan)
- Terminal hanya per project, tidak ada host shell umum.
- Sandbox dibuat on-demand, non-root, dibatasi CPU/RAM/PID/waktu.
- Tidak boleh mengakses Docker socket, host namespace, secret deployment, atau release produksi writable.
- Default satu sesi terminal aktif global pada baseline 2 GB RAM.

### Operasional
- Health status, deployment history, log terpotong/terbatas, penggunaan disk/RAM.
- Backup konfigurasi dan database metadata.
- Upgrade dan uninstall yang tidak menghapus data tanpa konfirmasi eksplisit.

### Environment variables
- Create, update, dan delete per project, dengan scope `build` atau `runtime`.
- Nilai terenkripsi saat disimpan dan selalu tampil masked.
- Perubahan dicatat di audit log tanpa nilai.
- Perubahan memicu redeploy atau restart terkontrol, tidak mengganti release aktif secara diam-diam.

### Dashboard
- Halaman: Overview, Projects, Deployments, Domains, Environment, Logs, Monitoring, Settings.
- Overview menampilkan jumlah project, deployment gagal terbaru, dan status server.
- Log tampil real-time (SSE), dapat di-scroll dan di-filter, serta melanjutkan setelah reconnect.

### Monitoring
- Server: CPU, RAM, disk, dan status Docker bila dipakai.
- Project: status, health check, uptime, release aktif, dan jumlah restart.
- Sampel disimpan dengan retensi terbatas, misalnya 7 hari.

### Notifikasi
- MVP: notifikasi di dashboard untuk deployment sukses atau gagal, SSL hampir kedaluwarsa, dan disk hampir penuh.
- Email atau chat menyusul setelah MVP.

## 8. Persyaratan nonfungsional
- Aman secara default; least privilege.
- Idempotent installer dan migration.
- Tidak menjalankan build berat di VPS secara default.
- Log ter-rotate dan memiliki batas ukuran.
- Semua aksi sensitif tercatat di audit log.
- UI responsif dan API memiliki timeout serta batas payload.

## 9. Baseline resource
Untuk 1 vCPU / 2 GB RAM / 40 GB SSD:
- Build concurrency VPS: 0 secara default.
- Deployment apply concurrency: 1 global.
- Terminal sandbox (fase lanjutan): saat dikerjakan, maksimal 1 sesi aktif dengan admission control.
- Next.js dan runtime berat hanya diterima jika estimasi resource lolos.
- Sisakan ruang disk untuk OS, log, database, artefak, dan rollback.
- Angka limit final harus ditetapkan dari benchmark, bukan diasumsikan universal.

## 10. Acceptance criteria MVP
- Installer mendeteksi OS/arsitektur/resource dan berhenti aman jika tidak didukung.
- Dashboard dapat dibuka via IP dan domain; HTTPS aktif untuk domain valid.
- Project dapat dikaitkan dengan repo dan branch berbeda.
- Webhook branch yang tidak dipilih tidak memicu deployment.
- Artefak checksum salah ditolak.
- Deployment gagal tidak mengganti release aktif.
- Rollback memulihkan versi aplikasi sebelumnya.
- Backup dapat direstore pada lingkungan uji.
- Environment variable tersimpan terenkripsi dan tampil masked.
- Notifikasi deployment gagal tampil di dashboard.

## 11. Risiko
- VPS 2 GB tidak mampu menampung semua kombinasi runtime.
- Build provider gagal atau artifact tidak kompatibel.
- Kesalahan migrasi database tidak selalu dapat dibatalkan dengan rollback binary.
- Docker bukan batas keamanan sempurna terhadap kernel exploit.
- DNS/Cloudflare/proxy dapat menghambat HTTP challenge SSL.

## 12. Keputusan produk
Arsitektur hybrid; Cloudflare opsional; dashboard both (IP + domain); SSL auto; terminal per project (fase lanjutan); GitHub Actions sebagai builder default; tidak ada batas jumlah project statis—admission control berbasis resource aktual.
